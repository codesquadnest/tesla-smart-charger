package api

import (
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

	authDisabledDetail = "Vehicle commands are disabled because HTTP Basic Auth is not enabled. " +
		"Enable it under Settings → Security to use them."
	currentTokenDetail = "An overload token is already in use and Basic Auth is off, so this change " +
		"needs the current overload token."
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

func (a *API) hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), a.BcryptCost)
	return string(hash), err
}

// checkPassword refuses anything over 72 bytes: bcrypt would ignore the rest.
func checkPassword(password, hash string) bool {
	return len(password) <= maxPassword && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func usable(auth settings.Auth) bool {
	return auth.Enabled && auth.Username != "" && auth.PasswordHash != ""
}

func (a *API) authConfigured() bool { return usable(a.Settings.System().Auth) }

func (a *API) requireLogin(given *login) error {
	auth := a.Settings.System().Auth
	if !usable(auth) {
		return refuse(http.StatusForbidden, authDisabledDetail)
	}
	if given == nil {
		return basicChallenge("Authentication required.")
	}
	usernameOK := subtle.ConstantTimeCompare([]byte(given.username), []byte(auth.Username)) == 1
	passwordOK := checkPassword(given.password, auth.PasswordHash)
	if !usernameOK || !passwordOK {
		a.Log.Warnf("Rejected request for user %q: invalid credentials.", given.username)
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
		return nil
	}
	return a.requireLogin(given)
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
func (a *API) authoriseSecurityChange(given *login, currentToken string) error {
	if a.authConfigured() {
		return a.requireLogin(given)
	}
	if a.Settings.System().OverloadAuth.Enabled && !a.isOverloadToken(currentToken) {
		return refuse(http.StatusForbidden, currentTokenDetail)
	}
	return nil
}
