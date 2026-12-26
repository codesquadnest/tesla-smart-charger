package api

import (
	"context"
	"encoding/json"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

// watched gives the app a main meter and runs its monitor, whose first poll is 15 s away.
func (f *fixture) watched() *fixture {
	f.t.Helper()
	testkit.Update(f.t, f.Settings, object{"energyMonitorIp": mainIP})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.Monitor.Run(ctx); close(done) }()
	f.t.Cleanup(func() { cancel(); <-done })
	for !f.Monitor.Active() {
		runtime.Gosched()
	}
	return f
}

func withCar(t *testing.T, changes object) (*fixture, string) {
	t.Helper()
	f := newFixture(t).protected()
	f.proxy.Always(200, accepted)
	return f, "/api/v1/vehicles/" + f.addCar(changes)
}

func idOf(path string) string { return path[strings.LastIndex(path, "/")+1:] }

func TestCommandsAreRefusedWithoutBasicAuth(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := "/api/v1/vehicles/" + f.addCar(nil)
	f.login = basic(owner, password)
	if got := f.post(path+"/wake", nil).want(403); !strings.Contains(got.Detail(), "Basic Auth is not enabled") {
		t.Error(got.Text)
	}
	testkit.Update(t, f.Settings, object{"auth": object{"enabled": true, "username": owner, "passwordHash": ""}})
	f.post(path+"/wake", nil).want(403)
	if sent := f.fleet.Sent(); sent != nil {
		t.Error(sent)
	}
}

func TestBadCredentialsAreRejected(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, nil)
	for _, authorization := range []string{
		"none", basic(owner, "wrong"), basic("wrong", password), basic("wrong", "wrong"),
		basic(owner, strings.Repeat("p", 80)), basic(owner, password+strings.Repeat("x", 80)),
		"Basic !!!", "Basic", basic("öwner", password), "Basic b3duZXI=", "Bearer x",
	} {
		f.login = authorization
		got := f.post(path+"/doors/unlock", nil)
		if got.Status != 401 || !strings.HasPrefix(got.Header.Get("WWW-Authenticate"), "Basic") {
			t.Errorf("%q: %d %v", authorization, got.Status, got.Header)
		}
	}
	if sent := f.proxy.Sent(); sent != nil {
		t.Error(sent)
	}
	f.login = strings.Replace(basic(owner, password), "Basic", "bASIC", 1)
	f.post(path+"/doors/unlock", nil).want(200)
}

func TestWake(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, nil)
	f.post("/api/v1/vehicles/no-such-id/wake", nil).want(404)
	f.fleet.Always(200, object{"response": object{"state": "online"}})
	if got := f.post(path+"/wake", nil).want(202).JSON(); got["state"] != "online" {
		t.Error(got)
	}
	sent := f.fleet.Sent()
	if len(sent) != 1 || !strings.HasSuffix(sent[0].URL, "/api/1/vehicles/777/wake_up") {
		t.Error(sent)
	}
	f.fleet.Down()
	f.post(path+"/wake", nil).want(502)
}

var controls = []struct {
	path    string
	body    object
	command string
	payload object
	drops   bool
}{
	{"charge-limit", object{"percent": 80}, "set_charge_limit", object{"percent": 80}, true},
	{"charge/start", nil, "charge_start", object{}, true},
	{"charge/stop", nil, "charge_stop", object{}, true},
	{"charge-amps", object{"amps": 16}, "set_charging_amps", object{"charging_amps": 16}, true},
	{"charge-port/open", nil, "charge_port_door_open", object{}, true},
	{"charge-port/close", nil, "charge_port_door_close", object{}, true},
	{"climate/start", nil, "auto_conditioning_start", object{}, true},
	{"climate/stop", nil, "auto_conditioning_stop", object{}, true},
	{"doors/lock", nil, "door_lock", object{}, false},
	{"doors/unlock", nil, "door_unlock", object{}, false},
	{"flash-lights", nil, "flash_lights", object{}, false},
	{"sentry-mode", object{"on": true}, "set_sentry_mode", object{"on": true}, false},
	{"sentry-mode", object{"on": false}, "set_sentry_mode", object{"on": false}, false},
}

func TestControlsSendTheirCommand(t *testing.T) {
	t.Parallel()
	for _, c := range controls {
		t.Run(c.path, func(t *testing.T) {
			t.Parallel()
			f, path := withCar(t, nil)
			f.cacheTelemetry(idOf(path))
			f.post(path+"/"+c.path, c.body).want(200)
			sent := f.proxy.Sent()
			if len(sent) != 1 || !strings.HasSuffix(sent[0].URL, "/api/1/vehicles/"+vin+"/command/"+c.command) {
				t.Fatal(sent)
			}
			var payload object
			if err := json.Unmarshal([]byte(sent[0].Body), &payload); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(payload, normalise(t, c.payload)) || sent[0].Token != "Bearer at_test" {
				t.Error(sent[0])
			}
			if dropped := f.Telemetry.Age(idOf(path)) == nil; dropped != c.drops {
				t.Errorf("telemetry dropped: %v", dropped)
			}
		})
	}
}

func TestControlsReportARefusal(t *testing.T) {
	t.Parallel()
	for _, c := range controls {
		f, path := withCar(t, nil)
		f.proxy.Always(200, rejected("vehicle unavailable"))
		if got := f.post(path+"/"+c.path, c.body).want(409); !strings.Contains(got.Detail(), "vehicle unavailable") {
			t.Error(got.Text)
		}
	}
}

func TestControlsNeedAVIN(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, object{"vin": ""})
	for _, c := range controls[1:] {
		f.post(path+"/"+c.path, c.body).want(400)
	}
	if sent := f.proxy.Sent(); sent != nil {
		t.Error(sent)
	}
}

func TestControlsNeedAKnownVehicle(t *testing.T) {
	t.Parallel()
	f := newFixture(t).protected()
	for _, c := range controls {
		f.post("/api/v1/vehicles/none/"+c.path, c.body).want(404)
	}
	f.post("/api/v1/vehicles/none/refresh", nil).want(404)
}

func TestChargeLimitRange(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, nil)
	for _, percent := range []int{10, 49, 101, 200} {
		f.post(path+"/charge-limit", object{"percent": percent}).want(422)
	}
	f.post(path+"/sentry-mode", nil).want(422)
	if sent := f.proxy.Sent(); sent != nil {
		t.Error(sent)
	}
	if got := f.post(path+"/charge-limit", object{"percent": 100}).want(200).JSON(); got["percent"] != 100.0 {
		t.Error(got)
	}
}

func TestRefreshDropsTelemetryAndFetchesAgain(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, nil)
	f.cacheTelemetry(idOf(path))
	if got := f.post(path+"/refresh", nil).want(202).JSON(); got["refreshing"] != true {
		t.Error(got)
	}
	if len(f.refreshes) != 1 || f.Telemetry.Age(idOf(path)) != nil {
		t.Error("not refreshed")
	}
}

// Fractional limits round inwards: 6.5-15.9 A allows 7 to 15 A.
func TestChargeAmpsRespectTheConfiguredRange(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, object{"chargerMinAmps": 6.5, "chargerMaxAmps": 15.9})
	for amps, status := range map[int]int{5: 422, 6: 422, 7: 200, 15: 200, 16: 422, -1: 422} {
		f.post(path+"/charge-amps", object{"amps": amps}).want(status)
		if sent := f.proxy.Sent(); (len(sent) == 1) != (status == 200) {
			t.Errorf("%d A: %v", amps, sent)
		}
	}
	f.post(path+"/charge-amps", object{}).want(422)
}

func (f *fixture) charging(amps int) {
	f.proxy.Answer(func(sent testkit.Sent) testkit.Reply {
		if sent.Method == "POST" {
			return testkit.Reply{Body: accepted}
		}
		return testkit.Reply{Body: object{"response": object{"state": "online", "charge_state": object{
			"charging_state": "Charging", "charger_actual_current": amps, "charge_current_request": amps,
		}}}}
	})
}

func TestChargeAmpsAreRefusedDuringASession(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, nil)
	f.charging(20)
	if got := f.get("/overload").want(200).JSON(); got["msg"] != "overload handler session started" {
		t.Error(got)
	}
	if got := f.get("/api/v1/status").JSON(); got["overloadActive"] != true {
		t.Error(got)
	}
	f.proxy.Sent()
	got := f.post(path+"/charge-amps", object{"amps": 32}).want(409)
	if !strings.Contains(got.Detail(), "overload session") || f.proxy.Sent() != nil {
		t.Error(got.Text)
	}
	f.get("/overload").want(202)
}

func TestChargeAmpsAreRefusedForADisabledVehicle(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, object{"enabled": false})
	got := f.post(path+"/charge-amps", object{"amps": 16}).want(409)
	if !strings.Contains(got.Detail(), "disabled") || f.proxy.Sent() != nil {
		t.Error(got.Text)
	}
}

func TestChargeAmpsTellWhenNothingProtects(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name               string
		running, lastFails bool
		age                time.Duration
		want               bool
	}{
		{"protected", true, false, 0, true},
		{"not running", false, false, 0, false},
		{"failing", true, true, 0, false},
		{"old reading", true, false, 10 * time.Minute, false},
	} {
		f, path := withCar(t, nil)
		if c.running {
			f.watched()
		} else {
			testkit.Update(t, f.Settings, object{"energyMonitorIp": mainIP})
		}
		f.devices.Always(200, testkit.Emeters(2760, 0))
		f.Monitor.Poll()
		if c.lastFails {
			f.devices.Down()
			f.Monitor.Poll()
		}
		f.now = f.now.Add(c.age)
		if got := f.post(path+"/charge-amps", object{"amps": 16}).want(200).JSON(); got["overloadProtection"] != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestChargeAmpsReportBeingLoweredAgain(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, nil)
	started := false
	f.proxy.Answer(func(sent testkit.Sent) testkit.Reply {
		if sent.Method == "GET" {
			return testkit.Reply{Body: object{"response": object{"state": "online", "charge_state": object{
				"charging_state": "Charging", "charger_actual_current": 20,
			}}}}
		}
		if !started {
			started = true
			f.Overload.Trigger()
		}
		return testkit.Reply{Body: accepted}
	})
	got := f.post(path+"/charge-amps", object{"amps": 16}).want(409)
	if !strings.Contains(got.Detail(), "may not have been kept") {
		t.Error(got.Text)
	}
}

func TestExpiredTeslaTokenIsNotADashboard401(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, nil)
	f.proxy.Always(401, "")
	f.post(path+"/doors/lock", nil).want(502)
	f.post(path+"/charge-amps", object{"amps": 16}).want(502)
}

func TestASleepingCarIsNotA408ThatBrowsersRepeat(t *testing.T) {
	t.Parallel()
	f, path := withCar(t, nil)
	f.proxy.Always(408, "")
	f.fleet.Always(408, "")
	for _, command := range []string{"/doors/unlock", "/charge/start", "/wake"} {
		f.post(path+command, nil).want(504)
	}
}
