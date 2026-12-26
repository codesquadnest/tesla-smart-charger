package overload

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

var errDown = errors.New("offline")

var errRefused = &tesla.Error{Status: 409, Detail: "refused"}

// fakeCar follows the commands it gets, unless a hook says otherwise.
type fakeCar struct {
	amps, request any
	asleep        bool
	unreachable   bool
	charging      string
	limits        []int
	manual        []int
	onData        func()
	onLimit       func(int) error
	onManual      func(int)
}

func (c *fakeCar) Data() (tesla.Data, error) {
	if c.onData != nil {
		c.onData()
	}
	if c.asleep {
		return tesla.Data{}, &tesla.Error{Status: 408}
	}
	if c.unreachable {
		return tesla.Data{}, &tesla.Error{Status: 502}
	}
	charge := map[string]any{"charging_state": cmp.Or(c.charging, "Charging"), "charger_actual_current": c.amps}
	if c.request != nil {
		charge["charge_current_request"] = c.request
	}
	return tesla.Data{State: "online", Charge: charge}, nil
}

func (c *fakeCar) SetAmpLimit(amps int) error {
	c.limits = append(c.limits, amps)
	if c.onLimit != nil {
		if err := c.onLimit(amps); err != nil {
			return err
		}
	}
	c.amps, c.request = amps, amps
	return nil
}

func (c *fakeCar) SetChargingAmps(amps int) error {
	c.manual = append(c.manual, amps)
	if c.onManual != nil {
		c.onManual(amps)
	}
	return nil
}

type event struct {
	start, end time.Time
	vehicle    string
}

type fixture struct {
	*Handler
	t        *testing.T
	store    *settings.Store
	cars     map[string]*fakeCar
	sessions []func()
	events   []event
	mu       sync.Mutex
	dropped  []string
	sleeps   []time.Duration
	now      time.Time
	home     func() (float64, error)
	onSleep  func(count int)
	log      *testkit.Log
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, cars: map[string]*fakeCar{}, now: time.Unix(1000, 0), log: &testkit.Log{}}
	f.store, _ = testkit.Store(t)
	f.home = func() (float64, error) { return 40, nil }
	f.Handler = &Handler{
		Settings:   f.store,
		Car:        func(v settings.Vehicle) Car { return f.cars[v.ID] },
		Invalidate: func(id string) { f.mu.Lock(); defer f.mu.Unlock(); f.dropped = append(f.dropped, id) },
		Consumption: func(meter.Main) (meter.Consumption, error) {
			amps, err := f.home()
			return meter.Consumption{Watts: amps * 230}, err
		},
		Save: func(start, end time.Time, id string) error {
			f.events = append(f.events, event{start, end, id})
			return nil
		},
		Sleep: func(d time.Duration) bool {
			f.sleeps = append(f.sleeps, d)
			f.now = f.now.Add(d)
			if f.onSleep != nil {
				f.onSleep(len(f.sleeps))
			}
			return len(f.sleeps) < 500
		},
		Now:   func() time.Time { return f.now },
		Start: func(run func()) { f.sessions = append(f.sessions, run) },
		Log:   f.log.Logger(),
	}
	return f
}

func (f *fixture) addCar(id string, amps int, change func(*settings.Vehicle)) *fakeCar {
	f.t.Helper()
	vehicle := settings.NewVehicle()
	vehicle.ID, vehicle.TeslaVehicleID = id, "tesla-"+id
	if change != nil {
		change(&vehicle)
	}
	if err := f.store.AddVehicle(vehicle); err != nil {
		f.t.Fatal(err)
	}
	f.cars[id] = &fakeCar{amps: amps, request: amps}
	return f.cars[id]
}

func (f *fixture) vehicle(id string) settings.Vehicle {
	vehicle, _ := f.store.Vehicle(id)
	return vehicle
}

func (f *fixture) runSessions() {
	sessions := f.sessions
	f.sessions = nil
	for _, run := range sessions {
		run()
	}
}

// follow makes the home draw base amps plus whatever the cars draw.
func (f *fixture) follow(base *float64) {
	f.home = func() (float64, error) {
		total := *base
		for _, car := range f.cars {
			total += float64(reflect.ValueOf(car.amps).Int())
		}
		return total, nil
	}
}

func (f *fixture) wantLimits(id string, want ...int) {
	f.t.Helper()
	if got := f.cars[id].limits; !reflect.DeepEqual(got, want) {
		f.t.Errorf("%s got %v, want %v", id, got, want)
	}
}

func (f *fixture) trigger(started bool, message string) {
	f.t.Helper()
	if got, text := f.Trigger(); got != started || !strings.Contains(text, message) {
		f.t.Errorf("%v %q", got, text)
	}
}

func TestTriggerThrottlesAtOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.trigger(false, "no vehicles configured")
	f.addCar("a", 20, nil)
	f.addCar("low", 7, nil)
	f.addCar("off", 20, func(v *settings.Vehicle) { v.Enabled = false })
	f.addCar("asleep", 20, nil).asleep = true
	f.trigger(true, "session started")
	f.wantLimits("a", 10)
	f.wantLimits("low", 6)
	f.wantLimits("off")
	f.wantLimits("asleep")
	slices.Sort(f.dropped)
	if !f.Active() || len(f.sessions) != 1 || !reflect.DeepEqual(f.dropped, []string{"a", "low"}) {
		t.Error(f.Active(), f.sessions, f.dropped)
	}
	if want := map[string]Wish{"a|tesla-a": {20, []int{10}}, "low|tesla-low": {7, []int{6}}}; !reflect.DeepEqual(f.wishes, want) {
		t.Error(f.wishes)
	}
	f.trigger(false, "already active")
	f.wantLimits("a", 10)
}

// Halves are rounded to the even number, as they always were.
func TestDownStepRounding(t *testing.T) {
	t.Parallel()
	for amps, want := range map[int]int{13: 6, 15: 8, 16: 8, 17: 8, 25: 12, 32: 16} {
		f := newFixture(t)
		f.addCar("a", amps, nil)
		f.trigger(true, "")
		f.wantLimits("a", want)
	}
}

func TestACarWithoutAUsableCurrentIsSkipped(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("broken", 0, nil).amps = nil
	f.addCar("a", 20, nil)
	f.trigger(true, "")
	f.wantLimits("broken")
	f.wantLimits("a", 10)
}

func TestRequestedAmps(t *testing.T) {
	t.Parallel()
	vehicle := settings.Vehicle{ChargerMaxAmps: 32}
	for _, c := range []struct {
		charge map[string]any
		want   float64
	}{
		{map[string]any{"charge_amps": 20, "charge_current_request": 22}, 22},
		{map[string]any{"charge_amps": 20}, 20}, {map[string]any{"charge_current_request": 22}, 22}, {nil, 32},
	} {
		if got := requestedAmps(tesla.Data{Charge: c.charge}, vehicle); got != c.want {
			t.Errorf("%v: %v", c.charge, got)
		}
	}
}

func TestCeiling(t *testing.T) {
	t.Parallel()
	vehicle := settings.Vehicle{ID: "a", ChargerMaxAmps: 25}
	for _, c := range []struct {
		wishes map[string]Wish
		want   float64
	}{{map[string]Wish{"a|": {Amps: 20}}, 20}, {map[string]Wish{"a|": {Amps: 32}}, 25}, {nil, 25}} {
		if got := (&Handler{wishes: c.wishes}).ceiling(vehicle); got != c.want {
			t.Errorf("%v: %v", c.wishes, got)
		}
	}
}

func TestConsumptionInAmps(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.home = func() (float64, error) { return 1, nil }
	if got, ok := f.amps(f.store.System()); !ok || math.Abs(got-1) > 1e-9 {
		t.Error(got)
	}
	cfg := f.store.System()
	cfg.Voltage = 0
	if got, ok := f.amps(cfg); ok {
		t.Error(got)
	}
	f.home = func() (float64, error) { return 5, errors.New("offline") }
	if got, ok := f.amps(f.store.System()); ok {
		t.Error(got)
	}
}

func TestAWholeSession(t *testing.T) {
	t.Parallel()
	for _, strategy := range []string{settings.StrategyProportional, settings.StrategyPriority} {
		f := newFixture(t)
		testkit.Update(t, f.store, map[string]any{"overloadStrategy": strategy})
		f.addCar("a", 20, nil)
		base := 25.0
		f.follow(&base)
		highest := 0.0
		f.onSleep = func(count int) {
			if count == 25 {
				base = 5
			}
			if now, _ := f.home(); count > 16 && count < 25 {
				highest = max(highest, now)
			}
		}
		f.trigger(true, "")
		f.now = f.now.Add(time.Second)
		start := f.now
		f.runSessions()
		if f.Active() || len(f.events) != 1 || f.events[0] != (event{start, f.now, "a"}) {
			t.Error(f.Active(), f.events)
		}
		if f.sleeps[0] != 30*time.Second {
			t.Error(f.sleeps[0])
		}
		if last := f.cars["a"].limits; last[0] != 10 || slicesMin(last) != 6 {
			t.Errorf("%s: %v", strategy, last)
		}
		if highest > 31 {
			t.Errorf("%s: the home was at %v A", strategy, highest)
		}
	}
}

func slicesMin(values []int) int {
	lowest := values[0]
	for _, value := range values {
		lowest = min(lowest, value)
	}
	return lowest
}

func TestRampUpReturnsToTheRequestedAmps(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("a", 20, nil)
	base := 5.0
	f.follow(&base)
	f.trigger(true, "")
	f.runSessions()
	f.wantLimits("a", 10, 14, 18, 20)
	if !strings.Contains(f.log.String(), "Overload resolved") || len(f.dropped) != 4 {
		t.Error(f.log, f.dropped)
	}
}

func cars(f *fixture, ids ...string) []chargingCar {
	var list []chargingCar
	for _, id := range ids {
		amps := float64(f.cars[id].amps.(int))
		list = append(list, chargingCar{Car: f.cars[id], vehicle: f.vehicle(id), amps: amps, set: amps, reported: true})
	}
	return list
}

// The table of the calculation in version 1, for a single car.
func TestProportionalReduction(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		amps        int
		home, limit float64
		want        []int
	}{
		{16, 16, 16, nil}, {15, 17, 16, []int{14}}, {15, 18, 16, []int{13}}, {25, 35, 32, []int{22}}, {7, 40, 16, []int{6}},
	} {
		f := newFixture(t)
		f.addCar("a", c.amps, nil)
		if changed := f.reduceProportionally(cars(f, "a"), c.home-c.limit); changed != (c.want != nil) {
			t.Errorf("%+v: %v", c, changed)
		}
		f.wantLimits("a", c.want...)
	}
	f := newFixture(t)
	f.addCar("a", 20, nil)
	f.addCar("b", 10, nil)
	f.reduceProportionally(cars(f, "a", "b"), 6)
	f.wantLimits("a", 16)
	f.wantLimits("b", 8)
	f.addCar("zero", 0, nil)
	if f.reduceProportionally(cars(f, "zero"), 6) {
		t.Error("nothing could change")
	}
}

func TestPriorityReduction(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("first", 20, func(v *settings.Vehicle) { v.Priority = 1 })
	f.addCar("second", 10, func(v *settings.Vehicle) { v.Priority = 2 })
	f.addCar("third", 5, func(v *settings.Vehicle) { v.Priority = 3 })
	f.reduceByPriority(cars(f, "first", "second", "third"), 6)
	f.wantLimits("third")
	f.wantLimits("second", 6)
	f.wantLimits("first", 18)
	if f.reduceByPriority(cars(f, "first"), 0) {
		t.Error("nothing to do")
	}
}

func TestStrategiesSurviveARefusal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("a", 20, nil).onLimit = func(int) error { return errRefused }
	f.addCar("b", 20, nil)
	for _, strategy := range []func([]chargingCar, float64) bool{f.reduceProportionally, f.reduceByPriority} {
		if !strategy(cars(f, "a", "b"), 10) || strategy(cars(f, "a"), 10) {
			t.Error("wrong result")
		}
	}
	if len(f.cars["b"].limits) != 2 {
		t.Error(f.cars["b"].limits)
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("a", 20, nil).onLimit = func(int) error { return errRefused }
	f.trigger(false, "no charging vehicle could be throttled")
	if f.Active() || f.sessions != nil {
		t.Error("a session that lowered nothing was started")
	}
	f.addCar("b", 20, nil)
	f.trigger(true, "")
	f.wantLimits("b", 10)
}

func TestSessionEndsWhenEveryCommandIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("a", 20, nil).onLimit = func(int) error { return errRefused }
	id := ""
	f.adjust(&id)
	if got := len(f.cars["a"].limits); got != maxIdleSteps {
		t.Error(got)
	}
}

func TestSessionEnds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		prepare func(*fixture)
		message string
	}{
		"no car charging": {func(f *fixture) { f.cars["a"].asleep = true }, "No vehicles actively charging"},
		"stopped":         {func(f *fixture) { f.cars["a"].amps = nil }, "No vehicles actively charging"},
		"disabled": {func(f *fixture) {
			if _, _, err := f.store.UpdateVehicle("a", map[string]any{"enabled": false}); err != nil {
				f.t.Fatal(err)
			}
		}, "No vehicles actively charging"},
		"meter lost": {func(f *fixture) { f.home = func() (float64, error) { return 0, errors.New("x") } }, "5 times in a row"},
		"cars lost":  {func(f *fixture) { f.cars["a"].unreachable = true }, "5 times in a row"},
		"at minimum": {func(f *fixture) { f.cars["a"].amps = 6 }, "at minimum"},

		"too long": {func(f *fixture) {
			f.cars["a"].onLimit = func(int) error { return nil }
			f.home = func() (float64, error) { f.now = f.now.Add(time.Hour); f.cars["a"].amps = 20; return 40, nil }
		}, "max duration reached"},
	} {
		f := newFixture(t)
		f.addCar("a", 20, nil)
		c.prepare(f)
		id := ""
		f.adjust(&id)
		if !strings.Contains(f.log.String(), c.message) {
			t.Errorf("%s: %s", name, f.log)
		}
	}
}

func TestShuttingDownStopsTheCommands(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("a", 20, nil)
	f.Sleep = func(time.Duration) bool { return false }
	f.adjust(new(string))
	f.wantLimits("a", 10)
}

func TestAnInterruptedSessionIsStillSaved(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*fixture){
		"stopping":  func(f *fixture) { f.Sleep = func(time.Duration) bool { return false } },
		"crash":     func(f *fixture) { f.Sleep = func(time.Duration) bool { panic("unforeseen") } },
		"bad meter": func(f *fixture) { testkit.Update(f.t, f.store, map[string]any{"energyMonitorType": "x"}) },
		"no storage": func(f *fixture) {
			f.Save = func(_, _ time.Time, id string) error { f.events = make([]event, 1); return errors.New("full") }
		},
	} {
		f := newFixture(t)
		f.addCar("a", 20, nil)
		f.trigger(true, "")
		prepare(f)
		f.runSessions()
		if len(f.events) != 1 || f.Active() {
			t.Errorf("%s: %v %v", name, f.events, f.Active())
		}
	}
}

func TestAMidSessionSettingsChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	devices := &testkit.Net{}
	f.Consumption = meter.NewReader(devices).Consumption
	testkit.Update(t, f.store, map[string]any{"energyMonitorIp": "10.0.0.1", "energyMonitorChannels": []int64{0}})
	devices.Answer(func(sent testkit.Sent) testkit.Reply {
		if strings.Contains(sent.URL, "10.0.0.1/") {
			return testkit.Reply{Body: testkit.Emeters(2300, 0)}
		}
		return testkit.Reply{Body: testkit.Emeters(0, 0, 9200)}
	})
	f.onSleep = func(count int) {
		if count == 3 {
			testkit.Update(t, f.store, map[string]any{"energyMonitorIp": "10.0.0.2", "energyMonitorChannels": []int64{2}})
		}
	}
	f.addCar("a", 8, nil)
	f.run()
	f.wantLimits("a", 6)
	for i, sent := range devices.Sent() {
		if strings.Contains(sent.URL, "10.0.0.1/") != (i < 2) {
			t.Errorf("read %d went to %s", i, sent.URL)
		}
	}
}

func TestStabilisationLowersAmpsThatRoseAgain(t *testing.T) {
	t.Parallel()
	for request, want := range map[int][]int{25: {6}, 6: nil} {
		f := newFixture(t)
		f.addCar("a", 6, nil).request = request
		f.addCar("asleep", 6, nil).asleep = true
		f.applied = map[string]int{"a|tesla-a": 6, "asleep|tesla-asleep": 6}
		readings := []float64{57, 25, 25, 25}
		f.home = func() (float64, error) {
			next := readings[0]
			readings = readings[1:]
			return next, nil
		}
		if !f.stabilise() || len(readings) != 0 {
			t.Error(readings)
		}
		f.wantLimits("a", want...)
	}
	f := newFixture(t)
	car := f.addCar("a", 9, nil)
	car.request = nil
	f.applied = map[string]int{"a|tesla-a": 6}
	f.rethrottle()
	f.wantLimits("a", 6)
}

func TestALateCarKeepsItsOwnRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("a", 12, nil)
	f.wishes = map[string]Wish{"another": {Amps: 20}}
	f.home = func() (float64, error) { return 10, nil }
	id := ""
	f.adjust(&id)
	f.wantLimits("a")
}

func TestAReplacementCarStartsFromItsOwnRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("a", 12, func(v *settings.Vehicle) { v.VIN = "5YJTEST0000000002" })
	f.wishes = map[string]Wish{"a|tesla-a": {Amps: 24}}
	f.applied = map[string]int{"a|tesla-a": 6}
	f.home = func() (float64, error) { return 10, nil }
	f.rethrottle()
	id := ""
	f.adjust(&id)
	f.wantLimits("a")
	if f.wishes["a|5YJTEST0000000002"].Amps != 12 {
		t.Error(f.wishes)
	}
}

func TestManualAmps(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 20, nil)
	if kept, err := f.SetManualAmps(f.vehicle("a"), 25); !kept || err != nil || !reflect.DeepEqual(car.manual, []int{25}) {
		t.Error(kept, err)
	}
	f.setActive(true)
	var refused Refused
	if _, err := f.SetManualAmps(f.vehicle("a"), 25); !errors.As(err, &refused) || len(car.manual) != 1 {
		t.Error(err)
	}
}

// failing is a car whose manual command fails.
type failing struct{ *fakeCar }

func (failing) SetChargingAmps(int) error { return errRefused }

func TestAFailedManualChangeCanBeRepeated(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 20, nil)
	f.Car = func(settings.Vehicle) Car { return failing{car} }
	for range 2 {
		if _, err := f.SetManualAmps(f.vehicle("a"), 25); !errors.Is(err, errRefused) {
			t.Error(err)
		}
	}
}

func TestThrottlingDoesNotWaitForAManualChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 20, nil)
	sent, release := make(chan struct{}), make(chan struct{})
	car.onManual = func(int) { close(sent); <-release }
	var manual sync.WaitGroup
	kept := true
	manual.Go(func() { kept, _ = f.SetManualAmps(f.vehicle("a"), 24) })
	<-sent
	f.trigger(true, "")
	close(release)
	manual.Wait()
	f.wantLimits("a", 10, 10)
	if kept || f.wishes["a|tesla-a"].Amps != 24 {
		t.Error(kept, f.wishes)
	}
}

func TestAManualChangeOutlastingASessionIsLowered(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 20, nil)
	car.onManual = func(int) { f.trigger(true, ""); f.setActive(false) }
	if kept, err := f.SetManualAmps(f.vehicle("a"), 24); kept || err != nil {
		t.Error(kept, err)
	}
	f.wantLimits("a", 10, 10)
	car.onManual = nil
	if kept, _ := f.SetManualAmps(f.vehicle("a"), 24); !kept || len(car.limits) != 2 {
		t.Error(kept, car.limits)
	}
	car.amps, car.request = 20, 20
	car.onManual = func(int) {
		f.trigger(true, "")
		car.onLimit = func(int) error { return errRefused }
	}
	if kept, err := f.SetManualAmps(f.vehicle("a"), 24); kept || err != nil {
		t.Error(kept, err)
	}
}

func TestALowerManualValueIsNotRaisedUnnoticed(t *testing.T) {
	t.Parallel()
	for _, finishes := range []string{"before takeover", "during throttle"} {
		f := newFixture(t)
		car := f.addCar("a", 20, nil)
		var kept bool
		manual := func() { kept, _ = f.SetManualAmps(f.vehicle("a"), 8) }
		want := 10
		if finishes == "before takeover" {
			want = 8
			car.onData = manual
			f.trigger(true, "")
		} else {
			car.onManual = func(int) { f.trigger(true, "") }
			manual()
		}
		f.wantLimits("a", want)
		if kept != (want == 8) || f.wishes["a|tesla-a"].Amps != 8 || f.applied["a|tesla-a"] != 8 {
			t.Error(finishes, kept, f.wishes, f.applied)
		}
	}
}

func TestSleepingCarsDoNotBlockManualAmps(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 20, nil)
	car.asleep = true
	seen := ""
	car.onData = func() {
		kept, err := f.SetManualAmps(f.vehicle("a"), 12)
		seen = fmt.Sprint(f.Active(), kept, err)
	}
	f.trigger(false, "")
	if seen != "false true <nil>" {
		t.Error(seen)
	}
}

func TestACrashingTriggerReleasesTheSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("a", 20, nil).onLimit = func(int) error { panic("boom") }
	for range 2 {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("the second trigger was refused")
				}
			}()
			f.Trigger()
		}()
	}
	if f.Active() {
		t.Error("a session was left behind")
	}
}

func TestConcurrentManualChangesAreRefusedPerVehicle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 20, nil)
	f.addCar("b", 20, nil)
	car.onManual = func(int) {
		var refused Refused
		if _, err := f.SetManualAmps(f.vehicle("a"), 10); !errors.As(err, &refused) {
			t.Error(err)
		}
		if kept, err := f.SetManualAmps(f.vehicle("b"), 10); !kept || err != nil {
			t.Error(kept, err)
		}
	}
	for range 2 {
		if kept, err := f.SetManualAmps(f.vehicle("a"), 12); !kept || err != nil {
			t.Error(kept, err)
		}
	}
}
