package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
)

const (
	maxPassword = 72
	maxWaiting  = 20

	authDisabledDetail = "Vehicle commands are disabled because HTTP Basic Auth is not enabled. " +
		"Enable it under Settings → Security to use them."
	authUnreadableDetail = "The login in system.json cannot be read, so this change is refused. " +
		"Correct the file and restart the app."
	currentTokenDetail = "An overload token is already in use and Basic Auth is off, so this change " +
		"needs the current overload token."
	otherSiteDetail = "Another website sent this change, so it is refused. If that is your dashboard, " +
		"add its address to corsOrigins in config/system.json and restart the app."
)

var tokenHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

func isASCII(text string) bool {
	return !strings.ContainsFunc(text, func(r rune) bool { return r > 127 })
}

type login struct{ username, password string }

func unauthorised(detail, challenge string) error {
	return &httpError{
		status: http.StatusUnauthorized, detail: detail,
		header: map[string]string{"WWW-Authenticate": challenge},
	}
}

func basicChallenge(detail string) error {
	return unauthorised(detail, `Basic realm="tesla-smart-charger"`)
}

// basicLogin returns nil when the request has no Basic credentials.
func basicLogin(r *http.Request) (*login, error) {
	scheme, encoded, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "basic") {
		return nil, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	username, password, found := strings.Cut(string(decoded), ":")
	if err != nil || !found || !isASCII(string(decoded)) {
		return nil, unauthorised("Not authenticated", "Basic")
	}
	return &login{username, password}, nil
}

// slot limits how many passwords are hashed at once. Without that, a flood of logins takes all
// of the processor, and overload protection stops with it.
func (a *API) slot(r *http.Request) (release func(), err error) {
	busy := refuse(http.StatusServiceUnavailable, "Too many logins at the moment. Try again shortly.")
	defer a.waiting.Add(-1)
	if a.waiting.Add(1) > maxWaiting {
		return nil, busy
	}
	select {
	case a.hashing <- struct{}{}:
		return func() { <-a.hashing }, nil
	case <-r.Context().Done():
		return nil, busy
	}
}

func (a *API) hashPassword(r *http.Request, password string) (string, error) {
	release, err := a.slot(r)
	if err != nil {
		return "", err
	}
	defer release()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), a.BcryptCost)
	return string(hash), err
}

// checkPassword refuses anything over 72 bytes: bcrypt would ignore the rest. The password that
// worked last is recognised without bcrypt, by a digest that only exists in memory, so its owner
// never waits behind other logins.
func (a *API) checkPassword(r *http.Request, password, hash string) (bool, error) {
	if len(password) > maxPassword || hash == "" {
		return false, nil
	}
	mac := hmac.New(sha256.New, a.digestKey)
	_, _ = mac.Write([]byte(hash + "\x00" + password))
	digest := mac.Sum(nil)
	if known := a.knownLogin.Load(); known != nil && hmac.Equal(*known, digest) {
		return true, nil
	}
	release, err := a.slot(r)
	if err != nil {
		return false, err
	}
	defer release()
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return false, nil
	}
	a.knownLogin.Store(&digest)
	return true, nil
}

func usable(auth settings.Auth) bool {
	return auth.Enabled && auth.Username != "" && auth.PasswordHash != ""
}

func (a *API) authConfigured() bool { return usable(a.Settings.System().Auth) }

func (a *API) requireLogin(r *http.Request, given *login) error {
	auth := a.Settings.System().Auth
	if !usable(auth) {
		return refuse(http.StatusForbidden, authDisabledDetail)
	}
	if given == nil {
		return basicChallenge("Authentication required.")
	}
	usernameOK := subtle.ConstantTimeCompare([]byte(given.username), []byte(auth.Username)) == 1
	passwordOK, err := a.checkPassword(r, given.password, auth.PasswordHash)
	if err != nil {
		return err
	}
	if !usernameOK || !passwordOK {
		a.Log.Warnf("Rejected request for user %.64q: invalid credentials.", given.username)
		return basicChallenge("Invalid credentials.")
	}
	return nil
}

func (a *API) authorise(required guard, r *http.Request) error {
	switch required {
	case open, inHandler:
		return nil
	case overloadToken:
		return a.requireOverloadToken(r)
	}
	given, err := basicLogin(r)
	if err != nil {
		return err
	}
	if required == credentialsIfSet && !a.authConfigured() {
		return a.allowWithoutLogin(r)
	}
	return a.requireLogin(r, given)
}

// allowWithoutLogin decides about changes while there is no login. Any website that is open on
// a computer at home could send them, so the browser must be on the dashboard itself.
func (a *API) allowWithoutLogin(r *http.Request) error {
	if a.Settings.AuthUnreadable() {
		return refuse(http.StatusForbidden, authUnreadableDetail)
	}
	if err := a.sameSite.Check(r); err != nil {
		return refuse(http.StatusForbidden, otherSiteDetail)
	}
	return nil
}

// checkCredentials refuses those that could never be used to sign in again.
func checkCredentials(username, password string) error {
	switch {
	case !isASCII(username) || !isASCII(password):
		return settings.Problem("Username and password may only contain ASCII characters.")
	case strings.Contains(username, ":"):
		return settings.Problem("Username must not contain a colon.")
	case len(password) > maxPassword:
		return settings.Problem("Password must be at most 72 characters.")
	}
	return nil
}

func randomText(size int) string {
	random := make([]byte, size)
	_, _ = rand.Read(random)
	return base64.RawURLEncoding.EncodeToString(random)
}

// hashToken needs no salt or stretching, because tokens are random and not chosen by people.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func sameText(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (a *API) overloadTokenSet() bool {
	return tokenHash.MatchString(a.Settings.System().OverloadAuth.TokenHash)
}

func (a *API) isOverloadToken(token string) bool {
	return token != "" && a.overloadTokenSet() &&
		sameText(hashToken(token), a.Settings.System().OverloadAuth.TokenHash)
}

func (a *API) requireOverloadToken(r *http.Request) error {
	if !a.Settings.System().OverloadAuth.Enabled {
		return nil
	}
	scheme, bearer, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if strings.EqualFold(scheme, "bearer") && a.isOverloadToken(strings.TrimSpace(bearer)) {
		return nil
	}
	if sent := r.URL.Query()["token"]; len(sent) > 0 && a.isOverloadToken(sent[len(sent)-1]) {
		return nil
	}
	a.Log.Warnf("Rejected /overload call: missing or invalid token.")
	return unauthorised("A valid overload token is required.", `Bearer realm="tesla-smart-charger"`)
}

// authoriseSecurityChange decides who may change the credentials or the overload token. When
// Basic Auth is off, an enabled token is the only protection, so the caller must know it. That
// refusal is a 403 because the dashboard forgets its credentials on any 401.
func (a *API) authoriseSecurityChange(r *http.Request, given *login, currentToken string) error {
	if a.authConfigured() {
		return a.requireLogin(r, given)
	}
	if err := a.allowWithoutLogin(r); err != nil {
		return err
	}
	if a.Settings.System().OverloadAuth.Enabled && !a.isOverloadToken(currentToken) {
		return refuse(http.StatusForbidden, currentTokenDetail)
	}
	return nil
}
