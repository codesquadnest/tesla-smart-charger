package api

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

func TestStatusOfANewInstall(t *testing.T) {
	t.Parallel()
	got := newFixture(t).get("/api/v1/status").want(200).JSON()
	for field, want := range map[string]any{
		"configured": false, "monitorActive": false, "overloadActive": false, "authEnabled": false,
		"overloadProtection": false, "currentConsumptionAmps": nil, "homeMaxAmps": 30.0, "region": "eu",
		"voltage": 230.0, "configWarnings": []any{}, "vehicles": []any{},
	} {
		if value, present := got[field]; !present || !reflect.DeepEqual(value, want) {
			t.Errorf("%s: %v", field, value)
		}
	}
}

func TestStatusReportsUsableAuthOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, c := range []struct {
		username, hash string
		want           bool
	}{{"u", "", false}, {"", "hash", false}, {"u", "hash", true}} {
		testkit.Update(t, f.Settings, object{
			"auth": object{"enabled": true, "username": c.username, "passwordHash": c.hash},
		})
		if got := f.get("/api/v1/status").JSON()["authEnabled"]; got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

func TestStatusShowsVehiclesAndTheMonitor(t *testing.T) {
	t.Parallel()
	f := newFixture(t).watched()
	id := f.addCar(nil)
	got := f.get("/api/v1/status").JSON()
	if got["monitorActive"] != true || got["energy"].(object)["grid"].(object)["state"] != "pending" {
		t.Error(got)
	}
	car := got["vehicles"].([]any)[0].(object)
	if car["pending"] != true || car["refreshing"] != true || len(f.refreshes) != 1 {
		t.Error(car)
	}
	f.charging(16)
	f.runRefreshes()
	f.devices.Always(200, testkit.Emeters(460, 0))
	f.Monitor.Poll()
	got = f.get("/api/v1/status").JSON()
	car = got["vehicles"].([]any)[0].(object)
	if car["id"] != id || car["online"] != true || car["chargerActualCurrent"] != 16.0 || car["pending"] != false {
		t.Error(car)
	}
	flow := got["energy"].(object)
	if got["currentConsumptionAmps"] != 2.0 || flow["grid"].(object)["watts"] != 460.0 ||
		flow["home"].(object)["watts"] != 460.0 || got["overloadProtection"] != true {
		t.Error(got)
	}
}

func TestStatusShowsAFaultyChannel(t *testing.T) {
	t.Parallel()
	f := newFixture(t).watched()
	payload := testkit.Emeters(9200, 0)
	payload["emeters"].([]any)[1].(map[string]any)["is_valid"] = false
	f.devices.Always(200, payload)
	f.Monitor.Poll()
	got := f.get("/api/v1/status").JSON()
	flow := got["energy"].(object)
	grid := flow["grid"].(object)
	if grid["state"] != "degraded" || grid["watts"] != 9200.0 || grid["error"] != "channel_invalid" ||
		flow["home"].(object)["state"] != "unavailable" || got["currentConsumptionAmps"] != 40.0 {
		t.Error(got)
	}
	testkit.Update(t, f.Settings, object{"energyMonitorChannels": []int64{0, 1, 2}})
	f.Monitor.Poll()
	got = f.get("/api/v1/status").JSON()
	want := object{"state": "unavailable", "watts": nil, "ageSecs": nil, "error": "channel_missing"}
	if got["currentConsumptionAmps"] != nil || !reflect.DeepEqual(got["energy"].(object)["grid"], want) {
		t.Error(got)
	}
}

func TestStatusShowsAnOldValueAsStale(t *testing.T) {
	t.Parallel()
	f := newFixture(t).watched()
	f.devices.Always(200, testkit.Emeters(100, 200))
	f.Monitor.Poll()
	f.devices.Down()
	f.Monitor.Poll()
	grid := f.get("/api/v1/status").JSON()["energy"].(object)["grid"].(object)
	if grid["state"] != "stale" || grid["error"] != "unreachable" {
		t.Error(grid)
	}
}

func TestConfigIsReadAndChanged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	got := f.get("/api/v1/config").want(200).JSON()
	if got["homeMaxAmps"] != 30.0 || got["voltage"] != 230.0 || got["auth"].(object)["passwordHash"] != nil {
		t.Error(got)
	}
	if got := f.post("/api/v1/config", object{"homeMaxAmps": 55.0}).want(200).JSON(); got["homeMaxAmps"] != 55.0 {
		t.Error(got)
	}
	if testkit.OpenStore(t, f.dir).System().HomeMaxAmps != 55 {
		t.Error("not saved")
	}
	for _, body := range []object{{}, {"nonexistentField": "foo"}, {"homeMaxAmps": nil}} {
		f.post("/api/v1/config", body).want(400)
	}
	f.post("/api/v1/config", nil).want(422)
}

func TestValidateConfigSavesNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	solar := object{"enabled": true, "ip": "127.0.0.1", "channels": []int{0}}
	f.post("/api/v1/config/validate", object{"solarSource": solar}).want(400)
	if got := f.post("/api/v1/config/validate", object{"homeMaxAmps": 9}).want(200).JSON(); got["valid"] != true {
		t.Error(got)
	}
	if f.Settings.System().HomeMaxAmps != 30 {
		t.Error("saved")
	}
}

func TestFailedSavesAreReported(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := "/api/v1/vehicles/" + f.addCar(nil)
	token := f.enableToken("")
	restore := testkit.BreakFolder(t, f.dir)
	f.post("/api/v1/config", object{"homeMaxAmps": 5}).want(500)
	f.post("/api/v1/vehicles", vehicleBody(object{"vin": ""})).want(500)
	f.do("PATCH", path, object{"name": "x"}).want(500)
	f.do("DELETE", path, nil).want(500)
	f.enableBasic(object{"currentOverloadToken": token}).want(500)
	f.post(tokenPath+"/disable", object{"currentToken": token}).want(500)
	restore()
	if f.Settings.System().HomeMaxAmps != 30 || len(f.Settings.Vehicles()) != 1 || f.authConfigured() {
		t.Error("something changed")
	}
}

func TestVehicles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if got := f.get("/api/v1/vehicles").want(200); got.Text != "[]" {
		t.Error(got.Text)
	}
	added := f.post("/api/v1/vehicles", vehicleBody(nil)).want(201).JSON()
	if added["name"] != "Model Y" || added["teslaAccessToken"] != "***" || added["teslaRefreshToken"] != "***" {
		t.Error(added)
	}
	path := "/api/v1/vehicles/" + added["id"].(string)
	if got := f.get(path).want(200).JSON(); !reflect.DeepEqual(got, added) {
		t.Error(got)
	}
	if got := f.get("/api/v1/vehicles"); strings.Contains(got.Text, "at_test") || !strings.Contains(got.Text, vin) {
		t.Error(got.Text)
	}
	f.cacheTelemetry(added["id"].(string))
	if got := f.do("PATCH", path, object{"chargerMaxAmps": 16}).want(200).JSON(); got["chargerMaxAmps"] != 16.0 {
		t.Error(got)
	}
	if f.Telemetry.Age(added["id"].(string)) != nil {
		t.Error("the old settings are still served")
	}
	f.do("PATCH", path, object{}).want(400)
	f.do("PATCH", "/api/v1/vehicles/none", object{"name": "x"}).want(404)
	if vehicles := testkit.OpenStore(t, f.dir).Vehicles(); len(vehicles) != 1 || vehicles[0].TeslaAccessToken != "at_test" {
		t.Error(vehicles)
	}
	f.do("DELETE", path, nil).want(200)
	f.do("DELETE", path, nil).want(404)
	f.get(path).want(404)
}

func TestAMissingVINCanBeAdded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := "/api/v1/vehicles/" + f.addCar(object{"vin": ""})
	f.do("PATCH", path, object{"vin": vin}).want(200)
	for _, wrong := range []string{"", vin[:16], vin + "1", vin[:16] + "O", "../x"} {
		f.do("PATCH", path, object{"vin": wrong}).want(422)
	}
	if got := f.Settings.Vehicles()[0].VIN; got != vin {
		t.Error(got)
	}
}

func TestAddingAVINTwiceUpdatesTheVehicle(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		access, refresh string
		replaced        bool
	}{{"a2", "r2", true}, {"", "", false}, {"", "r2", false}, {"a2", "", false}} {
		f := newFixture(t)
		id := f.addCar(nil)
		f.do("PATCH", "/api/v1/vehicles/"+id, object{"enabled": false}).want(200)
		body := vehicleBody(object{
			"vin": " " + strings.ToLower(vin) + " ", "updateExisting": true, "chargerMaxAmps": 16,
			"teslaAccessToken": c.access, "teslaRefreshToken": c.refresh, "teslaClientId": "other-client",
			"teslaHttpProxy": "https://other-proxy", "region": "na",
		})
		delete(body, "enabled")
		f.post("/api/v1/vehicles", body).want(200)
		vehicles := f.Settings.Vehicles()
		if len(vehicles) != 1 {
			t.Fatal(vehicles)
		}
		car := vehicles[0]
		signIn := []string{car.TeslaAccessToken, car.TeslaRefreshToken, car.TeslaClientID, car.TeslaHTTPProxy, car.Region}
		want := []string{"at_test", "rt_test", "cid_test", "http://localhost:4443", "eu"}
		if c.replaced {
			want = []string{"a2", "r2", "other-client", "https://other-proxy", "na"}
		}
		if car.ID != id || car.VIN != vin || car.ChargerMaxAmps != 16 || car.Enabled || !reflect.DeepEqual(signIn, want) {
			t.Errorf("%+v: %+v", c, car)
		}
	}
}

func TestAddingAnExistingVINIsRefusedByDefault(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar(object{"vin": " " + vin + " "})
	before := f.Settings.Vehicles()
	got := f.post("/api/v1/vehicles", vehicleBody(object{"name": "Other"})).want(409)
	if !strings.Contains(got.Detail(), "already exists") || !reflect.DeepEqual(f.Settings.Vehicles(), before) {
		t.Error(got.Text)
	}
	f.addCar(object{"vin": ""})
	f.addCar(object{"vin": ""})
}

func TestTeslaVehicles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := "/api/v1/vehicles/" + f.addCar(nil) + "/tesla-vehicles"
	f.fleet.Always(200, object{"response": []any{object{"vin": vin}}})
	if got := f.get(path).want(200); got.Text != `{"vehicles":[{"vin":"`+vin+`"}]}` {
		t.Error(got.Text)
	}
	f.get("/api/v1/vehicles/none/tesla-vehicles").want(404)
	f.fleet.Always(500, "")
	f.get(path).want(502)
}

func TestHistory(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if got := f.get("/api/v1/history").want(200); got.Text != `{"count":0,"data":[]}` {
		t.Error(got.Text)
	}
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	for i, car := range []string{"a", "b", "a"} {
		from := start.AddDate(0, 0, i)
		if err := f.History.Save(from, from.Add(90*time.Second), car); err != nil {
			t.Fatal(err)
		}
	}
	for path, count := range map[string]int{
		"/api/v1/history":                                               3,
		"/api/v1/history?limit=2":                                       2,
		"/api/v1/history?vehicle_id=a":                                  2,
		"/api/v1/history?from_date=2026-01-02":                          2,
		"/api/v1/history?to_date=2026-01-02":                            1,
		"/api/v1/history?vehicle_id=a&from_date=2026-01-02&limit=5&x=1": 1,
		"/api/v1/history/1":                                             1,
		"/api/v1/history/99":                                            3,
	} {
		if got := f.get(path).want(200).JSON()["data"].([]any); len(got) != count {
			t.Errorf("%s: %v", path, got)
		}
	}
	event := f.get("/api/v1/history/1").JSON()["data"].([]any)[0]
	want := object{"id": 3.0, "start": "2026-01-03 10:00:00", "end": "2026-01-03 10:01:30", "duration": 90.0, "vehicle_id": "a"}
	if !reflect.DeepEqual(event, want) {
		t.Error(event)
	}
	for _, path := range []string{"/api/v1/history?limit=0", "/api/v1/history?limit=501", "/api/v1/history?limit=x", "/api/v1/history/x"} {
		f.get(path).want(422)
	}
	if err := os.WriteFile(f.History.Path, []byte("not a database, but long enough to be one"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.get("/api/v1/history").want(500)
	if got := f.get("/api/v1/history/1").want(500); got.Detail() != "Database error" {
		t.Error(got.Text)
	}
}

func source(changes object) object {
	body := object{"enabled": true, "ip": otherIP, "channels": []int{0}}
	for name, value := range changes {
		body[name] = value
	}
	return body
}

func metered(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	testkit.Update(t, f.Settings, object{"energyMonitorIp": mainIP})
	return f
}

var blockedIPs = []string{
	"127.0.0.1", "169.254.169.254", "224.0.0.1", "240.0.0.1", "0.0.0.0", "::1", "::ffff:127.0.0.1", "localhost",
	"192.168.1.5/admin", "fe80::1%eth0", "fd00::1%eth0", "fd00::1%@127.0.0.1:8080#", "fd00::1%]@127.0.0.1:8080#",
	"fd00::1%25]@127.0.0.1:8080#", "192.168.1.5:8080", "",
}

func TestUnsafeAddressesAreNeverUsed(t *testing.T) {
	t.Parallel()
	f := metered(t)
	for _, ip := range blockedIPs {
		for _, field := range []string{"solarSource", "batterySource"} {
			f.post("/api/v1/config", object{field: source(object{"ip": ip})}).want(400)
		}
		for _, kind := range []string{"shelly_em", "shelly_gen2_em1", "shelly_gen2_em"} {
			f.post("/api/v1/test-energy-monitor", object{"ip": ip, "type": kind}).want(400)
		}
	}
	f.post("/api/v1/config", object{"solarSource": source(object{"enabled": false, "ip": "127.0.0.1"})}).want(400)
	for _, host := range []string{
		"127.0.0.1", "169.254.169.254", "fd00::1%@127.0.0.1:8080#", "10.0.0.1:80", "meter/x", "evil@10.0.0.1", "localhost",
	} {
		f.post("/api/v1/config", object{"energyMonitorIp": host}).want(400)
	}
	if sent := f.devices.Sent(); sent != nil {
		t.Error(sent)
	}
	if cfg := f.Settings.System(); cfg.SolarSource.Enabled || cfg.BatterySource.Enabled || cfg.EnergyMonitorIP != mainIP {
		t.Error(cfg)
	}
}

func TestSourcesCannotShareChannels(t *testing.T) {
	t.Parallel()
	f := metered(t)
	solar := object{"solarSource": source(object{"ip": mainIP, "channels": []int{1}})}
	if got := f.post("/api/v1/config", solar).want(400); !strings.Contains(got.Detail(), "already used by the main meter") {
		t.Error(got.Text)
	}
	f.devices.Always(200, testkit.Emeters(1, 2))
	solar["energyMonitorChannels"] = []int{0}
	f.post("/api/v1/config", solar).want(200)
	f.post("/api/v1/config", object{"energyMonitorChannels": []int{0, 1}}).want(400)
	both := object{"solarSource": source(nil), "batterySource": source(object{"channels": []int{0, 1}})}
	f.post("/api/v1/config", both).want(400)
	both["batterySource"] = source(object{"channels": []int{1}})
	f.post("/api/v1/config", both).want(200)
}

func TestBadChannelsAreRefused(t *testing.T) {
	t.Parallel()
	f := metered(t)
	for _, channels := range [][]int{{}, {0, 0}, {3}, {-1}} {
		f.post("/api/v1/config", object{"energyMonitorChannels": channels}).want(400)
		f.post("/api/v1/config", object{"solarSource": source(object{"channels": channels})}).want(400)
	}
}

func TestABadSourceOnlyBlocksItself(t *testing.T) {
	t.Parallel()
	f := metered(t)
	testkit.Update(t, f.Settings, object{"solarSource": object{"enabled": true, "ip": "shelly.local"}})
	f.post("/api/v1/config", object{"homeMaxAmps": 20}).want(200)
	f.devices.Always(200, testkit.Emeters(1, 2))
	f.post("/api/v1/config", object{"energyMonitorIp": otherIP}).want(200)
	f.post("/api/v1/config", object{"solarSource": object{"invert": true}}).want(400)
}

func TestChannelsTheMeterLacksAreRefused(t *testing.T) {
	t.Parallel()
	for _, ip := range []string{mainIP, otherIP} {
		f := metered(t)
		f.devices.Always(200, testkit.Emeters(1, 2))
		got := f.post("/api/v1/config", object{"energyMonitorChannels": []int{0, 1, 2}, "energyMonitorIp": ip}).want(400)
		cfg := f.Settings.System()
		if !strings.Contains(got.Detail(), "every selected channel") || cfg.EnergyMonitorIP != mainIP ||
			!reflect.DeepEqual(cfg.EnergyMonitorChannels, []int{0, 1}) {
			t.Error(got.Text, cfg)
		}
		if sent := f.devices.Sent(); len(sent) != 1 || !strings.Contains(sent[0].URL, ip) {
			t.Error(sent)
		}
	}
}

func TestAMeterThatCannotBeChecked(t *testing.T) {
	t.Parallel()
	f := metered(t)
	f.post("/api/v1/config", object{"energyMonitorChannels": []int{0}}).want(400)
	f.post("/api/v1/config", object{"energyMonitorIp": otherIP}).want(200)
	f.post("/api/v1/config", object{"energyMonitorType": "other"}).want(400)
}

func TestTheMainMeterAddress(t *testing.T) {
	t.Parallel()
	f := metered(t)
	f.devices.Always(200, testkit.Emeters(1, 2))
	f.post("/api/v1/config", object{"energyMonitorIp": mainIP, "energyMonitorChannels": []int{0, 1}}).want(200)
	if sent := f.devices.Sent(); sent != nil {
		t.Errorf("an unchanged meter was asked: %v", sent)
	}
	f.post("/api/v1/config", object{"energyMonitorIp": " " + otherIP + "\n"}).want(200)
	if sent := f.devices.Sent(); len(sent) != 1 || sent[0].URL != "http://"+otherIP+"/status/" {
		t.Error(sent)
	}
	f.post("/api/v1/config", object{"energyMonitorIp": mainIP + ":80"}).want(400)
	f.post("/api/v1/config", object{"energyMonitorIp": "shelly.local"}).want(200)
	f.post("/api/v1/config", object{"energyMonitorIp": "unknown.local"}).want(200)
	f.post("/api/v1/config", object{"energyMonitorIp": ""}).want(200)
}

func TestAPartialSourceKeepsItsOtherFields(t *testing.T) {
	t.Parallel()
	f := metered(t)
	f.post("/api/v1/config", object{"solarSource": source(object{"channels": []int{1}, "type": "shelly_gen2_em1"})}).want(200)
	got := f.post("/api/v1/config", object{"solarSource": object{"invert": true}}).want(200).JSON()["solarSource"]
	want := object{"enabled": true, "ip": otherIP, "channels": []any{1.0}, "type": "shelly_gen2_em1", "invert": true}
	if !reflect.DeepEqual(got, want) {
		t.Error(got)
	}
}

func TestRejectedChannelsWarnUntilChosenAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "system.json")
	if err := os.WriteFile(file, []byte(`{"energyMonitorIp":"`+mainIP+`","energyMonitorChannels":[7]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var f *fixture
	for range 2 {
		f = fixtureWith(t, testkit.OpenStore(t, dir), dir)
		warnings := f.get("/api/v1/status").JSON()["configWarnings"].([]any)
		if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "channels 1 and 2") {
			t.Error(warnings)
		}
		f.post("/api/v1/config", object{"homeMaxAmps": 20}).want(200)
	}
	f.post("/api/v1/config", object{"energyMonitorChannels": []int{0, 1}}).want(200)
	if got := f.get("/api/v1/status").JSON()["configWarnings"].([]any); len(got) != 0 {
		t.Error(got)
	}
	if got := testkit.OpenStore(t, dir).Warnings(); len(got) != 0 {
		t.Error(got)
	}
}

func TestProbeListsEveryChannel(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	body := object{"ip": otherIP, "type": settings.MeterShellyGen2EM1}
	f.devices.Answer(func(sent testkit.Sent) testkit.Reply {
		switch sent.URL[len(sent.URL)-1] {
		case '0':
			return testkit.Reply{Body: object{"act_power": 10}}
		case '1':
			return testkit.Reply{Body: object{"act_power": -20}}
		}
		return testkit.Reply{Status: 500, Body: object{"code": -105}}
	})
	if got := f.post("/api/v1/test-energy-monitor", body).want(200); got.Text != `{"emeters":2,"ok":true,"readings":[10,-20]}` {
		t.Error(got.Text)
	}
	f.devices.Always(401, object{})
	if got := f.post("/api/v1/test-energy-monitor", body).want(400); got.Text != `{"error":"auth_required","ok":false}` {
		t.Error(got.Text)
	}
	for _, c := range []struct {
		status int
		body   any
		want   string
	}{
		{200, testkit.Emeters(1, 2), `{"emeters":2,"ok":true,"readings":[1,2]}`},
		{200, object{"meters": []any{}}, `{"error":"bad_response","ok":false}`},
		{401, object{}, `{"error":"auth_required","ok":false}`},
	} {
		f.devices.Always(c.status, c.body)
		if got := f.post("/api/v1/test-energy-monitor", object{"ip": mainIP}); got.Text != c.want {
			t.Error(got.Text)
		}
	}
	f.post("/api/v1/test-energy-monitor", object{}).want(422)
}

func TestDashboardFilesAreCachedAndCompressed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeFile("index.html", "page")
	f.writeFile("assets/app-1.js", "plain")
	f.writeFile("assets/app-1.js.gz", "packed")
	for _, c := range []struct{ path, accept, ranged, body, encoding, cache string }{
		{"/", "gzip", "", "page", "", "no-cache"},
		{"/assets/app-1.js", "br, gzip;q=0.5", "", "packed", "gzip", "public, max-age=31536000, immutable"},
		{"/assets/app-1.js", "gzip;q=0", "", "plain", "", "public, max-age=31536000, immutable"},
		{"/assets/app-1.js", "gzip", "bytes=0-1", "pl", "", "public, max-age=31536000, immutable"},
	} {
		r := httptest.NewRequest("GET", c.path, nil)
		r.Header.Set("Accept-Encoding", c.accept)
		if c.ranged != "" {
			r.Header.Set("Range", c.ranged)
		}
		got := f.send(r)
		if got.Text != c.body || got.Header.Get("Content-Encoding") != c.encoding || got.Header.Get("Cache-Control") != c.cache {
			t.Errorf("%+v: %q %v", c, got.Text, got.Header)
		}
		if c.path != "/" && !strings.HasPrefix(got.Header.Get("Content-Type"), "text/javascript") {
			t.Error(got.Header)
		}
	}
}

func TestStepsAreFractions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, name := range []string{"downStepPercentage", "upStepPercentage"} {
		f.post("/api/v1/config", object{name: 50}).want(400)
		f.post("/api/v1/config", object{name: 1}).want(200)
	}
}
