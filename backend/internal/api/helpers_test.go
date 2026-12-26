package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/energy"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/history"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/monitor"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/overload"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/telemetry"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

const (
	owner    = "owner"
	password = "owner-password"
	vin      = "5YJYGDEE1MF000001"
	mainIP   = "192.168.1.10"
	otherIP  = "192.168.1.20"
)

type object = map[string]any

// fixture is the whole app without its background jobs. Refreshes and overload sessions are
// collected instead of started.
type fixture struct {
	*API
	t         *testing.T
	dir       string
	devices   *testkit.Net
	fleet     *testkit.Net
	proxy     *testkit.Net
	log       *testkit.Log
	access    *testkit.Log
	now       time.Time
	refreshes []func()
	sessions  []func()
	login     string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store, dir := testkit.Store(t)
	return fixtureWith(t, store, dir)
}

func fixtureWith(t *testing.T, store *settings.Store, dir string) *fixture {
	t.Helper()
	f := &fixture{
		t: t, dir: dir, devices: &testkit.Net{}, fleet: &testkit.Net{}, proxy: &testkit.Net{},
		log: &testkit.Log{}, access: &testkit.Log{}, now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	log := f.log.Logger()
	clock := func() time.Time { return f.now }
	client := &tesla.Client{Fleet: f.fleet, Proxy: f.proxy, Sleep: func(time.Duration) bool { return true }, Log: log}
	reader := meter.NewReader(f.devices)
	checker := energy.NewChecker(reader, log)
	checker.Resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "localhost":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		case "shelly.local":
			return []netip.Addr{netip.MustParseAddr("192.168.1.30"), netip.MustParseAddr("fe80::1%en0")}, nil
		}
		return nil, testkit.ErrDown
	}
	cache := telemetry.NewCache(func(v settings.Vehicle) (tesla.Data, error) { return client.Car(v).Data() }, log)
	cache.Now = clock
	cache.Start = func(run func()) { f.refreshes = append(f.refreshes, run) }
	database := history.DB{Path: filepath.Join(t.TempDir(), "history.db")}
	handler := &overload.Handler{
		Settings: store, Car: func(v settings.Vehicle) overload.Car { return client.Car(v) },
		Invalidate: cache.Invalidate, Consumption: reader.Consumption, Save: database.Save,
		Sleep: func(time.Duration) bool { return true }, Now: clock, Log: log,
		Start: func(run func()) { f.sessions = append(f.sessions, run) },
	}
	sources := energy.NewSources(reader, log)
	sources.Now = clock
	f.API = New(Deps{
		Settings: store, Checker: checker, Meter: reader, Sources: sources, Telemetry: cache, Overload: handler,
		Monitor: &monitor.Main{
			Settings: store.System, Read: reader.Consumption, Trigger: handler.Trigger, Busy: handler.Active,
			Restore: handler.Restore, Now: clock, Log: log,
		},
		Tesla: client, History: database, Dashboard: filepath.Join(t.TempDir(), "dist"),
		Log: log, AccessLog: f.access.Logger(), Now: clock,
	})
	f.BcryptCost = bcrypt.MinCost
	return f
}

type answer struct {
	t      *testing.T
	Status int
	Header http.Header
	Text   string
}

func (a answer) JSON() object {
	a.t.Helper()
	var body object
	if err := json.Unmarshal([]byte(a.Text), &body); err != nil {
		a.t.Fatalf("not an object: %s", a.Text)
	}
	return body
}

func (a answer) Detail() string {
	a.t.Helper()
	detail, _ := a.JSON()["detail"].(string)
	return detail
}

func (a answer) want(status int) answer {
	a.t.Helper()
	if a.Status != status {
		a.t.Fatalf("status %d, want %d: %s", a.Status, status, a.Text)
	}
	return a
}

func basic(username, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
}

func (f *fixture) send(r *http.Request) answer {
	f.t.Helper()
	if f.login != "" && r.Header.Get("Authorization") == "" {
		r.Header.Set("Authorization", f.login)
	}
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return answer{t: f.t, Status: w.Code, Header: w.Header(), Text: w.Body.String()}
}

func (f *fixture) do(method, path string, body any) answer {
	f.t.Helper()
	content := ""
	if text, isText := body.(string); isText {
		content = text
	} else if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		content = string(encoded)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(content))
	r.Header.Set("Content-Type", "application/json")
	return f.send(r)
}

func (f *fixture) get(path string) answer { f.t.Helper(); return f.do("GET", path, nil) }

func (f *fixture) post(path string, body any) answer { f.t.Helper(); return f.do("POST", path, body) }

// as returns the same app for a caller with these credentials; empty ones mean none.
func (f *fixture) as(username, password string) *fixture {
	other := *f
	other.login = ""
	if username != "" {
		other.login = basic(username, password)
	}
	return &other
}

func (f *fixture) enableBasic(extra object) answer {
	f.t.Helper()
	body := object{"enabled": true, "username": owner, "password": password}
	maps.Copy(body, extra)
	return f.post("/api/v1/auth/setup", body)
}

// protected turns Basic Auth on and signs in.
func (f *fixture) protected() *fixture {
	f.t.Helper()
	f.enableBasic(nil).want(200)
	f.login = basic(owner, password)
	return f
}

func vehicleBody(changes object) object {
	body := object{
		"name": "Model Y", "vin": vin, "teslaVehicleId": "777", "teslaAccessToken": "at_test",
		"teslaRefreshToken": "rt_test", "teslaHttpProxy": "http://localhost:4443", "teslaClientId": "cid_test",
		"chargerMaxAmps": 32.0, "chargerMinAmps": 6.0, "priority": 1, "enabled": true,
	}
	maps.Copy(body, changes)
	return body
}

func (f *fixture) addCar(changes object) string {
	f.t.Helper()
	return f.post("/api/v1/vehicles", vehicleBody(changes)).want(201).JSON()["id"].(string)
}

// cacheTelemetry makes the cache hold something for the car.
func (f *fixture) cacheTelemetry(id string) {
	f.t.Helper()
	vehicle, _ := f.Settings.Vehicle(id)
	f.Telemetry.Refresh(vehicle)
	f.runRefreshes()
	if f.Telemetry.Age(id) == nil {
		f.t.Fatal("nothing was cached")
	}
	f.proxy.Sent()
}

func (f *fixture) runRefreshes() {
	pending := f.refreshes
	f.refreshes = nil
	for _, run := range pending {
		run()
	}
}

func (f *fixture) writeFile(name, content string) {
	f.t.Helper()
	path := filepath.Join(f.Dashboard, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

var accepted = object{"response": object{"result": true, "reason": ""}}

func rejected(reason string) object {
	return object{"response": object{"result": false, "reason": reason}}
}
