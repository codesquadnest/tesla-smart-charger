package monitor

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/energy"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

const mainIP, otherIP = "192.168.1.10", "192.168.1.20"

type fixture struct {
	*Main
	store    *settings.Store
	devices  *testkit.Net
	log      *testkit.Log
	triggers int
	started  bool
	busy     bool
	free     []float64
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{devices: &testkit.Net{}, log: &testkit.Log{}, started: true}
	f.store, _ = testkit.Store(t)
	testkit.Update(t, f.store, map[string]any{"energyMonitorIp": mainIP})
	f.Main = &Main{
		Settings: f.store.System, Read: meter.NewReader(f.devices).Consumption, Now: time.Now, Log: f.log.Logger(),
		Trigger: func() (bool, string) { f.triggers++; return f.started, "message" },
		Busy:    func() bool { return f.busy }, Restore: func(free float64) { f.free = append(f.free, free) },
	}
	return f
}

func TestASessionIsTriggeredOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.devices.Always(200, testkit.Emeters(9200, 0))
	f.Poll()
	if f.triggers != 1 || *f.State().Amps != 40 {
		t.Error(f.triggers, f.State())
	}
	f.busy = true
	f.Poll()
	f.Poll()
	if f.triggers != 1 {
		t.Errorf("triggered %d times during a session", f.triggers)
	}
	f.busy = false
	f.Poll()
	if f.triggers != 2 {
		t.Error("an overload that outlasts a session needs another one")
	}
}

func TestCarsThatCannotBeLoweredAreAskedLessOften(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	now := time.Unix(1000, 0)
	f.Now = func() time.Time { return now }
	f.started = false
	f.devices.Always(200, testkit.Emeters(9200, 0))
	var at []int
	for second := 0; second <= 300; second += 15 {
		before := f.triggers
		f.Poll()
		if f.triggers > before {
			at = append(at, second)
		}
		now = now.Add(pollInterval)
	}
	if !slices.Equal(at, []int{0, 15, 45, 105, 165, 225, 285}) || !strings.Contains(f.log.String(), "skipped: message") {
		t.Error(at)
	}
	f.devices.Always(200, testkit.Emeters(2300, 0))
	f.Poll()
	f.devices.Always(200, testkit.Emeters(9200, 0))
	before := f.triggers
	f.Poll()
	if f.triggers != before+1 {
		t.Error("a new overload must not wait")
	}
}

func TestFreeAmpsAreOfferedForRestoring(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.devices.Always(200, testkit.Emeters(2300, 0))
	f.Poll()
	f.busy = true
	f.Poll()
	f.busy = false
	f.devices.Down()
	f.Poll()
	if !slices.Equal(f.free, []float64{20}) || f.triggers != 0 {
		t.Error(f.free, f.triggers)
	}
}

func TestAFaultyChannelDoesNotHideAnOverload(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.devices.Always(200, `{"emeters":[{"power":9200,"is_valid":true},{"power":0,"is_valid":false}]}`)
	f.Poll()
	if f.triggers != 1 || f.State().Error != "channel_invalid" {
		t.Error(f.triggers, f.State())
	}
}

func TestAnUnusableReplyNeverTriggers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.devices.Always(200, `{"emeters":[]}`)
	f.Poll()
	if got := f.State(); f.triggers != 0 || got.Amps != nil || got.Error != "bad_response" ||
		!strings.Contains(f.log.String(), "overload protection is not working") {
		t.Error(got)
	}
}

func TestAddressAndChannelsChangeTogether(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.devices.Answer(func(sent testkit.Sent) testkit.Reply {
		if strings.Contains(sent.URL, mainIP) {
			return testkit.Reply{Body: testkit.Emeters(2300, 4600)}
		}
		return testkit.Reply{Body: testkit.Emeters(460, 1, 230)}
	})
	f.Poll()
	for _, c := range []struct {
		change map[string]any
		want   float64
	}{
		{map[string]any{"energyMonitorIp": otherIP, "energyMonitorChannels": []int64{0, 2}}, 690},
		{map[string]any{"energyMonitorChannels": []int64{0}}, 460},
	} {
		testkit.Update(t, f.store, c.change)
		f.Poll()
		if got := f.State().Last.Watts; got != c.want {
			t.Error(got)
		}
	}
	for i, sent := range f.devices.Sent() {
		if strings.Contains(sent.URL, mainIP) != (i == 0) {
			t.Error(sent)
		}
	}
}

func TestTheOldMeterIsForgotten(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.devices.Always(200, testkit.Emeters(1, 2))
	f.Poll()
	testkit.Update(t, f.store, map[string]any{"energyMonitorIp": ""})
	f.Poll()
	if got := f.State(); got.Amps != nil || !got.Last.At.IsZero() || got.Error != "misconfigured" {
		t.Error(got)
	}
	testkit.Update(t, f.store, map[string]any{"energyMonitorIp": mainIP})
	f.Poll()
	if got := f.State(); got.Last.Watts != 3 || got.Error != "" {
		t.Error(got)
	}
}

// Without this the app had to be restarted after onboarding before it protected anything.
func TestAMeterConfiguredLaterIsPolled(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	testkit.Update(t, f.store, map[string]any{"energyMonitorIp": ""})
	f.devices.Always(200, testkit.Emeters(230, 0))
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		go f.Run(ctx)
		time.Sleep(time.Minute)
		if f.Active() || f.Protecting() {
			t.Error("nothing is configured yet")
		}
		testkit.Update(t, f.store, map[string]any{"energyMonitorIp": mainIP})
		time.Sleep(pollInterval + time.Second)
		if !f.Active() || !f.Protecting() || *f.State().Amps != 1 {
			t.Error("not protected", f.State())
		}
		cancel()
		synctest.Wait()
		if f.Active() || f.Protecting() {
			t.Error("still running")
		}
	})
}

func TestProtectionNeedsARecentReading(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	now := time.Unix(1000, 0)
	f.Now = func() time.Time { return now }
	f.setRunning(true)
	f.devices.Always(200, testkit.Emeters(1, 1))
	f.Poll()
	if !f.Protecting() {
		t.Error("not protected")
	}
	now = now.Add(maxReadingAge)
	if f.Protecting() {
		t.Error("the reading is too old")
	}
	f.Poll()
	f.devices.Down()
	f.Poll()
	if f.Protecting() {
		t.Error("the last read failed")
	}
}

func TestJobsSurviveACrash(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		runs := 0
		log := &testkit.Log{}
		go Every(ctx, 0, log.Logger(), "Job", func() time.Duration { runs++; panic("unforeseen") })
		time.Sleep(2*pollInterval + time.Second)
		cancel()
		synctest.Wait()
		if runs != 3 || !strings.Contains(log.String(), "Unhandled error in Job: unforeseen") {
			t.Error(runs, log)
		}
	})
}

func TestAHungSourceDoesNotDelayTheMainMeter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	testkit.Update(t, f.store, map[string]any{"solarSource": map[string]any{"enabled": true, "ip": otherIP}})
	f.devices.Always(200, testkit.Emeters(100, 200))
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	sources := energy.NewSources(meter.NewReader(f.devices), f.log.Logger())
	sources.Read = func(settings.Source) (float64, error) { close(entered); <-release; return 0, nil }
	ctx, cancel := context.WithCancel(t.Context())
	go func() { RunSources(ctx, sources, f.store.System, f.log.Logger()); close(done) }()
	<-entered
	f.Poll()
	if f.State().Last.Watts != 300 {
		t.Error(f.State())
	}
	cancel()
	close(release)
	<-done
}

func TestTokenRefresh(t *testing.T) {
	t.Parallel()
	store, _ := testkit.Store(t)
	add := func(id string, change func(*settings.Vehicle)) {
		vehicle := settings.NewVehicle()
		vehicle.ID, vehicle.TeslaClientID, vehicle.TeslaRefreshToken = id, "client", "r1"
		change(&vehicle)
		if err := store.AddVehicle(vehicle); err != nil {
			t.Fatal(err)
		}
	}
	add("a", func(*settings.Vehicle) {})
	add("off", func(v *settings.Vehicle) { v.Enabled = false })
	add("no client", func(v *settings.Vehicle) { v.TeslaClientID = "" })
	add("no token", func(v *settings.Vehicle) { v.TeslaRefreshToken = "" })
	testkit.Update(t, store, map[string]any{"region": "na"})
	var mu sync.Mutex
	var asked []string
	var fail error
	expect := func(count int) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(asked) != count {
			t.Errorf("asked %d times, want %d", len(asked), count)
		}
	}
	reset := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		asked, fail = nil, err
	}
	during := func() {}
	refresh := func(v settings.Vehicle, region string) (string, string, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, v.ID+" "+region)
		during()
		if v.ID == "off" {
			return "", "", errors.New("signed out")
		}
		return "a2", "r2", fail
	}
	tokens := NewTokens(store, refresh, (&testkit.Log{}).Logger())
	if !tokens.RefreshAll() || !slices.Equal(asked, []string{"a na", "off na"}) {
		t.Error(asked)
	}
	if car, _ := store.Vehicle("a"); car.TeslaAccessToken != "a2" || car.TeslaRefreshToken != "r2" {
		t.Error(car)
	}
	during = func() {
		if _, _, err := store.UpdateVehicle("a", map[string]any{"teslaRefreshToken": "newer"}); err != nil {
			t.Error(err)
		}
	}
	if !tokens.RefreshAll() {
		t.Error("a newer sign-in is not a failure")
	}
	if car, _ := store.Vehicle("a"); car.TeslaRefreshToken != "newer" {
		t.Error(car)
	}
	during = func() {}
	synctest.Test(t, func(t *testing.T) {
		if err := removeCar(store, "off"); err != nil {
			t.Fatal(err)
		}
		reset(errors.New("down"))
		tokens := NewTokens(store, refresh, (&testkit.Log{}).Logger())
		ctx, cancel := context.WithCancel(t.Context())
		go tokens.Run(ctx)
		time.Sleep(time.Second)
		expect(1)
		reset(nil)
		time.Sleep(refreshRetry)
		expect(1)
		time.Sleep(refreshInterval - time.Minute)
		expect(1)
		time.Sleep(2 * time.Minute)
		expect(2)
		tokens.Unauthorised()
		time.Sleep(time.Second)
		expect(2)
		time.Sleep(refreshRetry)
		tokens.Unauthorised()
		tokens.Unauthorised()
		time.Sleep(time.Second)
		expect(3)
		cancel()
		synctest.Wait()
	})
}

func removeCar(store *settings.Store, id string) error {
	_, err := store.RemoveVehicle(id)
	return err
}

func TestRefreshedTokensThatCannotBeSaved(t *testing.T) {
	t.Parallel()
	store, dir := testkit.Store(t)
	vehicle := settings.NewVehicle()
	vehicle.TeslaClientID, vehicle.TeslaRefreshToken = "c", "r"
	if err := store.AddVehicle(vehicle); err != nil {
		t.Fatal(err)
	}
	testkit.BreakFolder(t, dir)
	tokens := &Tokens{Settings: store, Log: (&testkit.Log{}).Logger(), Refresh: func(settings.Vehicle, string) (string, string, error) {
		return "a2", "r2", nil
	}}
	if tokens.RefreshAll() {
		t.Error("the failure was not reported")
	}
}
