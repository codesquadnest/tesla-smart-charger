package api

import (
	"net/http"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

var (
	setupAuthBody = validate.Model{
		{Name: "enabled", Kind: validate.Bool, Required: true},
		{Name: "username", Nullable: true},
		{Name: "password", Nullable: true},
		{Name: "currentOverloadToken", Nullable: true},
	}
	verifyAuthBody    = validate.Model{{Name: "username", Required: true}, {Name: "password", Required: true}}
	generateTokenBody = validate.Model{{Name: "currentToken", Nullable: true}}
	disableTokenBody  = validate.Model{{Name: "currentToken", Nullable: true}, {Name: "onlyToken", Nullable: true}}
	activateTokenBody = validate.Model{{Name: "currentToken", Nullable: true}, {Name: "token", Required: true}}
)

func readWithLogin(r *http.Request, model validate.Model) (map[string]any, *login, error) {
	given, err := basicLogin(r)
	if err != nil {
		return nil, nil, err
	}
	body, err := readBody(r, model)
	return body, given, err
}

// setupAuth is open until there is something to protect: then it needs the current
// credentials, or the overload token if that is all there is.
func (a *API) setupAuth(w http.ResponseWriter, r *http.Request) error {
	body, given, err := readWithLogin(r, setupAuthBody)
	if err != nil {
		return err
	}
	currentToken := text(body, "currentOverloadToken")
	if err := a.authoriseSecurityChange(r, given, currentToken); err != nil {
		return err
	}
	auth := map[string]any{"enabled": setTo(body, "enabled"), "username": "", "passwordHash": ""}
	if setTo(body, "enabled") {
		username, password := text(body, "username"), text(body, "password")
		if username == "" || password == "" {
			return refuse(http.StatusBadRequest, "username and password are required when enabling auth.")
		}
		if err := checkCredentials(username, password); err != nil {
			return err
		}
		hash, err := a.hashPassword(r, password)
		if err != nil {
			return err
		}
		auth["username"], auth["passwordHash"] = username, hash
	}
	a.tokenChange.Lock()
	defer a.tokenChange.Unlock()
	if err := a.authoriseSecurityChange(r, given, currentToken); err != nil {
		return err
	}
	if _, err := a.Settings.UpdateSystem(map[string]any{"auth": auth}); err != nil {
		return err
	}
	return reply(w, http.StatusOK, map[string]any{"message": "Auth configuration updated."})
}

func (a *API) verifyAuth(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r, verifyAuthBody)
	if err != nil {
		return err
	}
	auth := a.Settings.System().Auth
	if !auth.Enabled {
		return reply(w, http.StatusOK, map[string]any{"valid": true})
	}
	username, password := text(body, "username"), text(body, "password")
	usernameOK := sameText(username, auth.Username)
	passwordOK, err := a.checkPassword(r, password, auth.PasswordHash)
	if err != nil {
		return err
	}
	if !passwordOK || !usernameOK {
		return refuse(http.StatusUnauthorized, "Invalid credentials.")
	}
	if err := checkCredentials(username, password); err != nil {
		return refuse(http.StatusBadRequest, "These credentials are correct but cannot be used to sign in. "+
			err.Error()+" See 'Lost or unusable credentials' in the quick-start guide.")
	}
	return reply(w, http.StatusOK, map[string]any{"valid": true})
}

// checkLoginFirst keeps wrong logins from being checked one by one under the tokenChange lock.
func (a *API) checkLoginFirst(r *http.Request, given *login) error {
	if !a.authConfigured() {
		return nil
	}
	return a.requireLogin(r, given)
}

// generateToken returns a new token once. Nothing changes until it is activated, so a lost
// answer does no harm.
func (a *API) generateToken(w http.ResponseWriter, r *http.Request) error {
	body, given, err := readWithLogin(r, generateTokenBody)
	if err != nil {
		return err
	}
	if err := a.checkLoginFirst(r, given); err != nil {
		return err
	}
	a.tokenChange.Lock()
	defer a.tokenChange.Unlock()
	if err := a.authoriseSecurityChange(r, given, text(body, "currentToken")); err != nil {
		return err
	}
	token := randomText(32)
	a.pendingToken = hashToken(token)
	w.Header().Set("Cache-Control", "no-store")
	return reply(w, http.StatusOK, map[string]any{"token": token})
}

func (a *API) overloadTokenActive(token string) bool {
	return a.Settings.System().OverloadAuth.Enabled && a.isOverloadToken(token)
}

func (a *API) saveOverloadAuth(enabled bool, hash string) error {
	_, err := a.Settings.UpdateSystem(map[string]any{
		"overloadAuth": map[string]any{"enabled": enabled, "tokenHash": hash},
	})
	if err == nil {
		a.pendingToken = ""
	}
	return err
}

// activateToken can be repeated, so that a retry after a lost answer succeeds.
func (a *API) activateToken(w http.ResponseWriter, r *http.Request) error {
	body, given, err := readWithLogin(r, activateTokenBody)
	if err != nil {
		return err
	}
	if err := a.checkLoginFirst(r, given); err != nil {
		return err
	}
	a.tokenChange.Lock()
	defer a.tokenChange.Unlock()
	token, current := text(body, "token"), text(body, "currentToken")
	already := a.overloadTokenActive(token)
	if already {
		current = token
	}
	if err := a.authoriseSecurityChange(r, given, current); err != nil {
		return err
	}
	if !already {
		hash := hashToken(token)
		if !sameText(hash, a.pendingToken) {
			return refuse(http.StatusConflict, "This token can no longer be activated. Generate a new one.")
		}
		if err := a.saveOverloadAuth(true, hash); err != nil {
			return err
		}
		a.Log.Infof("Overload token activated.")
	}
	return reply(w, http.StatusOK, map[string]any{"enabled": true})
}

// disableToken with onlyToken changes nothing unless that token is the current one.
func (a *API) disableToken(w http.ResponseWriter, r *http.Request) error {
	body, given, err := readWithLogin(r, disableTokenBody)
	if err != nil {
		return err
	}
	unwanted := func() bool {
		only, sent := body["onlyToken"].(string)
		return sent && !a.overloadTokenActive(only)
	}
	if !unwanted() {
		if err := a.checkLoginFirst(r, given); err != nil {
			return err
		}
	}
	a.tokenChange.Lock()
	defer a.tokenChange.Unlock()
	if unwanted() {
		return reply(w, http.StatusOK, map[string]any{"changed": false})
	}
	if err := a.authoriseSecurityChange(r, given, text(body, "currentToken")); err != nil {
		return err
	}
	if err := a.saveOverloadAuth(false, ""); err != nil {
		return err
	}
	a.Log.Infof("Overload token disabled.")
	return reply(w, http.StatusOK, map[string]any{"changed": true})
}
