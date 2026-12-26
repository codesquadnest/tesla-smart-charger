package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"golang.org/x/crypto/bcrypt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

const tokenPath = "/api/v1/auth/overload-token"

func (f *fixture) enableToken(current string) string {
	f.t.Helper()
	body := object{"currentToken": current}
	generated := f.post(tokenPath, body).want(200)
	if generated.Header.Get("Cache-Control") != "no-store" {
		f.t.Error(generated.Header)
	}
	body["token"] = generated.JSON()["token"]
	f.post(tokenPath+"/activate", body).want(200)
	return body["token"].(string)
}

// opens reports whether /overload lets a token through; without cars nothing is triggered.
func (f *fixture) opens(token string) bool {
	f.t.Helper()
	return f.as("", "").get("/overload?token="+url.QueryEscape(token)).Status == 202
}

func TestPasswordHashesFromPythonStillWork(t *testing.T) {
	t.Parallel()
	const hash = "$2b$12$kpoUr2KRnVHZejtCVrOHsOS3v69gjnUzl63lgqJgHexTD7EW.Izd2"
	f := newFixture(t)
	r := httptest.NewRequest("GET", "/", nil)
	for _, c := range []struct {
		password, hash string
		want           bool
	}{
		{"correct-horse", hash, true}, {"correct-horse", hash, true}, {"correct-hors", hash, false}, {"x", "", false},
		{"correct-horse", "$2b$12$other", false},
	} {
		if ok, err := f.checkPassword(r, c.password, c.hash); ok != c.want || err != nil {
			t.Error(c, ok, err)
		}
	}
}

func TestAuthSetup(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.post("/api/v1/auth/setup", object{"enabled": true, "username": "admin"}).want(400)
	f.enableBasic(nil).want(200)
	auth := f.Settings.System().Auth
	if !auth.Enabled || auth.Username != owner || bcrypt.CompareHashAndPassword([]byte(auth.PasswordHash), []byte(password)) != nil {
		t.Error(auth)
	}
	f.as(owner, password).post("/api/v1/auth/setup", object{"enabled": false}).want(200)
	if auth := f.Settings.System().Auth; auth != (settings.Auth{}) {
		t.Error(auth)
	}
}

func TestAuthSetupNeedsTheCurrentCredentials(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.enableBasic(nil).want(200)
	before := f.Settings.System().Auth
	for _, body := range []object{{"enabled": true, "username": "x", "password": "y"}, {"enabled": false}} {
		for _, login := range [][2]string{{}, {owner, "guess"}, {"x", "y"}} {
			f.as(login[0], login[1]).post("/api/v1/auth/setup", body).want(401)
		}
	}
	f.login = "Basic !"
	f.post("/api/v1/auth/setup", object{"enabled": false}).want(401)
	if f.Settings.System().Auth != before {
		t.Error("changed")
	}
	changed := object{"enabled": true, "username": owner, "password": "new-password"}
	f.as(owner, password).post("/api/v1/auth/setup", changed).want(200)
	body := vehicleBody(nil)
	f.as(owner, password).post("/api/v1/vehicles", body).want(401)
	f.as(owner, "new-password").post("/api/v1/vehicles", body).want(201)
}

func TestAuthSetupRejectsCredentialsThatCannotSignIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, c := range [][2]string{
		{"owner", "pässword"}, {"öwner", "password"}, {"a:b", "password"}, {"a", strings.Repeat("x", 73)},
	} {
		f.post("/api/v1/auth/setup", object{"enabled": true, "username": c[0], "password": c[1]}).want(400)
	}
	if f.Settings.System().Auth.Enabled {
		t.Error("enabled")
	}
}

func TestAuthVerify(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	verify := func(username, password string) answer {
		return f.post("/api/v1/auth/verify", object{"username": username, "password": password})
	}
	verify("any", "thing").want(200)
	f.enableBasic(nil).want(200)
	verify(owner, password).want(200)
	verify(owner, "wrong").want(401)
	verify("wrong", password).want(401)
	verify(owner, strings.Repeat("p", 80)).want(401)
	f.post("/api/v1/auth/verify", object{}).want(422)

	hash, err := f.hashPassword(httptest.NewRequest("GET", "/", nil), "pässword1")
	if err != nil {
		t.Fatal(err)
	}
	testkit.Update(t, f.Settings, object{"auth": object{"enabled": true, "username": "öwner", "passwordHash": hash}})
	if got := verify("öwner", "pässword1").want(400); !strings.Contains(got.Detail(), "quick-start") {
		t.Error(got.Text)
	}
	f.as("a", "b").post("/api/v1/vehicles", vehicleBody(nil)).want(401)
}

func TestVehicleChangesNeedCredentialsOnceConfigured(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := "/api/v1/vehicles/" + f.addCar(nil)
	f.enableBasic(nil).want(200)
	before := f.Settings.Vehicles()
	f.post("/api/v1/vehicles", vehicleBody(nil)).want(401)
	f.do("PATCH", path, object{"teslaHttpProxy": "https://evil.example"}).want(401)
	f.do("DELETE", path, nil).want(401)
	if !reflect.DeepEqual(f.Settings.Vehicles(), before) {
		t.Error("changed")
	}
	f.get(path).want(200)
	f.login = basic(owner, password)
	f.do("PATCH", path, object{"name": "A"}).want(200)
	f.do("DELETE", path, nil).want(200)
	f.addCar(nil)
}

func TestOverloadTokenCheck(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if !f.opens("") {
		t.Error("it is open by default")
	}
	token := f.enableToken("")
	f.login = "Bearer " + token
	f.get("/overload").want(202)
	f.login = basic(owner, password)
	f.get("/overload?token=" + token).want(202)
	for _, c := range [][2]string{
		{"", ""}, {"", "?token="}, {"", "?token=wr%C3%B6ng"}, {"Bearer wrong", ""}, {"Bearer", ""},
		{basic("owner", "owner"), ""}, {"", "?token=" + f.Settings.System().OverloadAuth.TokenHash},
		{"", "?token=" + token + "&token=x"},
	} {
		f.login = c[0]
		if got := f.get("/overload" + c[1]).want(401); !strings.HasPrefix(got.Header.Get("WWW-Authenticate"), "Bearer") {
			t.Error(got.Header)
		}
	}
}

func TestOverloadFailsClosedWithoutAUsableToken(t *testing.T) {
	t.Parallel()
	for _, stored := range []string{
		`{"enabled":true}`, `{"enabled":true,"tokenHash":"not-a-hash"}`, `{"enabled":true,"tokenHash":5}`,
		`{"enabled":"maybe"}`, `"on"`, `null`,
	} {
		dir := t.TempDir()
		content := `{"homeMaxAmps":21,"overloadAuth":` + stored + `}`
		if err := os.WriteFile(filepath.Join(dir, "system.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		f := fixtureWith(t, testkit.OpenStore(t, dir), dir)
		if f.Settings.System().HomeMaxAmps != 21 || f.opens("") || f.opens("not-a-hash") {
			t.Error(stored)
		}
	}
}

func TestTokenSurvivesAnUnrelatedBrokenSetting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.enableToken("")
	file := filepath.Join(f.dir, "system.json")
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), token) {
		t.Error("the token itself is stored")
	}
	broken := strings.Replace(string(content), `"homeMaxAmps": 30`, `"homeMaxAmps": "a lot"`, 1)
	if broken == string(content) {
		t.Fatal(broken)
	}
	if err := os.WriteFile(file, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	restarted := fixtureWith(t, testkit.OpenStore(t, f.dir), f.dir)
	if restarted.opens("") || !restarted.opens(token) {
		t.Error("wrong answer")
	}
}

func TestTokenRotation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.post(tokenPath, object{}).want(200)
	if !f.opens("") {
		t.Error("generating alone must change nothing")
	}
	f.post(tokenPath+"/activate", object{"token": "hunter2"}).want(409)
	old := f.enableToken("")
	pending := f.post(tokenPath, object{"currentToken": old}).want(200).JSON()["token"].(string)
	if !f.opens(old) || f.opens(pending) {
		t.Error("it took effect too early")
	}
	fresh := f.enableToken(old)
	if fresh == old || !f.opens(fresh) || f.opens(old) {
		t.Error("not replaced")
	}
	f.post(tokenPath+"/activate", object{"token": fresh}).want(200)
	f.post(tokenPath+"/activate", object{"currentToken": fresh, "token": pending}).want(409)
}

func TestTokenChangesNeedBasicAuthOnceConfigured(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.enableToken("")
	f.enableBasic(object{"currentOverloadToken": token}).want(200)
	before := f.Settings.System().OverloadAuth
	for _, action := range []string{"", "/activate", "/disable"} {
		f.post(tokenPath+action, object{"currentToken": token, "token": token}).want(401)
	}
	if f.Settings.System().OverloadAuth != before {
		t.Error("changed")
	}
	f.login = basic(owner, password)
	fresh := f.enableToken("")
	if !f.opens(fresh) {
		t.Error("the owner can replace a lost token")
	}
	f.post(tokenPath+"/disable", object{}).want(200)
	if !f.opens("") {
		t.Error("not disabled")
	}
}

func TestTokenChangesNeedTheCurrentTokenWithoutBasicAuth(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.enableToken("")
	before := f.Settings.System()
	for _, current := range []any{nil, "", "wrong"} {
		for _, action := range []string{"", "/activate", "/disable"} {
			f.post(tokenPath+action, object{"currentToken": current, "token": "x"}).want(403)
		}
		f.enableBasic(object{"currentOverloadToken": current}).want(403)
	}
	for _, action := range []string{"", "/activate", "/disable"} {
		f.post(tokenPath+action, `{"currentToken": "\ud800", "token": "\ud800"}`).want(403)
	}
	if !reflect.DeepEqual(f.Settings.System(), before) {
		t.Error("changed")
	}
	f.post(tokenPath+"/disable", object{"currentToken": token}).want(200)
	if got := f.Settings.System().OverloadAuth; got != (settings.OverloadAuth{}) {
		t.Error(got)
	}
}

func TestDiscardingATokenLeavesAnotherOneActive(t *testing.T) {
	t.Parallel()
	for _, protect := range []bool{false, true} {
		f := newFixture(t)
		if protect {
			f.protected()
		}
		other := f.enableToken("")
		discard := func(token string) any {
			return f.post(tokenPath+"/disable", object{"currentToken": token, "onlyToken": token}).want(200).JSON()["changed"]
		}
		if discard("the-wizards-token") != false || f.opens("") || !f.opens(other) {
			t.Error("the other token was touched")
		}
		if discard(other) != true || !f.opens("") {
			t.Error("not discarded")
		}
	}
}

func TestAFailedTokenSaveChangesNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	old := f.enableToken("")
	fresh := f.post(tokenPath, object{"currentToken": old}).JSON()["token"].(string)
	restore := testkit.BreakFolder(t, f.dir)
	f.post(tokenPath+"/activate", object{"currentToken": old, "token": fresh}).want(500)
	restore()
	if !f.opens(old) || f.opens(fresh) {
		t.Error("a token that is not saved is in use")
	}
	f.post(tokenPath+"/activate", object{"currentToken": old, "token": fresh}).want(200)
	if !f.opens(fresh) {
		t.Error("the retry did not work")
	}
}

func TestConfigNeitherReturnsNorChangesSecrets(t *testing.T) {
	t.Parallel()
	f := newFixture(t).protected()
	token := f.enableToken("")
	before := f.Settings.System()
	body := object{
		"homeMaxAmps": 22, "overloadAuth": object{"enabled": false, "tokenHash": ""}, "auth": object{"enabled": false},
	}
	for _, got := range []answer{f.get("/api/v1/config").want(200), f.post("/api/v1/config", body).want(200)} {
		public := got.JSON()
		if !reflect.DeepEqual(public["overloadAuth"], object{"enabled": true, "tokenSet": true}) ||
			!reflect.DeepEqual(public["auth"], object{"enabled": true, "username": owner}) ||
			strings.Contains(got.Text, before.OverloadAuth.TokenHash) || strings.Contains(got.Text, before.Auth.PasswordHash) {
			t.Error(got.Text)
		}
	}
	after := f.Settings.System()
	if after.Auth != before.Auth || after.OverloadAuth != before.OverloadAuth || !f.opens(token) {
		t.Error("changed")
	}
}

func TestConcurrentConfigSavesKeepTheToken(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	stop := make(chan struct{})
	var writer sync.WaitGroup
	writer.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = f.Settings.UpdateSystem(object{"homeMaxAmps": 20.0})
			}
		}
	})
	token := ""
	for range 20 {
		token = f.enableToken(token)
		if !f.opens(token) {
			t.Error("the token was lost")
		}
	}
	close(stop)
	writer.Wait()
}

func TestTheAccessLogHidesTokens(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	testkit.Update(t, f.Settings, object{"overloadAuth": object{"enabled": true}})
	for _, key := range []string{"token", "a=1&token", "%74oken", "TOKEN"} {
		f.get("/overload?" + key + "=s3cret-value").want(401)
	}
	if log := f.access.String() + f.log.String(); strings.Contains(log, "s3cret") || !strings.Contains(log, "GET /overload?[redacted]") {
		t.Error(log)
	}
}

func signInBody(changes object) object {
	body := object{
		"client_id": "cid", "client_secret": "shh", "redirect_uri": "https://me.example/done.html",
		"proxy_url": "https://192.168.1.2:4443",
	}
	for name, value := range changes {
		body[name] = value
	}
	return body
}

func (f *fixture) beginSignIn() (state string, address *url.URL) {
	f.t.Helper()
	got := f.post("/auth/start", signInBody(nil)).want(200).JSON()
	address, err := url.Parse(got["auth_url"].(string))
	if err != nil {
		f.t.Fatal(err)
	}
	return got["state"].(string), address
}

func (f *fixture) teslaSignsIn() {
	f.fleet.Answer(func(sent testkit.Sent) testkit.Reply {
		if sent.Method == "POST" {
			return testkit.Reply{Body: object{"access_token": "at</script>", "refresh_token": "rt"}}
		}
		return testkit.Reply{Body: object{"response": []any{object{"vin": vin}}}}
	})
}

func TestSignInStart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	state, address := f.beginSignIn()
	query := address.Query()
	if address.Host != "auth.tesla.com" || query.Get("state") != state || query.Get("client_id") != "cid" ||
		query.Get("response_type") != "code" || query.Get("code_challenge_method") != "S256" ||
		strings.Contains(address.String(), "shh") {
		t.Error(address)
	}
	for _, proxy := range []string{
		"ftp://x", "http://", "not a url", "http://127.0.0.1", "https://[::1]:4443", "http://169.254.169.254", "http://%zz",
	} {
		f.post("/auth/start", signInBody(object{"proxy_url": proxy})).want(400)
		f.post("/auth/vehicles", object{"access_token": "a", "proxy_url": proxy}).want(400)
	}
	f.post("/auth/start", object{}).want(422)
}

func TestSignInThroughTheCallback(t *testing.T) {
	t.Parallel()
	for _, page := range []string{"/auth/callback", "/done.html"} {
		f := newFixture(t)
		f.teslaSignsIn()
		state, address := f.beginSignIn()
		got := f.get(page + "?code=abc&state=" + state).want(200)
		if !strings.HasPrefix(got.Header.Get("Content-Type"), "text/html") || strings.Contains(got.Text, "at</script>") ||
			!strings.Contains(got.Text, `"type":"tesla-auth-callback"`) || strings.Contains(got.Text, `"error"`) {
			t.Error(got.Text)
		}
		sent := f.fleet.Sent()
		form, err := url.ParseQuery(sent[0].Body)
		if err != nil {
			t.Fatal(err)
		}
		challenge := sha256.Sum256([]byte(form.Get("code_verifier")))
		if form.Get("client_secret") != "shh" || form.Get("code") != "abc" ||
			base64.RawURLEncoding.EncodeToString(challenge[:]) != address.Query().Get("code_challenge") {
			t.Error(sent[0])
		}
		want := object{
			"access_token": "at</script>", "refresh_token": "rt", "client_id": "cid",
			"proxy_url": "https://192.168.1.2:4443", "region": "eu", "vehicles": []any{object{"vin": vin}},
		}
		if got := f.get("/auth/result/" + state).want(200).JSON(); !reflect.DeepEqual(got, want) {
			t.Error(got)
		}
		f.get("/auth/result/" + state).want(404)
		if got := f.get(page + "?code=abc&state=" + state); !strings.Contains(got.Text, "Invalid or expired") {
			t.Error("a code must work only once")
		}
	}
}

func TestOnlyTheDashboardGetsTheTokens(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.teslaSignsIn()
	for origin, target := range map[string]string{
		"http://192.168.0.2:8000": "http://192.168.0.2:8000", "https://home.example": "https://home.example",
		"": "", "null": "", "file://x": "", "http://%zz": "",
	} {
		body, err := json.Marshal(signInBody(nil))
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/auth/start", strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		state := f.send(r).want(200).JSON()["state"].(string)
		page := f.get("/auth/callback?code=abc&state=" + state).want(200).Text
		if !strings.Contains(page, `"target":"`+target+`"`) || !strings.Contains(page, `"access_token"`) {
			t.Errorf("%q: %s", origin, page[strings.Index(page, `{"`):])
		}
	}
	if page := f.get("/auth/callback?code=a&state=b").Text; !strings.Contains(page, `"target":"*"`) || strings.Contains(page, "access_token\"") {
		t.Error("an error page must reach the wizard and hold no tokens")
	}
}

func TestCallbackErrorsAreAPage(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	got := f.get("/auth/callback?code=abc&state=invalid_state").want(200)
	if !strings.Contains(got.Text, "tesla-auth-callback") || !strings.Contains(got.Text, "Invalid or expired") ||
		strings.Contains(got.Text, "__MESSAGE__") {
		t.Error(got.Text)
	}
	missing := f.get("/auth/callback?state=x").want(422)
	want := object{"detail": []any{object{
		"type": "missing", "loc": []any{"query", "code"}, "msg": "Field required", "input": nil,
	}}}
	if !reflect.DeepEqual(missing.JSON(), want) {
		t.Error(missing.Text)
	}
}

func TestSignInExchange(t *testing.T) {
	t.Parallel()
	exchange := func(f *fixture, issuer any) answer {
		state, _ := f.beginSignIn()
		return f.post("/auth/exchange", object{"code": "abc", "state": state, "issuer": issuer})
	}
	f := newFixture(t)
	f.teslaSignsIn()
	exchange(f, "https://evil.example/oauth2/v3").want(400)
	if sent := f.fleet.Sent(); sent != nil {
		t.Errorf("the secret was sent: %v", sent)
	}
	exchange(f, "https://auth.tesla.com/oauth2/v3/").want(200)
	if sent := f.fleet.Sent(); sent[0].URL != "https://auth.tesla.com/oauth2/v3/token" {
		t.Error(sent)
	}
	f.post("/auth/exchange", object{}).want(422)

	f.fleet.Always(400, "")
	if got := exchange(f, nil).want(502); !strings.HasPrefix(got.Detail(), "Token exchange failed") {
		t.Error(got.Text)
	}
	f.fleet.Always(200, object{"access_token": "only"})
	exchange(f, nil).want(502)
	f.fleet.Answer(func(sent testkit.Sent) testkit.Reply {
		if sent.Method == "GET" {
			return testkit.Reply{Status: 500}
		}
		return testkit.Reply{Body: object{"access_token": "a", "refresh_token": "r"}}
	})
	if got := exchange(f, nil).want(200).JSON(); !reflect.DeepEqual(got["vehicles"], []any{}) {
		t.Error(got)
	}
}

func TestSignInsExpire(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.teslaSignsIn()
	late, _ := f.beginSignIn()
	f.now = f.now.Add(sessionTTL + time.Second)
	if got := f.post("/auth/exchange", object{"code": "c", "state": late}).want(400); got.Detail() != "OAuth session expired." {
		t.Error(got.Text)
	}
	abandoned, _ := f.beginSignIn()
	done, _ := f.beginSignIn()
	uncollected, _ := f.beginSignIn()
	f.post("/auth/exchange", object{"code": "c", "state": done}).want(200)
	f.post("/auth/exchange", object{"code": "c", "state": uncollected}).want(200)
	f.now = f.now.Add(resultTTL + time.Second)
	if got := f.get("/auth/result/" + done).want(404); got.Detail() != "Result expired." {
		t.Error(got.Text)
	}
	f.now = f.now.Add(sessionTTL)
	f.beginSignIn()
	if _, kept := f.oauth.sessions[abandoned]; kept || len(f.oauth.results) != 0 {
		t.Error("expired sign-ins were kept")
	}
}

func TestVehiclesOfANewSignIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.teslaSignsIn()
	body := object{"access_token": "at", "proxy_url": "https://proxy:4443", "region": "na"}
	f.post("/auth/vehicles", body).want(200)
	if sent := f.fleet.Sent(); !strings.Contains(sent[0].URL, ".na.") || sent[0].Token != "Bearer at" {
		t.Error(sent)
	}
	f.post("/auth/vehicles", object{}).want(422)
	f.fleet.Down()
	f.post("/auth/vehicles", body).want(502)
}

func TestTheCallbackPageIsValidScript(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	page := f.get("/auth/callback?code=a&state=b").Text
	start := strings.Index(page, `{"type"`)
	var message object
	if start < 0 || json.NewDecoder(strings.NewReader(page[start:])).Decode(&message) != nil || message["error"] == nil {
		t.Error(page)
	}
	r := httptest.NewRequest("GET", "/", nil)
	if given, err := basicLogin(r); given != nil || err != nil {
		t.Error(given, err)
	}
}

// A flood of logins must neither take the whole processor nor lock the owner out.
func TestAFloodOfLoginsIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t).protected()
	f.get("/api/v1/vehicles").want(200)
	id := f.addCar(nil)
	f.proxy.Always(200, accepted)
	for range cap(f.hashing) {
		f.hashing <- struct{}{}
	}
	guess := object{"username": owner, "password": "guess"}
	var waiting sync.WaitGroup
	ctx, cancel := context.WithCancel(t.Context())
	for range maxWaiting {
		waiting.Go(func() {
			r := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/auth/verify", strings.NewReader(`{"username":"owner","password":"guess"}`))
			r.Header.Set("Content-Type", "application/json")
			f.as("", "").send(r)
		})
	}
	for f.waiting.Load() < maxWaiting {
		time.Sleep(time.Millisecond)
	}
	f.as("", "").post("/api/v1/auth/verify", guess).want(503)
	f.as(owner, "guess").post("/api/v1/vehicles/"+id+"/doors/lock", nil).want(503)
	f.post("/api/v1/vehicles/"+id+"/doors/lock", nil).want(200)
	cancel()
	waiting.Wait()
	for range cap(f.hashing) {
		<-f.hashing
	}
	f.as("", "").post("/api/v1/auth/verify", guess).want(401)
}

func TestALoginThatCannotBeReadIsNotReplaced(t *testing.T) {
	t.Parallel()
	for _, content := range []string{"{", `{"auth": {"enabled": "perhaps"}}`} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "system.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		f := fixtureWith(t, testkit.OpenStore(t, dir), dir)
		if answer := f.enableBasic(nil).want(403); !strings.Contains(answer.Detail(), "cannot be read") {
			t.Error(answer.Detail())
		}
		f.post("/api/v1/vehicles", vehicleBody(nil)).want(403)
		if warnings := f.get("/api/v1/status").want(200).JSON()["configWarnings"].([]any); len(warnings) != 1 {
			t.Error(warnings)
		}
	}
}

func TestLongUsernamesDoNotFillTheLog(t *testing.T) {
	t.Parallel()
	f := newFixture(t).protected()
	id := f.addCar(nil)
	f.as(strings.Repeat("x", 5000), "guess").post("/api/v1/vehicles/"+id+"/wake", nil).want(401)
	if len(f.log.String()) > 1000 {
		t.Error(len(f.log.String()))
	}
}

func TestPendingSignInsAreLimited(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	start := object{"client_id": "c", "redirect_uri": "https://e/x", "proxy_url": "http://proxy:4443"}
	var states []string
	for range maxSessions + 5 {
		states = append(states, f.post("/auth/start", start).want(200).JSON()["state"].(string))
		f.now = f.now.Add(time.Second)
	}
	if len(f.oauth.sessions) != maxSessions {
		t.Error(len(f.oauth.sessions))
	}
	if _, known := f.oauth.sessions[states[4]]; known {
		t.Error("the oldest should have been dropped")
	}
	start["client_secret"] = strings.Repeat("x", maxAuthStart)
	f.post("/auth/start", start).want(413)
	for _, address := range []string{"https://user@proxy:4443", "http://localhost:4443"} {
		f.post("/auth/start", object{"client_id": "c", "redirect_uri": "x", "proxy_url": address}).want(400)
	}
}

func TestExpiredSignInsAreDropped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := oauthStore{sessions: map[string]oauthSession{}, results: map[string]oauthResult{}}
		store.begin("a", oauthSession{expires: time.Now().Add(sessionTTL)}, time.Now)
		store.finish("b", oauthResult{expires: time.Now().Add(resultTTL)}, time.Now)
		time.Sleep(sessionTTL + 2*time.Minute)
		store.mu.Lock()
		defer store.mu.Unlock()
		if len(store.sessions)+len(store.results) != 0 || store.sweeping {
			t.Error("still there")
		}
	})
}
