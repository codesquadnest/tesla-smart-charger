package overload

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
)

// live does what the monitor does every 15 seconds, with a home whose other appliances draw
// base amps at a given number of seconds. It returns the seconds spent over the limit.
func (f *fixture) live(until int, base func(second int) float64) (over int) {
	f.t.Helper()
	begin := f.now
	second := func() int { return int(f.now.Sub(begin).Seconds()) }
	draw := func() float64 {
		total := base(second())
		for _, car := range f.cars {
			if !car.asleep && car.charging == "" {
				total += float64(car.amps.(int))
			}
		}
		return total
	}
	f.home = func() (float64, error) { return draw(), nil }
	limit := f.store.System().HomeMaxAmps
	f.Sleep = func(d time.Duration) bool {
		if draw() > limit {
			over += int(d.Seconds())
		}
		f.now = f.now.Add(d)
		return second() < until
	}
	for second() < until {
		if amps := draw(); amps > limit {
			f.Trigger()
		} else {
			f.Restore(limit - amps)
		}
		f.runSessions()
		f.Sleep(15 * time.Second)
	}
	return over
}

func constant(amps float64) func(int) float64 { return func(int) float64 { return amps } }

func TestALargeOverloadIsReducedFurtherSoon(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("a", 32, func(v *settings.Vehicle) { v.ChargerMaxAmps = 32 })
	over := f.live(600, constant(18))
	if f.cars["a"].limits[0] != 16 || f.cars["a"].limits[1] != 12 || over > 90 {
		t.Error(f.cars["a"].limits, over)
	}
}

func TestTheDriversAmpsSurviveSeveralSessions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 16, nil)
	f.live(7200, func(second int) float64 {
		if second < 2400 {
			return 28
		}
		return 5
	})
	if car.amps != 16 || len(f.wishes) != 0 {
		t.Error(car.limits, f.wishes)
	}
	if len(f.events) > 2 {
		t.Errorf("%d sessions were stored", len(f.events))
	}
}

func TestARestartDoesNotForgetTheDriversAmps(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 16, nil)
	var stored map[string]Wish
	f.Remember = func(wishes map[string]Wish) error { stored = maps.Clone(wishes); return nil }
	f.live(300, constant(28))
	if stored["a|tesla-a"].Amps != 16 {
		t.Fatal(stored)
	}
	next := newFixture(t)
	next.addCar("a", 0, nil)
	next.cars["a"] = car
	next.Recall(stored)
	next.live(600, constant(5))
	if car.amps != 16 || len(next.events) != 0 {
		t.Error(car.limits, next.events)
	}
}

func TestAMeterOutageDoesNotLeaveTheCarLow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 16, nil)
	reads := 0
	f.trigger(true, "")
	f.home = func() (float64, error) {
		if reads++; reads < 4 || reads > 7 && reads < 10 {
			return 0, errDown
		}
		return 5 + float64(car.amps.(int)), nil
	}
	f.runSessions()
	if car.amps != 16 || !strings.Contains(f.log.String(), "Overload resolved") {
		t.Error(car.limits, f.log)
	}
}

func TestRaisingTheCarsKeepsTheHomeWithinItsLimit(t *testing.T) {
	t.Parallel()
	for _, base := range []float64{5, 9, 15} {
		f := newFixture(t)
		f.addCar("a", 16, nil)
		f.addCar("b", 16, nil)
		f.live(3600, constant(base))
		highest := base
		for _, car := range f.cars {
			highest += float64(car.amps.(int))
		}
		if over := f.live(3600, constant(base)); over != 0 || highest > 30 || highest < 27 {
			t.Errorf("base %v: %d s over the limit, now at %v A", base, over, highest)
		}
	}
}

func TestLowerAmpsFromTheVehicleAppAreRespected(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 16, nil)
	base := 20.0
	f.follow(&base)
	f.trigger(true, "")
	base = 5
	car.amps, car.request = 7, 7
	f.runSessions()
	f.wantLimits("a", 8)
}

func TestACarIsNeverRaisedByAnOverload(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("low", 5, nil)
	f.trigger(false, "no charging vehicle could be throttled")
	f.addCar("a", 16, nil)
	if _, err := f.store.UpdateSystem(map[string]any{"downStepPercentage": 50.0}); err != nil {
		t.Fatal(err)
	}
	f.trigger(true, "")
	f.reduceProportionally(cars(f, "low", "a"), 3)
	f.wantLimits("low")
	if got := f.cars["a"].limits; got[0] != 8 {
		t.Error(got)
	}
}

func TestAHugeMaximumDuration(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 16, nil)
	if _, err := f.store.UpdateSystem(map[string]any{"maxSessionDuration": int64(10_000_000_000)}); err != nil {
		t.Fatal(err)
	}
	base := 5.0
	f.follow(&base)
	f.trigger(true, "")
	f.runSessions()
	if car.amps != 16 {
		t.Error(car.limits)
	}
}

func TestACarThatDoesNotAnswerDelaysNoOther(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lowered := make(chan struct{})
	slow := f.addCar("slow", 20, nil)
	slow.asleep = true
	slow.onData = func() { <-lowered }
	f.addCar("a", 20, nil).onLimit = func(int) error { close(lowered); return nil }
	f.trigger(true, "")
	f.wantLimits("a", 10)
}

func TestACarThatIsNotChargingIsAskedLessAndLess(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	car := f.addCar("a", 6, nil)
	car.charging = "Complete"
	asked := 0
	car.onData = func() { asked++ }
	f.Recall(map[string]Wish{"a|tesla-a": {16, []int{8, 6}}, "gone|1": {16, []int{6}}})
	f.live(6*3600, constant(5))
	if asked < 6 || asked > 10 || len(f.wishes) != 1 {
		t.Error(asked, f.wishes)
	}
	car.charging = ""
	f.live(2*3600, constant(5))
	if car.amps != 16 || len(f.wishes) != 0 {
		t.Error(car.limits, f.wishes)
	}
}

func TestAManualChangeReplacesTheAmpsToReturnTo(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addCar("a", 6, nil)
	f.Recall(map[string]Wish{"a|tesla-a": {16, []int{6}}})
	if kept, err := f.SetManualAmps(f.vehicle("a"), 12); !kept || err != nil || len(f.wishes) != 0 {
		t.Error(kept, err, f.wishes)
	}
}
