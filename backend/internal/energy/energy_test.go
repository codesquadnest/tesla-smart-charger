package energy

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

type fixture struct {
	*Sources
	t    *testing.T
	now  time.Time
	read map[int]func() (float64, error)
	cfg  settings.System
}

// newFixture has solar on channel 0 and, if asked, a battery on channel 1 of the same device.
func newFixture(t *testing.T, solar, battery bool) *fixture {
	t.Helper()
	f := &fixture{t: t, now: time.Unix(1000, 0), read: map[int]func() (float64, error){}, cfg: settings.DefaultSystem()}
	f.cfg.EnergyMonitorIP = "192.168.1.10"
	one := settings.Source{Enabled: solar, Type: settings.MeterShellyEM, IP: "192.168.1.20", Channels: []int{0}}
	f.cfg.SolarSource = one
	one.Enabled, one.Channels = battery, []int{1}
	f.cfg.BatterySource = one
	f.Sources = NewSources(meter.NewReader(&testkit.Net{}), (&testkit.Log{}).Logger())
	f.Now = func() time.Time { return f.now }
	f.Read = func(source settings.Source) (float64, error) { return f.read[source.Channels[0]]() }
	return f
}

func watts(value float64) func() (float64, error) {
	return func() (float64, error) { return value, nil }
}

func broken(code string) func() (float64, error) {
	return func() (float64, error) { return 0, &meter.Error{Code: code} }
}

func (f *fixture) snapshot(grid float64) Status {
	return f.Snapshot(f.cfg, Measurement{Watts: grid, At: f.now}, "", true)
}

func check(t *testing.T, name string, got Reading, state string, watts any, code string) {
	t.Helper()
	var gotWatts any
	if got.Watts != nil {
		gotWatts = *got.Watts
	}
	gotCode := ""
	if got.Error != nil {
		gotCode = *got.Error
	}
	if got.State != state || gotWatts != watts || gotCode != code {
		t.Errorf("%s: %s %v %q, want %s %v %q", name, got.State, gotWatts, gotCode, state, watts, code)
	}
}

func TestSnapshotWithoutSources(t *testing.T) {
	t.Parallel()
	got := newFixture(t, false, false).snapshot(1200)
	check(t, "solar", got.Solar, "not_configured", nil, "")
	check(t, "battery", got.Battery, "not_configured", nil, "")
	check(t, "grid", got.Grid, "ok", 1200.0, "")
	check(t, "home", got.Home, "ok", 1200.0, "")
}

func TestHomeIsGridPlusSolarPlusBattery(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true, true)
	f.read[0], f.read[1] = watts(5000), watts(-1500)
	f.Poll(f.cfg)
	check(t, "home", f.snapshot(-2000).Home, "ok", 1500.0, "")
}

func TestNegativeHome(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false, false)
	check(t, "noise", f.snapshot(-30).Home, "ok", 0.0, "")
	check(t, "contradiction", f.snapshot(-500).Home, "unavailable", nil, "inconsistent")
}

func TestAFailingSourceLeavesTheOthersIntact(t *testing.T) {
	t.Parallel()
	for code, read := range map[string]func() (float64, error){
		"unreachable":  broken("unreachable"),
		"bad_response": func() (float64, error) { panic("unforeseen") },
	} {
		f := newFixture(t, true, true)
		f.read[0], f.read[1] = read, watts(300)
		f.Poll(f.cfg)
		got := f.snapshot(900)
		check(t, "solar", got.Solar, "unavailable", nil, code)
		check(t, "battery", got.Battery, "ok", 300.0, "")
		check(t, "grid", got.Grid, "ok", 900.0, "")
		check(t, "home", got.Home, "unavailable", nil, "missing_source")
	}
}

func TestReadingsAge(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true, false)
	f.read[0] = watts(700)
	f.Poll(f.cfg)
	at := f.now
	f.read[0] = broken("unreachable")
	f.Poll(f.cfg)
	check(t, "failed once", f.snapshot(0).Solar, "stale", 700.0, "unreachable")
	for _, c := range []struct {
		after time.Duration
		state string
		watts any
		code  string
	}{{60 * time.Second, "stale", 700.0, ""}, {200 * time.Second, "unavailable", nil, "no_recent_reading"}} {
		f.now = at.Add(c.after)
		got := f.Snapshot(f.cfg, Measurement{Watts: 700, At: at}, "", true)
		check(t, "grid", got.Grid, c.state, c.watts, c.code)
		check(t, "solar", got.Solar, c.state, c.watts, "unreachable")
		check(t, "home", got.Home, "unavailable", nil, "missing_source")
	}
}

func TestAReconfiguredSourceDropsItsReading(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true, false)
	f.read[0] = watts(700)
	f.Poll(f.cfg)
	f.cfg.SolarSource.Invert = true
	check(t, "solar", f.snapshot(0).Solar, "pending", nil, "")
}

func TestAnUnsafeSourceIsNeverPolled(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true, false)
	f.cfg.SolarSource.IP = "169.254.169.254"
	f.read[0] = func() (float64, error) { t.Error("polled"); return 0, nil }
	f.Poll(f.cfg)
	check(t, "solar", f.snapshot(0).Solar, "unavailable", nil, "misconfigured")
}

func TestSnapshotWithoutAMonitorOrMeter(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true, false)
	got := f.Snapshot(f.cfg, Measurement{Watts: 500, At: f.now}, "", false)
	check(t, "grid", got.Grid, "unavailable", nil, "monitor_inactive")
	check(t, "solar", got.Solar, "unavailable", nil, "monitor_inactive")
	got = f.Snapshot(settings.DefaultSystem(), Measurement{}, "", true)
	check(t, "grid", got.Grid, "not_configured", nil, "")
	check(t, "home", got.Home, "unavailable", nil, "missing_source")
}

func TestAFaultyGridChannelIsDegraded(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false, false)
	got := f.Snapshot(f.cfg, Measurement{Watts: 5, At: f.now}, "channel_invalid", true)
	check(t, "grid", got.Grid, "degraded", 5.0, "channel_invalid")
}

func TestDeviceIP(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"10.0.0.7": "10.0.0.7", "FD00::1": "fd00::1", "192.168.1.5": "192.168.1.5"} {
		if got, err := DeviceIP(in); err != nil || got != want {
			t.Error(got, err)
		}
	}
	for _, in := range []string{"10.0.0.07", "", "x", "100::1", "::ffff:169.254.1.1", "ff02::1", "255.255.255.255"} {
		if got, err := DeviceIP(in); err == nil {
			t.Errorf("%q: %s", in, got)
		}
	}
}

func TestTheRealResolver(t *testing.T) {
	t.Parallel()
	c := NewChecker(meter.NewReader(&testkit.Net{}), (&testkit.Log{}).Logger())
	addresses, err := c.Resolve(t.Context(), "localhost")
	if err != nil || len(addresses) == 0 || !addresses[0].IsLoopback() {
		t.Error(addresses, err)
	}
	if err := c.mainHost("127.0.0.1"); err == nil {
		t.Error("loopback was accepted")
	}
}

func TestAHostNameIsCheckedAtEachConnection(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	client := http.Client{Transport: NewTransport()}
	response, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	if response, err := client.Get("http://localhost:" + port); err == nil || !strings.Contains(err.Error(), "is not allowed") {
		if err == nil {
			_ = response.Body.Close()
		}
		t.Error(err)
	}
}
