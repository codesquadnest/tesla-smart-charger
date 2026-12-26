package tesla

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

type object = map[string]any

const vin = "5YJYGDEE1MF000001"

type fixture struct {
	*Client
	fleet, proxy *testkit.Net
	log          *testkit.Log
	slept        time.Duration
}

func newFixture() *fixture {
	f := &fixture{fleet: &testkit.Net{}, proxy: &testkit.Net{}, log: &testkit.Log{}}
	f.Client = &Client{Fleet: f.fleet, Proxy: f.proxy, Log: f.log.Logger(), Sleep: func(d time.Duration) { f.slept += d }}
	return f
}

func car() settings.Vehicle {
	return settings.Vehicle{
		VIN: vin, TeslaVehicleID: "777", TeslaAccessToken: "at", TeslaHTTPProxy: "https://proxy:4443",
		TeslaClientID: "cid", TeslaRefreshToken: "rt", Region: "na",
	}
}

func TestData(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.proxy.Always(200, `{"response":{"state":"online","charge_state":{"charging_state":"Charging","charger_actual_current":16}}}`)
	data, err := f.Car(car()).Data()
	if amps, ok := data.Charging(); err != nil || !ok || amps != 16 || data.Climate != nil {
		t.Error(data, err)
	}
	if sent := f.proxy.Sent(); sent[0].URL != "https://proxy:4443/api/1/vehicles/777/vehicle_data" || sent[0].Token != "Bearer at" {
		t.Error(sent)
	}
	for _, body := range []string{`{}`, `[]`, `{"response":null}`, `{"response":{"state":"asleep"}}`,
		`{"response":{"state":"online","charge_state":{"charging_state":"Stopped"}}}`,
		`{"response":{"state":"online","charge_state":{"charging_state":"Charging","charger_actual_current":null}}}`} {
		f.proxy.Always(200, body)
		data, err := f.Car(car()).Data()
		if _, ok := data.Charging(); ok || err != nil {
			t.Errorf("%s: %v %v", body, data, err)
		}
	}
}

func TestFailedRequestsAreRetried(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.proxy.Always(408, "")
	if _, err := f.Car(car()).Data(); Status(err) != 408 {
		t.Error(err)
	}
	if sent := f.proxy.Sent(); len(sent) != 5 || f.slept != 20*time.Second {
		t.Error(len(sent), f.slept)
	}
	if strings.Contains(f.log.String(), "ERROR") {
		t.Error("a sleeping car is not an error")
	}
	calls := 0
	f.proxy.Answer(func(testkit.Sent) testkit.Reply {
		if calls++; calls < 3 {
			return testkit.Reply{Status: 503}
		}
		return testkit.Reply{Body: object{"response": object{"result": true}}}
	})
	if err := f.Car(car()).SetAmpLimit(6); err != nil || calls != 3 {
		t.Error(err, calls)
	}
}

func TestARefusalIsNotRetried(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.proxy.Always(200, object{"response": object{"result": false, "reason": "not_charging"}})
	err := f.Car(car()).SetAmpLimit(6)
	if Status(err) != 409 || !strings.Contains(err.Error(), "not_charging") || len(f.proxy.Sent()) != 1 {
		t.Error(err)
	}
	f.proxy.Always(200, object{"response": object{"result": false}})
	if err := f.Car(car()).Command("door_lock", object{}); !strings.Contains(err.Error(), "no reason given") {
		t.Error(err)
	}
}

func TestCommandsAreSentOnceAndByVIN(t *testing.T) {
	t.Parallel()
	f := newFixture()
	if err := f.Car(car()).SetChargingAmps(16); Status(err) != 502 {
		t.Error(err)
	}
	want := testkit.Sent{
		Method: "POST", URL: "https://proxy:4443/api/1/vehicles/" + vin + "/command/set_charging_amps",
		Token: "Bearer at", Body: `{"charging_amps":16}`,
	}
	if sent := f.proxy.Sent(); !reflect.DeepEqual(sent, []testkit.Sent{want}) {
		t.Error(sent)
	}
	f.proxy.Always(200, "not json")
	if err := f.Car(car()).Command("door_lock", object{}); Status(err) != 502 {
		t.Error(err)
	}
	f.proxy.Always(500, "")
	if err := f.Car(car()).Command("door_lock", object{}); Status(err) != 500 || !strings.Contains(err.Error(), "Server Error") {
		t.Error(err)
	}
	if err := f.Car(car()).Command("door_lock", object{"x": make(chan int)}); err == nil {
		t.Error("no error")
	}
	old := car()
	old.VIN = ""
	f.proxy.Sent()
	_ = f.Car(old).SetAmpLimit(6)
	if sent := f.proxy.Sent(); !strings.Contains(sent[0].URL, "/777/command/") {
		t.Error(sent)
	}
}

func TestACarWithoutIdentifiers(t *testing.T) {
	t.Parallel()
	f := newFixture()
	nobody := f.Car(settings.Vehicle{})
	_, dataErr := nobody.Data()
	_, wakeErr := nobody.Wake()
	for _, err := range []error{dataErr, wakeErr, nobody.SetAmpLimit(6), nobody.SetChargingAmps(6)} {
		if Status(err) != 400 {
			t.Error(err)
		}
	}
	if f.slept != 0 || f.proxy.Sent() != nil {
		t.Error("something was sent or retried")
	}
}

func TestProxyAddress(t *testing.T) {
	t.Parallel()
	f := newFixture()
	override := "https://sidecar:4443"
	f.ProxyURL = &override
	_ = f.Car(car()).Command("door_lock", object{})
	if sent := f.proxy.Sent(); !strings.HasPrefix(sent[0].URL, override) {
		t.Error(sent)
	}
	f.ProxyURL = nil
	direct := car()
	direct.TeslaHTTPProxy = Audience("ap")
	_ = f.Car(direct).Command("door_lock", object{})
	_, _ = f.Car(direct).Wake()
	if sent := f.fleet.Sent(); len(sent) != 2 || !strings.HasPrefix(sent[0].URL, Audience("ap")) || !strings.HasPrefix(sent[1].URL, Audience("ap")) {
		t.Error(sent)
	}
	broken := car()
	broken.TeslaHTTPProxy = "http://%zz"
	if err := f.Car(broken).Command("door_lock", object{}); Status(err) != 502 {
		t.Error(err)
	}
}

func TestList(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.fleet.Always(200, object{"response": []any{"a"}})
	if got, err := f.Car(car()).List(); err != nil || !reflect.DeepEqual(got, []any{"a"}) {
		t.Error(got, err)
	}
	if sent := f.fleet.Sent(); sent[0].URL != Audience("na")+"/api/1/vehicles" {
		t.Error(sent)
	}
	f.fleet.Always(200, object{})
	if got, err := f.Car(car()).List(); err != nil || !reflect.DeepEqual(got, []any{}) {
		t.Error(got, err)
	}
	f.fleet.Down()
	if _, err := f.Car(car()).List(); Status(err) != 502 {
		t.Error(err)
	}
}

func TestRefreshToken(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.Verbose = true
	f.fleet.Always(200, object{"access_token": "s3cret", "refresh_token": "r"})
	access, refresh, err := f.Car(car()).RefreshToken("unknown")
	if access != "s3cret" || refresh != "r" || err != nil || strings.Contains(f.log.String(), "s3cret") {
		t.Error(access, refresh, err)
	}
	form, _ := url.ParseQuery(f.fleet.Sent()[0].Body)
	want := url.Values{"grant_type": {"refresh_token"}, "client_id": {"cid"}, "refresh_token": {"rt"}, "audience": {Audience("eu")}}
	if !reflect.DeepEqual(form, want) {
		t.Error(form)
	}
	f.fleet.Always(200, object{"access_token": "a"})
	if _, _, err := f.Car(car()).RefreshToken("eu"); err == nil {
		t.Error("no error")
	}
	f.fleet.Always(401, "")
	if _, _, err := f.Car(car()).RefreshToken("eu"); err == nil || strings.Contains(err.Error(), "refresh_token") {
		t.Error(err)
	}
	if Status(errors.New("x")) != 502 {
		t.Error("unexpected status")
	}
}

// The proxy has a self-signed certificate and is asked for with the client certificate, which
// may be missing in development.
func TestARealProxy(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"response":{"result":true}}`))
	}))
	defer server.Close()
	log := &testkit.Log{}
	client := NewClient("none.pem", "none.key", &server.URL, log.Logger(), true)
	if err := client.Car(car()).Command("door_lock", object{}); err != nil {
		t.Error(err)
	}
	if !strings.Contains(log.String(), `result:true`) {
		t.Error("the verbose log has no answer")
	}
}
