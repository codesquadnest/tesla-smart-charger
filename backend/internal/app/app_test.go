package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/history"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

// The app writes its log into the current folder, so these tests change it and cannot run in
// parallel.
type fixture struct {
	t              *testing.T
	env            Env
	vars           map[string]string
	fleet, devices *testkit.Net
	out, log       *testkit.Log
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	t.Chdir(t.TempDir())
	f := &fixture{
		t: t, vars: map[string]string{}, fleet: &testkit.Net{}, devices: &testkit.Net{},
		out: &testkit.Log{}, log: &testkit.Log{},
	}
	f.env = Env{
		Lookup: func(name string) (string, bool) { value, set := f.vars[name]; return value, set },
		Stdout: f.out, Stderr: f.log, Fleet: f.fleet, Devices: f.devices,
	}
	return f
}

func (f *fixture) write(name, content string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

const car = `[{"id":"a","name":"Car","teslaVehicleId":"777","teslaClientId":"c","teslaAccessToken":"a1","teslaRefreshToken":"r1"}]`

// start runs the app on a free port. stop shuts it down like a signal and checks the exit code.
func (f *fixture) start(args ...string) (base string, stop func()) {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready, code := make(chan string, 1), make(chan int, 1)
	f.env.Ready = func(address string) { ready <- address }
	go func() { code <- Main(ctx, append(args, "--port", "0"), f.env) }()
	select {
	case address := <-ready:
		_, port, _ := net.SplitHostPort(address)
		return "http://127.0.0.1:" + port, func() {
			f.t.Helper()
			cancel()
			if got := <-code; got != 0 {
				f.t.Errorf("exit code %d: %s", got, f.log)
			}
		}
	case got := <-code:
		cancel()
		f.t.Fatalf("exit code %d: %s", got, f.log)
	case <-time.After(10 * time.Second):
		cancel()
		f.t.Fatal("the app did not start")
	}
	return "", nil
}

func get(t *testing.T, url string) (int, map[string]any) {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(content, &body)
	return response.StatusCode, body
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !check(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened: " + what)
		}
	}
}

func TestTheWholeApp(t *testing.T) {
	f := newFixture(t)
	f.vars["TESLA_CONFIG_DIR"], f.vars["TESLA_DATA_DIR"] = "settings", filepath.Join("some", "data")
	f.vars["TESLA_PROXY_URL"] = "https://127.0.0.1:1"
	f.write("settings/system.json", `{"energyMonitorIp":"192.168.1.10","solarSource":{"enabled":true,"ip":"192.168.1.20"}}`)
	f.write("settings/vehicles.json", car)
	f.write("dashboard/dist/index.html", "the app")
	f.devices.Always(200, testkit.Emeters(100, 200))
	f.fleet.Always(200, map[string]any{"access_token": "a2", "refresh_token": "r2"})
	base, stop := f.start("-m", "-v")
	eventually(t, "the tokens are refreshed", func() bool {
		content, err := os.ReadFile("settings/vehicles.json")
		return err == nil && strings.Contains(string(content), `"r2"`)
	})
	eventually(t, "the solar meter is read", func() bool {
		_, status := get(t, base+"/api/v1/status")
		return status["energy"].(map[string]any)["solar"].(map[string]any)["watts"] == 100.0
	})
	if status, body := get(t, base+"/api/v1/status"); status != 200 || body["monitorActive"] != true {
		t.Error(status, body)
	}
	if status, _ := get(t, base+"/any/page?token=s3cret"); status != 200 {
		t.Error(status)
	}
	stop()
	if _, err := os.Stat("some/data/tesla_smart_charger.db"); err != nil {
		t.Error(err)
	}
	file, err := os.ReadFile(logFile)
	if err != nil || !strings.Contains(string(file), "shutting down") || strings.Contains(string(file), "GET /") {
		t.Error(string(file), err)
	}
	if text := f.log.String(); strings.Contains(text, "s3cret") || !strings.Contains(text, "GET /any/page?token=[redacted]") ||
		strings.Contains(text, "did not stop") {
		t.Error(text)
	}
}

func TestWithoutTheMonitorFlag(t *testing.T) {
	f := newFixture(t)
	f.write("config/system.json", `{"energyMonitorIp":"192.168.1.10"}`)
	base, stop := f.start()
	if _, body := get(t, base+"/api/v1/status"); body["monitorActive"] != false {
		t.Error(body)
	}
	stop()
	if _, err := os.Stat("tesla_smart_charger.db"); err != nil {
		t.Error("the default is the current folder", err)
	}
}

// Tesla may have spent the old refresh token by the time the app is told to stop.
func TestShutdownWaitsForATokenRefresh(t *testing.T) {
	f := newFixture(t)
	f.write("config/vehicles.json", car)
	asked, release := make(chan struct{}), make(chan struct{})
	f.fleet.Answer(func(testkit.Sent) testkit.Reply {
		close(asked)
		<-release
		return testkit.Reply{Body: map[string]any{"access_token": "a2", "refresh_token": "r2"}}
	})
	_, stop := f.start()
	<-asked
	time.AfterFunc(100*time.Millisecond, func() { close(release) })
	stop()
	if content, err := os.ReadFile("config/vehicles.json"); err != nil || !strings.Contains(string(content), `"r2"`) {
		t.Error("the new tokens were lost", string(content), err)
	}
}

func TestAnOverloadSessionIsSavedOnShutdown(t *testing.T) {
	f := newFixture(t)
	f.write("config/vehicles.json", car)
	proxy := &testkit.Net{}
	proxy.Always(200, map[string]any{"response": map[string]any{
		"state": "online", "charge_state": map[string]any{"charging_state": "Charging", "charger_actual_current": 20},
	}})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, err := proxy.RoundTrip(r)
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.Copy(w, response.Body)
	}), ReadHeaderTimeout: time.Second}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()
	f.vars["TESLA_PROXY_URL"] = "http://" + listener.Addr().String()
	base, stop := f.start()
	if status, body := get(t, base+"/overload"); status != 200 {
		t.Error(status, body)
	}
	if _, body := get(t, base+"/api/v1/status"); body["overloadActive"] != true {
		t.Error(body)
	}
	stop()
	events, err := history.DB{Path: "tesla_smart_charger.db"}.List(history.Filter{Limit: 5})
	if err != nil || len(events) != 1 {
		t.Error(events, err)
	}
}

func TestPrintingTheVehicles(t *testing.T) {
	f := newFixture(t)
	if code := Main(t.Context(), []string{"vehicles"}, f.env); code != 0 || !strings.Contains(f.out.String(), "No vehicles configured") {
		t.Error(code, f.out)
	}
	f.write("config/vehicles.json", car)
	f.fleet.Always(200, `{"response":[{"id":12,"display_name":"Red","vin":"5YJ"}]}`)
	if code := Main(t.Context(), []string{"vehicles", "-v"}, f.env); code != 0 || !strings.Contains(f.out.String(), "12         - Red - VIN - 5YJ") {
		t.Error(code, f.out)
	}
	f.write("config/vehicles.json", `[{"name":"none","enabled":true}]`)
	f.fleet.Always(200, `{}`)
	if code := Main(t.Context(), []string{"vehicles"}, f.env); code != 0 {
		t.Error(code, f.log)
	}
}

func TestBadStarts(t *testing.T) {
	f := newFixture(t)
	busy, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	port := strconv.Itoa(busy.Addr().(*net.TCPAddr).Port)
	f.write("file", "")
	for _, c := range []struct {
		args       []string
		name, path string
		code       int
		message    string
	}{
		{[]string{"--help"}, "", "", 0, "print the vehicle list"},
		{[]string{"--nope"}, "", "", 2, "not defined"},
		{[]string{"--database", "mysql"}, "", "", 2, "invalid implementation type: mysql"},
		{[]string{"-p", port}, "", "", 1, "address already in use"},
		{nil, "TESLA_CONFIG_DIR", "file/config", 1, "could not load the settings"},
		{nil, "TESLA_DATA_DIR", "file/data", 1, "database initialisation failed"},
	} {
		f.vars = map[string]string{}
		if c.name != "" {
			f.vars[c.name] = c.path
		}
		output := &bytes.Buffer{}
		f.env.Stderr = output
		if code := Main(t.Context(), c.args, f.env); code != c.code || !strings.Contains(output.String(), c.message) {
			t.Errorf("%v %s: %d %s", c.args, c.name, code, output)
		}
	}
}

func TestVerboseNeedsTheVariableToo(t *testing.T) {
	for _, debug := range []bool{false, true} {
		f := newFixture(t)
		if debug {
			f.vars["TSM_VERBOSE"] = ""
		}
		f.write("config/vehicles.json", car)
		f.fleet.Always(200, `{"response":[{"display_name":"Private"}]}`)
		Main(t.Context(), []string{"--verbose", "vehicles"}, f.env)
		if strings.Contains(f.log.String(), "Private") != debug {
			t.Error(debug, f.log)
		}
	}
}

func TestTheRealEnvironment(t *testing.T) {
	t.Setenv("TSC_TEST", "x")
	env := OSEnv()
	if env.get("TSC_TEST", "y") != "x" || env.get("TSC_TEST_UNSET", "y") != "y" || env.Stdout != os.Stdout {
		t.Error("unexpected environment")
	}
}
