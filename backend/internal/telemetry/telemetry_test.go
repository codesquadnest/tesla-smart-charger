package telemetry

import (
	"errors"
	"testing"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

type fixture struct {
	*Cache
	now     time.Time
	pending []func()
	fetched int
	data    tesla.Data
	err     error
	log     *testkit.Log
}

func newFixture() *fixture {
	f := &fixture{now: time.Unix(1000, 0), log: &testkit.Log{}}
	f.data = tesla.Data{State: "online", Charge: map[string]any{"charge_limit_soc": 80}}
	f.Cache = NewCache(func(settings.Vehicle) (tesla.Data, error) { f.fetched++; return f.data, f.err }, f.log.Logger())
	f.Now = func() time.Time { return f.now }
	f.Start = func(run func()) { f.pending = append(f.pending, run) }
	return f
}

// run finishes the refreshes that have started so far.
func (f *fixture) run() {
	pending := f.pending
	f.pending = nil
	for _, refresh := range pending {
		refresh()
	}
}

func car() settings.Vehicle {
	return settings.Vehicle{ID: "veh-1", Name: "Model Y", TeslaVehicleID: "777", Enabled: true}
}

func TestOnlyUsableVehiclesAreFetched(t *testing.T) {
	t.Parallel()
	f := newFixture()
	disabled, unknown := car(), car()
	disabled.Enabled, unknown.TeslaVehicleID = false, ""
	for _, vehicle := range []settings.Vehicle{disabled, unknown} {
		if got := f.Get(vehicle, false); got.Online || got.Pending || got.TelemetryAgeSecs != nil || got.Refreshing {
			t.Error(got)
		}
	}
	if len(f.pending) != 0 || f.Age("nope") != nil {
		t.Error("something was fetched")
	}
}

func TestFirstReadIsPending(t *testing.T) {
	t.Parallel()
	f := newFixture()
	if got := f.Get(car(), false); !got.Pending || !got.Refreshing || got.Name != "Model Y" {
		t.Error(got)
	}
	if f.Refresh(car()) || len(f.pending) != 1 {
		t.Error("a second refresh was started")
	}
	f.run()
	f.now = f.now.Add(3 * time.Second)
	got := f.Get(car(), false)
	if got.Pending || got.Refreshing || !got.Online || got.ChargeLimitSoc != 80 || *got.TelemetryAgeSecs != 3 || f.fetched != 1 {
		t.Error(got)
	}
	got.ChargeLimitSoc = 999
	if f.Get(car(), false).ChargeLimitSoc != 80 {
		t.Error("the cached entry was changed")
	}
}

func TestTTL(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		state           string
		overload        bool
		age             time.Duration
		wantedToRefresh bool
	}{
		{"online", false, 29 * time.Second, false}, {"online", false, 30 * time.Second, true},
		{"asleep", false, 299 * time.Second, false}, {"asleep", false, 300 * time.Second, true},
		{"asleep", true, 30 * time.Second, true},
	} {
		f := newFixture()
		f.data.State = c.state
		f.Refresh(car())
		f.run()
		f.now = f.now.Add(c.age)
		if f.Get(car(), c.overload); (len(f.pending) == 1) != c.wantedToRefresh {
			t.Errorf("%+v: %d", c, len(f.pending))
		}
	}
}

func TestASupersededRefreshIsDiscarded(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.Refresh(car())
	f.Invalidate("veh-1")
	f.run()
	if f.Age("veh-1") != nil || len(f.pending) != 0 {
		t.Error("data from before the command was kept")
	}
	f.data.Charge = map[string]any{"charge_limit_soc": 90}
	f.Get(car(), false)
	f.run()
	if got := f.Get(car(), false); got.ChargeLimitSoc != 90 {
		t.Error(got)
	}
}

func TestARefreshAskedForMeanwhileUsesTheNewSettings(t *testing.T) {
	t.Parallel()
	f := newFixture()
	var fetched []string
	f.Fetch = func(v settings.Vehicle) (tesla.Data, error) {
		fetched = append(fetched, v.TeslaAccessToken)
		return f.data, nil
	}
	old, edited := car(), car()
	old.TeslaAccessToken, edited.TeslaAccessToken = "old", "new"
	f.Refresh(old)
	f.Invalidate("veh-1")
	f.Refresh(edited)
	f.run()
	f.run()
	if len(fetched) != 2 || fetched[1] != "new" || len(f.pending) != 0 || f.Age("veh-1") == nil {
		t.Error(fetched)
	}
}

func TestSettingsAreAlwaysTheCurrentOnes(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.Refresh(car())
	f.run()
	edited := car()
	edited.Name, edited.ChargerMaxAmps = "New", 16
	if got := f.Get(edited, false); got.Name != "New" || got.ChargerMaxAmps != 16 || !got.Online {
		t.Error(got)
	}
}

func TestFieldsOfTheCar(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.data = tesla.Data{State: "online", Climate: map[string]any{"is_climate_on": false}, Charge: map[string]any{
		"charge_current_request": 16, "minutes_to_full_charge": 165, "charge_port_door_open": true, "battery_level": 55,
	}}
	f.Refresh(car())
	f.run()
	got := f.Get(car(), false)
	if got.ChargeCurrentRequest != 16 || got.MinutesToFullCharge != 165 || got.ChargePortOpen != true || got.ClimateOn != false || got.BatteryLevel != 55 {
		t.Error(got)
	}
	f.data = tesla.Data{State: "online"}
	f.Invalidate("veh-1")
	f.Refresh(car())
	f.run()
	if got := f.Get(car(), false); !got.Online || got.BatteryLevel != nil || got.ClimateOn != nil {
		t.Error(got)
	}
}

func TestAFailedFetchIsAnOfflineCar(t *testing.T) {
	t.Parallel()
	f := newFixture()
	for _, err := range []error{&tesla.Error{Status: 408}, errors.New("down")} {
		f.err = err
		f.Invalidate("veh-1")
		f.Refresh(car())
		f.run()
		if got := f.Get(car(), false); got.Online || got.Pending {
			t.Error(got)
		}
	}
	f.Fetch = func(settings.Vehicle) (tesla.Data, error) { panic("unforeseen") }
	f.Refresh(car())
	f.run()
	if got := f.Get(car(), false); got.Online || got.Refreshing {
		t.Error(got)
	}
}

func TestRefreshesRunInTheBackground(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	c := NewCache(func(settings.Vehicle) (tesla.Data, error) {
		<-release
		return tesla.Data{State: "online"}, nil
	}, (&testkit.Log{}).Logger())
	if got := c.Get(car(), false); !got.Pending {
		t.Error(got)
	}
	close(release)
	for c.Age("veh-1") == nil {
		time.Sleep(time.Millisecond)
	}
}
