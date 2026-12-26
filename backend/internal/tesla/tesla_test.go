package tesla

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
	stopping     bool
}

func newFixture() *fixture {
	f := &fixture{fleet: &testkit.Net{}, proxy: &testkit.Net{}, log: &testkit.Log{}}
	f.Client = &Client{Fleet: f.fleet, Proxy: f.proxy, Log: f.log.Logger(), Sleep: func(d time.Duration) bool { f.slept += d; return !f.stopping }}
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

// A sleeping car or a refused token must not hold up the cars that can be lowered.
func TestOnlyPassingFailuresAreRetried(t *testing.T) {
	t.Parallel()
	f := newFixture()
	refused := 0
	f.Unauthorised = func() { refused++ }
	for status, want := range map[int]int{408: 1, 401: 1, 404: 1, 429: attempts, 503: attempts, 0: attempts} {
		f.slept = 0
		f.proxy.Always(status, "")
		if status == 0 {
			f.proxy.Down()
		}
		if _, err := f.Car(car()).Data(); err == nil || (status == 408) != (Status(err) == 408) {
			t.Error(status, err)
		}
		if sent := f.proxy.Sent(); len(sent) != want || f.slept != time.Duration(want-1)*retryDelay {
			t.Errorf("%d: %d requests in %s", status, len(sent), f.slept)
		}
	}
	if refused != 1 {
		t.Errorf("the refused token was reported %d times", refused)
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

func TestASleepingCarIsNotAnError(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.proxy.Always(408, "")
	if _, err := f.Car(car()).Data(); err == nil || strings.Contains(f.log.String(), "ERROR") {
		t.Error(err, f.log)
	}
}

func TestStoppingEndsTheRetries(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.stopping = true
	f.proxy.Always(503, "")
	if _, err := f.Car(car()).Data(); err == nil || len(f.proxy.Sent()) != 1 {
		t.Error(err)
	}
}

// hanging is a network that never answers.
type hanging struct{}

func (hanging) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestAnUnansweredRequestEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		f.Proxy = hanging{}
		f.Sleep = func(d time.Duration) bool { time.Sleep(d); return true }
		start := time.Now()
		if _, err := f.Car(car()).Data(); err == nil || time.Since(start) != 45*time.Second {
			t.Error(err, time.Since(start))
		}
		ctx, cancel := context.WithCancel(t.Context())
		f.Context = ctx
		time.AfterFunc(time.Second, cancel)
		start = time.Now()
		if err := f.Car(car()).Command("door_lock", object{}); err == nil || time.Since(start) != time.Second {
			t.Error("stopping the app must cancel it", err, time.Since(start))
		}
	})
}

func TestTheTokenIsNotTakenElsewhere(t *testing.T) {
	t.Parallel()
	for _, address := range []string{
		"https://fleet-api.prd.eu.vn.cloud.tesla.com@evil.example", "https://fleet-api.prd.eu.vn.cloud.tesla.com.evil.example",
	} {
		if isFleetURL(address) {
			t.Error(address)
		}
	}
	var followed atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Store(true) }))
	defer target.Close()
	proxy := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	defer proxy.Close()
	client := NewClient("", "", &proxy.URL, (&testkit.Log{}).Logger(), false)
	if err := client.Car(car()).Command("door_lock", object{}); err == nil || followed.Load() {
		t.Error("the redirect was followed", err)
	}
}

// A connection that died without notice must not be used by the next attempt.
func TestEachRequestHasItsOwnConnection(t *testing.T) {
	t.Parallel()
	var opened atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := NewClient("", "", &server.URL, (&testkit.Log{}).Logger(), false)
	for range 3 {
		if err := client.Car(car()).Command("door_lock", object{}); err != nil {
			t.Fatal(err)
		}
	}
	if opened.Load() != 3 {
		t.Error(opened.Load())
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

func TestACommandTheCarNeedsNoMoreSucceeds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		command, reason string
		status          int
	}{
		{"charge_start", "car could not execute command: is_charging", 0},
		{"charge_stop", "not_charging", 0},
		{"charge_start", "not_charging", 409},
		{"charge_start", "complete", 409},
		{"door_lock", "is_charging", 409},
	} {
		f := newFixture()
		f.proxy.Always(200, object{"response": object{"result": false, "reason": c.reason}})
		if err := f.Car(car()).Command(c.command, object{}); (err == nil) != (c.status == 0) || err != nil && Status(err) != c.status {
			t.Errorf("%s, %s: %v", c.command, c.reason, err)
		}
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

// The proxy has a self-signed certificate and gets the client certificate.
func TestARealProxy(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	certFile, keyFile := filepath.Join(folder, "cert.pem"), filepath.Join(folder, "key.pem")
	var presented atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presented.Store(int32(len(r.TLS.PeerCertificates)))
		_, _ = w.Write([]byte(`{"response":{"result":true}}`))
	}))
	server.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	server.StartTLS()
	defer server.Close()
	pair := server.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, block := range map[string]*pem.Block{
		certFile: {Type: "CERTIFICATE", Bytes: pair.Certificate[0]}, keyFile: {Type: "PRIVATE KEY", Bytes: key},
	} {
		if err := os.WriteFile(name, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log := &testkit.Log{}
	client := NewClient(certFile, keyFile, &server.URL, log.Logger(), true)
	if err := client.Car(car()).Command("door_lock", object{}); err != nil || presented.Load() != 1 {
		t.Error(err, presented.Load())
	}
	if !strings.Contains(log.String(), `result:true`) {
		t.Error("the verbose log has no answer")
	}
}
