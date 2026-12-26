package api

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

// protection lists every route and who may call it. A new route fails the test below until it
// is added here.
var protection = map[string]guard{
	"GET /openapi.json":                            open,
	"GET /docs":                                    open,
	"GET /redoc":                                   open,
	"GET /api/v1/status":                           open,
	"POST /api/v1/test-energy-monitor":             credentialsIfSet,
	"GET /api/v1/config":                           open,
	"POST /api/v1/config/validate":                 credentialsIfSet,
	"POST /api/v1/config":                          credentialsIfSet,
	"GET /api/v1/vehicles":                         open,
	"POST /api/v1/vehicles":                        credentialsIfSet,
	"GET /api/v1/vehicles/{id}":                    open,
	"PATCH /api/v1/vehicles/{id}":                  credentialsIfSet,
	"DELETE /api/v1/vehicles/{id}":                 credentialsIfSet,
	"GET /api/v1/vehicles/{id}/tesla-vehicles":     credentialsIfSet,
	"POST /api/v1/vehicles/{id}/wake":              credentials,
	"POST /api/v1/vehicles/{id}/charge-limit":      credentials,
	"POST /api/v1/vehicles/{id}/refresh":           credentials,
	"POST /api/v1/vehicles/{id}/charge/start":      credentials,
	"POST /api/v1/vehicles/{id}/charge/stop":       credentials,
	"POST /api/v1/vehicles/{id}/charge-amps":       credentials,
	"POST /api/v1/vehicles/{id}/charge-port/open":  credentials,
	"POST /api/v1/vehicles/{id}/charge-port/close": credentials,
	"POST /api/v1/vehicles/{id}/climate/start":     credentials,
	"POST /api/v1/vehicles/{id}/climate/stop":      credentials,
	"POST /api/v1/vehicles/{id}/doors/lock":        credentials,
	"POST /api/v1/vehicles/{id}/doors/unlock":      credentials,
	"POST /api/v1/vehicles/{id}/flash-lights":      credentials,
	"POST /api/v1/vehicles/{id}/sentry-mode":       credentials,
	"POST /auth/start":                             open,
	"GET /auth/callback":                           open,
	"GET /done.html":                               open,
	"GET /auth/result/{state}":                     open,
	"POST /auth/exchange":                          open,
	"POST /auth/vehicles":                          open,
	"POST /api/v1/auth/setup":                      inHandler,
	"POST /api/v1/auth/verify":                     open,
	"POST /api/v1/auth/overload-token":             inHandler,
	"POST /api/v1/auth/overload-token/activate":    inHandler,
	"POST /api/v1/auth/overload-token/disable":     inHandler,
	"GET /api/v1/history":                          open,
	"GET /api/v1/history/{num_records}":            open,
	"GET /overload":                                overloadToken,
	"POST /underload":                              open,
	"GET /assets/{path...}":                        open,
	"HEAD /assets/{path...}":                       open,
	"GET /":                                        open,
	"GET /{path...}":                               open,
}

func TestEveryRouteIsProtectedAsListed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := f.addCar(nil)
	f.enableBasic(nil).want(200)
	testkit.Update(t, f.Settings, object{"overloadAuth": object{"enabled": true}})
	if len(f.routes) != len(protection) {
		t.Errorf("%d routes, %d listed", len(f.routes), len(protection))
	}
	for _, rt := range f.routes {
		name := rt.method + " " + rt.path
		want, listed := protection[name]
		if !listed || want != rt.guard {
			t.Errorf("%s has protection %d, listed as %d (%v)", name, rt.guard, want, listed)
			continue
		}
		path := strings.NewReplacer("{id}", id, "{num_records}", "5", "{path...}", "x").Replace(rt.path)
		got := f.do(rt.method, path, object{"enabled": false, "token": "x"}).Status
		if want == open && (got == 401 || got == 403) || want != open && got != 401 {
			t.Errorf("%s without credentials: %d", name, got)
		}
	}
	for _, sent := range append(f.proxy.Sent(), f.fleet.Sent()...) {
		if sent.Method != "GET" {
			t.Errorf("a command reached Tesla: %v", sent)
		}
	}
	if len(f.Settings.Vehicles()) != 1 || !f.authConfigured() {
		t.Error("something changed without credentials")
	}
}

func TestUnknownRoutesAndMethods(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, c := range []struct {
		method, path string
		status       int
		detail       string
		allow        string
	}{
		{"POST", "/overload", 405, "Method Not Allowed", "GET"},
		{"POST", "/no/such/thing", 405, "Method Not Allowed", "GET"},
		{"PUT", "/api/v1/vehicles", 405, "Method Not Allowed", "GET"},
		{"PUT", "/api/v1/vehicles/", 405, "Method Not Allowed", "GET"},
		{"GET", "/no/such/thing", 404, "Not found", ""},
		{"GET", "/api/v1/vehicles/x", 404, "Vehicle x not found", ""},
		{"GET", "/assets/none.js", 404, "Not Found", ""},
		{"POST", "/underload", 501, "", ""},
	} {
		got := f.do(c.method, c.path, nil)
		if got.Status != c.status || got.Detail() != c.detail || got.Header.Get("Allow") != c.allow {
			t.Errorf("%s %s: %d %s %q", c.method, c.path, got.Status, got.Text, got.Header.Get("Allow"))
		}
	}
	f.routes = f.routes[:3]
	if got := f.get("/nothing"); got.Status != 404 || got.Detail() != "Not Found" {
		t.Errorf("without a catch-all: %d %s", got.Status, got.Text)
	}
}

func TestDashboardFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if got := f.get("/").want(503); !strings.HasPrefix(got.Detail(), "Dashboard not built.") {
		t.Error(got.Text)
	}
	f.writeFile("index.html", "the app")
	f.writeFile("icon.svg", "<svg/>")
	f.writeFile("assets/app.js", "code")
	secret := filepath.Join(filepath.Dir(f.Dashboard), "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(f.Dashboard, "link.txt")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/": "the app", "/settings": "the app", "/vehicles/a/b": "the app", "/icon.svg": "<svg/>",
		"/assets/app.js": "code", "/assets": "the app", "/link.txt": "the app",
	} {
		if got := f.get(path).want(200); got.Text != want {
			t.Errorf("%s: %q", path, got.Text)
		}
	}
	for _, path := range []string{"/../secret.txt", "/%2e%2e/secret.txt", "//etc/passwd", "/a/../../secret.txt"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.URL.Path = strings.ReplaceAll(path, "%2e", ".")
		if got := f.send(r); got.Status != 404 {
			t.Errorf("%s: %d %q", path, got.Status, got.Text)
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.URL.Path = "/assets/../../secret.txt"
	f.send(r).want(404)
	if got := f.do("HEAD", "/assets/app.js", nil).want(200); got.Header.Get("Content-Length") != "4" {
		t.Error(got.Header)
	}
	if got := f.get("/icon.svg"); got.Header.Get("Content-Type") != "image/svg+xml" {
		t.Error(got.Header)
	}
}

func TestDocumentation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if got := f.get("/openapi.json").want(200); got.JSON()["openapi"] == nil {
		t.Error(got.Text)
	}
	for path, want := range map[string]string{"/docs": "swagger-ui", "/redoc": "redoc"} {
		if got := f.get(path).want(200); !strings.Contains(got.Text, want) {
			t.Errorf("%s: %s", path, got.Text)
		}
	}
}

func TestCrashIsAnError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.Overload = nil
	if got := f.get("/overload").want(500); got.Detail() != "Internal Server Error" {
		t.Error(got.Text)
	}
	if !strings.Contains(f.log.String(), "Request crashed") || !strings.Contains(f.access.String(), `"GET /overload HTTP/1.1" 500`) {
		t.Error(f.log, f.access)
	}
}

func TestBodyLimitsAndTypes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.post("/api/v1/config", `{"hostIp":"`+strings.Repeat("a", maxBody)+`"}`).want(413)
	r := httptest.NewRequest("POST", "/api/v1/config", strings.NewReader(`{"homeMaxAmps":5}`))
	r.Header.Set("Content-Type", "text/plain")
	f.send(r).want(422)
	if f.Settings.System().HomeMaxAmps != 30 {
		t.Error("a body that is not JSON was used")
	}
	f.post("/api/v1/config", `{"homeMaxAmps":1e999}`).want(422)
}

func TestOtherWebsitesCannotChangeAnythingWithoutALogin(t *testing.T) {
	t.Parallel()
	_, dir := testkit.Store(t)
	if err := os.WriteFile(filepath.Join(dir, "system.json"), []byte(`{"corsOrigins":["*","https://a.example"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := fixtureWith(t, testkit.OpenStore(t, dir), dir)
	from := func(path, origin, site string) answer {
		r := httptest.NewRequest("POST", path, strings.NewReader(`{"homeMaxAmps":99,"enabled":true,"username":"x","password":"y","ip":"127.0.0.1"}`))
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		return f.send(r)
	}
	for _, path := range []string{
		"/api/v1/config", "/api/v1/config/validate", "/api/v1/test-energy-monitor", "/api/v1/vehicles",
		"/api/v1/auth/setup", "/api/v1/auth/overload-token",
	} {
		for _, c := range [][2]string{{"https://evil.example", ""}, {"https://evil.example", "cross-site"}, {"null", ""}} {
			if got := from(path, c[0], c[1]).want(403); !strings.Contains(got.Detail(), "corsOrigins") {
				t.Error(path, c, got.Text)
			}
		}
	}
	if f.Settings.System().HomeMaxAmps != 30 || f.authConfigured() || len(f.Settings.Vehicles()) != 0 {
		t.Error("another website changed something")
	}
	for _, c := range [][2]string{{"", ""}, {"http://example.com", ""}, {"http://localhost:5173", "same-origin"}, {"https://a.example", "cross-site"}} {
		from("/api/v1/config", c[0], c[1]).want(200)
	}
	f.enableBasic(nil).want(200)
	from("/api/v1/config", "", "").want(401)
	f.login = basic(owner, password)
	from("/api/v1/config", "https://b.example", "cross-site").want(200)
}

func TestTheDocumentationPagesPinTheirScripts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, path := range []string{"/docs", "/redoc"} {
		page := f.get(path).want(200).Text
		if external := strings.Count(page, `="https://`); external == 0 || external != strings.Count(page, `integrity="sha384-`) {
			t.Errorf("%s loads something that is not pinned", path)
		}
	}
}

func TestCORS(t *testing.T) {
	t.Parallel()
	store, dir := testkit.Store(t)
	open := fixtureWith(t, store, dir)
	if err := os.WriteFile(filepath.Join(dir, "system.json"), []byte(`{"corsOrigins":["https://a.example"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	listed := fixtureWith(t, testkit.OpenStore(t, dir), dir)
	for _, c := range []struct {
		name                string
		f                   *fixture
		origin, method      string
		status              int
		allowed, credential string
	}{
		{"any origin", open, "https://x.example", "", 200, "*", ""},
		{"any origin preflight", open, "https://x.example", "PATCH", 200, "*", ""},
		{"unknown method", open, "https://x.example", "TRACE", 400, "*", ""},
		{"listed", listed, "https://a.example", "", 200, "https://a.example", "true"},
		{"listed preflight", listed, "https://a.example", "POST", 200, "https://a.example", "true"},
		{"not listed", listed, "https://b.example", "", 200, "", "true"},
		{"not listed preflight", listed, "https://b.example", "POST", 400, "", "true"},
		{"same origin", listed, "", "", 200, "", ""},
	} {
		method := "GET"
		if c.method != "" {
			method = "OPTIONS"
		}
		r := httptest.NewRequest(method, "/api/v1/config", nil)
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.method != "" {
			r.Header.Set("Access-Control-Request-Method", c.method)
			r.Header.Set("Access-Control-Request-Headers", "authorization")
		}
		got := c.f.send(r)
		if got.Status != c.status || got.Header.Get("Access-Control-Allow-Origin") != c.allowed ||
			got.Header.Get("Access-Control-Allow-Credentials") != c.credential {
			t.Errorf("%s: %d %v", c.name, got.Status, got.Header)
		}
		if c.method != "" && got.Header.Get("Access-Control-Allow-Headers") != "authorization" {
			t.Errorf("%s: %v", c.name, got.Header)
		}
	}
	r := httptest.NewRequest("GET", "/api/v1/vehicles/none", nil)
	r.Header.Set("Origin", "https://a.example")
	if got := listed.send(r).want(404); got.Header.Get("Access-Control-Allow-Origin") == "" {
		t.Error("errors need the headers too")
	}
}
