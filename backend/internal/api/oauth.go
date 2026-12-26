package api

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

const (
	sessionTTL = 10 * time.Minute
	resultTTL  = 5 * time.Minute
	// These keep strangers from filling the memory with sign-ins.
	maxSessions  = 20
	maxAuthStart = 16 << 10
)

//go:embed callback.html
var callbackPage string

// tokenIssuers are the only servers that may receive the authorization code and the client
// secret; the issuer comes from the callback address.
var tokenIssuers = []string{
	"https://auth.tesla.com/oauth2/v3",
	"https://fleet-auth.prd.vn.cloud.tesla.com/oauth2/v3",
}

var (
	authStartBody = validate.Model{
		{Name: "client_id", Required: true},
		{Name: "client_secret"},
		{Name: "redirect_uri", Required: true},
		{Name: "proxy_url", Required: true},
		{Name: "region"},
	}
	callbackQuery = validate.Model{
		{Name: "code", Required: true}, {Name: "state", Required: true}, {Name: "issuer", Nullable: true},
	}
	oauthVehiclesBody = validate.Model{
		{Name: "access_token", Required: true}, {Name: "proxy_url", Required: true}, {Name: "region"},
	}
)

type oauthSession struct {
	verifier, clientID, clientSecret, redirectURI, proxyURL, region string
	// origin is the address of the dashboard that started the sign-in.
	origin string

	expires time.Time
}

// tokens is what the setup wizard gets after a sign-in.
type tokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ClientID     string `json:"client_id"`
	ProxyURL     string `json:"proxy_url"`
	Region       string `json:"region"`
	Vehicles     any    `json:"vehicles"`

	origin string
}

type oauthResult struct {
	tokens  tokens
	expires time.Time
}

// oauthStore keeps sign-ins in progress, and finished ones until the wizard collects them.
type oauthStore struct {
	mu       sync.Mutex
	sessions map[string]oauthSession
	results  map[string]oauthResult
	sweeping bool
}

// sweep drops expired sign-ins even if nobody starts another one, because they hold tokens.
// The caller holds mu.
func (s *oauthStore) sweep(now func() time.Time) {
	if s.sweeping || len(s.sessions)+len(s.results) == 0 {
		return
	}
	s.sweeping = true
	time.AfterFunc(time.Minute, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.sweeping = false
		s.clean(now())
		s.sweep(now)
	})
}

func oldest[T any](entries map[string]T, expires func(T) time.Time) (first string) {
	for state, entry := range entries {
		if first == "" || expires(entry).Before(expires(entries[first])) {
			first = state
		}
	}
	return first
}

func (s *oauthStore) clean(now time.Time) {
	for state, session := range s.sessions {
		if now.After(session.expires) {
			delete(s.sessions, state)
		}
	}
	for state, result := range s.results {
		if now.After(result.expires) {
			delete(s.results, state)
		}
	}
}

func (s *oauthStore) begin(state string, session oauthSession, now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clean(now())
	defer s.sweep(now)
	if len(s.sessions) >= maxSessions {
		delete(s.sessions, oldest(s.sessions, func(s oauthSession) time.Time { return s.expires }))
	}
	s.sessions[state] = session
}

func (s *oauthStore) takeSession(state string) (oauthSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, known := s.sessions[state]
	delete(s.sessions, state)
	return session, known
}

func (s *oauthStore) finish(state string, result oauthResult, now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clean(now())
	defer s.sweep(now)
	s.results[state] = result
}

func (s *oauthStore) takeResult(state string) (oauthResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, known := s.results[state]
	delete(s.results, state)
	return result, known
}

// checkProxyURL allows private addresses, because the proxy is usually on the same network.
func checkProxyURL(address string) error {
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
		parsed.User != nil {
		return refuse(http.StatusBadRequest, "proxy_url must be an http(s) URL with a host.")
	}
	ip, err := netip.ParseAddr(parsed.Hostname())
	if strings.EqualFold(parsed.Hostname(), "localhost") ||
		err == nil && (ip.Unmap().IsLoopback() || ip.Unmap().IsLinkLocalUnicast()) {
		return refuse(http.StatusBadRequest, fmt.Sprintf("proxy_url host %s is not allowed.", parsed.Hostname()))
	}
	return nil
}

func regionOf(body map[string]any) string {
	if region, sent := body["region"].(string); sent {
		return region
	}
	return "eu"
}

// webOrigin returns "" for anything that a page cannot send a message to.
func webOrigin(origin string) string {
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func (a *API) authStart(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxAuthStart)
	body, err := readBody(r, authStartBody)
	if err != nil {
		return err
	}
	if err := checkProxyURL(text(body, "proxy_url")); err != nil {
		return err
	}
	state, verifier := randomText(32), randomText(40)
	challenge := sha256.Sum256([]byte(verifier))
	a.oauth.begin(state, oauthSession{
		verifier: verifier, clientID: text(body, "client_id"), clientSecret: text(body, "client_secret"),
		redirectURI: text(body, "redirect_uri"), proxyURL: text(body, "proxy_url"), region: regionOf(body),
		origin:  webOrigin(r.Header.Get("Origin")),
		expires: a.Now().Add(sessionTTL),
	}, a.Now)
	query := url.Values{
		"client_id":             {text(body, "client_id")},
		"redirect_uri":          {text(body, "redirect_uri")},
		"response_type":         {"code"},
		"scope":                 {tesla.Scopes},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	return reply(w, http.StatusOK, map[string]any{
		"auth_url": tesla.AuthorizeURL + "?" + query.Encode(), "state": state,
	})
}

func tokenURL(issuer string) (string, error) {
	if issuer == "" {
		return tesla.TokenURL, nil
	}
	issuer = strings.TrimRight(issuer, "/")
	if !slices.Contains(tokenIssuers, issuer) {
		return "", refuse(http.StatusBadRequest, "Invalid token issuer.")
	}
	return issuer + "/token", nil
}

// exchange trades an authorization code for tokens. Failing to list the vehicles is not
// fatal: the tokens are valid.
func (a *API) exchange(values map[string]any) (tokens, error) {
	state := text(values, "state")
	session, known := a.oauth.takeSession(state)
	if !known {
		return tokens{}, refuse(http.StatusBadRequest, "Invalid or expired OAuth state.")
	}
	if a.Now().After(session.expires) {
		return tokens{}, refuse(http.StatusBadRequest, "OAuth session expired.")
	}
	address, err := tokenURL(text(values, "issuer"))
	if err != nil {
		return tokens{}, err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {session.clientID},
		"code":          {text(values, "code")},
		"redirect_uri":  {session.redirectURI},
		"code_verifier": {session.verifier},
		"audience":      {tesla.Audience(session.region)},
	}
	if session.clientSecret != "" {
		form.Set("client_secret", session.clientSecret)
	}
	answer, err := a.Tesla.PostToken(address, form)
	if err != nil {
		a.Log.Errorf("Token exchange failed: %v", err)
		return tokens{}, refuse(http.StatusBadGateway, fmt.Sprintf("Token exchange failed: %v", err))
	}
	result := tokens{
		AccessToken: text(answer, "access_token"), RefreshToken: text(answer, "refresh_token"),
		ClientID: session.clientID, ProxyURL: session.proxyURL, Region: session.region, Vehicles: []any{},
		origin: session.origin,
	}
	if result.AccessToken == "" || result.RefreshToken == "" {
		return tokens{}, refuse(http.StatusBadGateway, "Missing tokens in Tesla response.")
	}
	vehicles, err := a.Tesla.Car(settings.Vehicle{
		TeslaAccessToken: result.AccessToken, TeslaHTTPProxy: session.proxyURL, Region: session.region,
	}).List()
	if err != nil {
		a.Log.Warnf("Could not list vehicles after OAuth: %v", err)
	} else {
		result.Vehicles = vehicles
	}
	a.oauth.finish(state, oauthResult{tokens: result, expires: a.Now().Add(resultTTL)}, a.Now)
	return result, nil
}

// authCallback is where Tesla sends the browser after the sign-in. The page passes the result
// to the wizard, which opened it, and closes itself.
func (a *API) authCallback(w http.ResponseWriter, r *http.Request) error {
	query, err := readQuery(r, callbackQuery)
	if err != nil {
		return err
	}
	message := struct {
		*tokens
		Type string `json:"type"`
		// Target is the only website that may receive the tokens.
		Target string `json:"target"`
		Error  any    `json:"error,omitempty"`
	}{Type: "tesla-auth-callback", Target: "*"}
	result, err := a.exchange(query)
	if err == nil {
		message.tokens, message.Target = &result, result.origin
	} else {
		message.Error = err.Error()
		var refused *httpError
		if errors.As(err, &refused) {
			message.Error = refused.detail
		}
	}
	// json.Marshal escapes < and >, so no value can end the script element.
	script, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return writePage(w, strings.Replace(callbackPage, "__MESSAGE__", string(script), 1))
}

func (a *API) authExchange(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r, callbackQuery)
	if err != nil {
		return err
	}
	result, err := a.exchange(body)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, result)
}

func (a *API) authResult(w http.ResponseWriter, r *http.Request) error {
	result, known := a.oauth.takeResult(r.PathValue("state"))
	if !known {
		return refuse(http.StatusNotFound, "Result not found or expired.")
	}
	if a.Now().After(result.expires) {
		return refuse(http.StatusNotFound, "Result expired.")
	}
	return reply(w, http.StatusOK, result.tokens)
}

func (a *API) authVehicles(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r, oauthVehiclesBody)
	if err != nil {
		return err
	}
	if err := checkProxyURL(text(body, "proxy_url")); err != nil {
		return err
	}
	return a.replyTeslaVehicles(w, settings.Vehicle{
		TeslaAccessToken: text(body, "access_token"), TeslaHTTPProxy: text(body, "proxy_url"), Region: regionOf(body),
	})
}
