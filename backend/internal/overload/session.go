package overload

import (
	"cmp"
	"errors"
	"math"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/jsonx"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
)

const (
	// maxIdleSteps ends a session in which no car could be lowered any more.
	maxIdleSteps = 5
	// maxFailures ends a session after so many steps in a row without a usable reading.
	maxFailures = 5
	// atMaxNeeded is how many steps in a row the cars must be back at their amps.
	atMaxNeeded = 3
	// stableNeeded guards against taking a short dip for the end of the overload.
	stableNeeded = 3
	// overNeeded gives the first reduction time to show before more is taken away.
	overNeeded = 2
	// stabilisationSteps leaves room to confirm a streak that starts near its end.
	stabilisationSteps = 10 + stableNeeded - 1

	// margin is the room in amps that raising the cars leaves, so that they do not sit at the
	// very limit.
	margin = 1.0

	// restoreDelay lets the monitor confirm that the overload is over.
	restoreDelay     = time.Minute
	firstRestoreWait = 5 * time.Minute
	maxRestoreWait   = time.Hour
	longestWait      = 365 * 24 * time.Hour
)

type chargingCar struct {
	Car
	vehicle settings.Vehicle
	amps    float64
	// set is what the car was told to draw, or amps if it does not say.
	set      float64
	reported bool
}

type progress struct {
	idleSteps int
	rampUp    bool
	raised    bool
	// atMax counts, by target, the steps in a row that a car was back at its amps.
	atMax map[string]int
}

// seconds caps the setting, because a larger number would overflow into a negative time.
func seconds(count int) time.Duration {
	return time.Duration(min(count, int(longestWait/time.Second))) * time.Second
}

func (h *Handler) sleep(cfg settings.System) bool {
	return h.Sleep(seconds(max(cfg.SleepTimeSecs, 1)))
}

// amps returns the consumption of the home, and false when it cannot be read.
func (h *Handler) amps(cfg settings.System) (float64, bool) {
	read, err := h.Consumption(meter.MainOf(cfg))
	if err == nil && cfg.Voltage <= 0 {
		err = errors.New("the voltage is not set")
	}
	if err != nil {
		h.Log.Errorf("Error reading consumption: %v", err)
		return 0, false
	}
	return read.Watts / cfg.Voltage, true
}

// rethrottle lowers any car whose requested amps rose above what the session applied.
func (h *Handler) rethrottle() {
	inParallel(enabled(h.Settings.Vehicles()), func(_ int, vehicle settings.Vehicle) {
		h.mu.Lock()
		applied, throttled := h.applied[vehicle.Target()]
		h.mu.Unlock()
		if !throttled {
			return
		}
		car := h.Car(vehicle)
		data, err := car.Data()
		if err != nil {
			h.Log.Errorf("Failed to throttle %s again: %v", vehicle.ID, err)
			return
		}
		set, ok := request(data)
		if !ok {
			set, ok = jsonx.LooseNumber(data.Charge["charger_actual_current"])
		}
		if !ok || set <= float64(applied) {
			return
		}
		h.mu.Lock()
		h.observe(vehicle, data)
		h.mu.Unlock()
		h.Log.Warnf("Vehicle %s is back at %gA during an overload; lowering to %dA.", vehicle.ID, set, applied)
		h.setAmps(car, vehicle, applied)
	})
}

// stabilise waits for the first reduction to show. The adjustment steps take over once
// enough readings in a row agree, or when the time is up. It returns false when the app is
// stopping.
func (h *Handler) stabilise() bool {
	cfg := h.Settings.System()
	within, over := 0, 0
	for range stabilisationSteps {
		if !h.sleep(cfg) {
			return false
		}
		cfg = h.Settings.System()
		amps, ok := h.amps(cfg)
		if !ok {
			within = 0
			continue
		}
		if amps > cfg.HomeMaxAmps {
			within = 0
			over++
			h.rethrottle()
			if over >= overNeeded {
				h.Log.Infof("Overload still present after %d reads — reducing further.", over)
				return true
			}
			continue
		}
		over = 0
		within++
		if within >= stableNeeded {
			h.Log.Infof("Consumption within limits for %d consecutive reads — entering adjustment loop.", within)
			return true
		}
	}
	h.Log.Infof("Consumption did not settle during the stabilisation wait.")
	return true
}

// chargingCars also reports whether every car could be asked. A car that is asleep is not
// charging.
func (h *Handler) chargingCars() (cars []chargingCar, complete bool) {
	vehicles := enabled(h.Settings.Vehicles())
	found := make([]*chargingCar, len(vehicles))
	var failed atomic.Bool
	inParallel(vehicles, func(i int, vehicle settings.Vehicle) {
		car := h.Car(vehicle)
		data, err := car.Data()
		if err != nil {
			h.Log.Warnf("Could not fetch data for vehicle %s — skipping.", vehicle.ID)
			if tesla.Status(err) != http.StatusRequestTimeout {
				failed.Store(true)
			}
			return
		}
		amps, charging := data.Charging()
		if !charging {
			return
		}
		set, reported := request(data)
		if !reported {
			set = amps
		}
		found[i] = &chargingCar{Car: car, vehicle: vehicle, amps: amps, set: set, reported: reported}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.observe(vehicle, data)
	})
	for _, car := range found {
		if car != nil {
			cars = append(cars, *car)
		}
	}
	return cars, !failed.Load()
}

// reduceProportionally shares the excess among the cars by how much each is drawing.
func (h *Handler) reduceProportionally(cars []chargingCar, excess float64) bool {
	total := 0.0
	for _, car := range cars {
		total += car.amps
	}
	if excess <= 0 || total <= 0 {
		return false
	}
	var changed atomic.Bool
	inParallel(cars, func(_ int, car chargingCar) {
		limit := int(math.Floor(car.amps - excess*(car.amps/total)))
		limit = max(int(car.vehicle.ChargerMinAmps), min(limit, int(car.vehicle.ChargerMaxAmps)))
		if limit < int(math.Floor(car.amps)) && h.setAmps(car, car.vehicle, limit) {
			changed.Store(true)
		}
	})
	return changed.Load()
}

// reduceByPriority lowers one car after another, the highest priority number first.
func (h *Handler) reduceByPriority(cars []chargingCar, excess float64) bool {
	ordered := slices.Clone(cars)
	slices.SortStableFunc(ordered, func(a, b chargingCar) int {
		return cmp.Compare(b.vehicle.Priority, a.vehicle.Priority)
	})
	changed := false
	for _, car := range ordered {
		if excess <= 0 {
			break
		}
		reduction := min(car.amps-car.vehicle.ChargerMinAmps, excess)
		if reduction <= 0 {
			continue
		}
		limit := max(int(car.vehicle.ChargerMinAmps), int(math.Floor(car.amps-reduction)))
		if limit < int(math.Floor(car.amps)) && h.setAmps(car, car.vehicle, limit) {
			excess -= reduction
			changed = true
		}
	}
	return changed
}

// reduce takes one step down and reports whether the session is over.
func (h *Handler) reduce(cars []chargingCar, amps float64, cfg settings.System, p *progress) bool {
	p.rampUp = false
	p.atMax = nil
	if p.idleSteps >= maxIdleSteps {
		h.Log.Infof("No change for %d consecutive iterations — ending session.", p.idleSteps)
		return true
	}
	if !slices.ContainsFunc(cars, func(c chargingCar) bool { return c.amps > c.vehicle.ChargerMinAmps }) {
		h.Log.Infof("All vehicles at minimum charge limit — ending session.")
		return true
	}
	h.Log.Infof("Applying %s strategy | em=%.2fA | home_max=%.2fA | vehicles=%d",
		cfg.OverloadStrategy, amps, cfg.HomeMaxAmps, len(cars))
	strategy := h.reduceProportionally
	if cfg.OverloadStrategy == settings.StrategyPriority {
		strategy = h.reduceByPriority
	}
	if strategy(cars, amps-cfg.HomeMaxAmps) {
		p.idleSteps = 0
	} else {
		p.idleSteps++
	}
	return false
}

// ceiling is the most a car may be raised to: what its driver asked for, within the
// configured maximum.
func (h *Handler) ceiling(vehicle settings.Vehicle) float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if wish, known := h.wishes[vehicle.Target()]; known {
		return min(wish.Amps, vehicle.ChargerMaxAmps)
	}
	return vehicle.ChargerMaxAmps
}

// raise takes one step up and reports whether the session is over. The cars below their amps
// share the room that is left, so that raising them does not cause the next overload.
func (h *Handler) raise(cars []chargingCar, amps float64, cfg settings.System, p *progress) bool {
	if !p.rampUp {
		p.rampUp = true
		p.atMax = map[string]int{}
		h.Log.Infof("Consumption within limits (%.2fA ≤ %.2fA) — ramping up.", amps, cfg.HomeMaxAmps)
	}
	var below []chargingCar
	resolved := true
	for _, car := range cars {
		target, ceiling := car.vehicle.Target(), h.ceiling(car.vehicle)
		if car.set < math.Floor(ceiling) && (car.reported || car.set < ceiling-1) {
			p.atMax[target] = 0
			resolved = false
			below = append(below, car)
			continue
		}
		p.atMax[target]++
		if p.atMax[target] >= atMaxNeeded {
			h.restored(target)
		} else {
			resolved = false
		}
	}
	if resolved {
		h.Log.Infof("Overload resolved — ending session.")
		return true
	}
	var raised atomic.Bool
	factor := fraction(cfg.UpStepPercentage, settings.DefaultSystem().UpStepPercentage)
	inParallel(below, func(_ int, car chargingCar) {
		step := factor * (car.vehicle.ChargerMaxAmps - car.vehicle.ChargerMinAmps)
		share := (cfg.HomeMaxAmps - margin - amps) / float64(len(below))
		limit := int(math.Floor(min(car.set+step, car.amps+share, h.ceiling(car.vehicle))))
		if limit > int(math.Floor(car.set)) && h.setAmps(car, car.vehicle, limit) {
			h.Log.Infof("Ramping up %s: %.0fA → %dA", cmp.Or(car.vehicle.Name, car.vehicle.ID), car.set, limit)
			raised.Store(true)
		}
	})
	p.raised = p.raised || raised.Load()
	return false
}

// session keeps the amps under control while body runs, and always releases them.
func (h *Handler) session(name string, body func()) {
	h.setActive(true)
	h.Log.Infof("%s: session started.", name)
	defer func() {
		if cause := recover(); cause != nil {
			h.Log.Errorf("Unhandled error in overload handler: %v", cause)
		}
		h.settle()
		h.setActive(false)
		h.Log.Infof("%s: session ended.", name)
	}()
	body()
}

// run is one supervised session. It always stores the event.
func (h *Handler) run() {
	start := h.Now()
	vehicleID := ""
	h.session("Overload", func() {
		defer func() {
			if err := h.Save(start, h.Now(), vehicleID); err != nil {
				h.Log.Errorf("Error saving overload event: %v", err)
			}
		}()
		if err := meter.MainOf(h.Settings.System()).CheckType(); err != nil {
			h.Log.Errorf("%v", err)
			return
		}
		if h.stabilise() {
			h.adjust(&vehicleID)
		}
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.restoreWait = firstRestoreWait
	h.restoreAt = h.Now().Add(restoreDelay)
}

// adjust lowers and raises the cars until there is nothing left to do. It reports whether a
// car was raised.
func (h *Handler) adjust(vehicleID *string) bool {
	var p progress
	failures := 0
	start := h.Now()
	for {
		cfg := h.Settings.System()
		if elapsed := h.Now().Sub(start); elapsed > seconds(cfg.MaxSessionDuration) {
			h.Log.Infof("Session max duration reached (%.0fs) — ending session.", elapsed.Seconds())
			return p.raised
		}
		cars, complete := h.chargingCars()
		if cars == nil && complete {
			h.Log.Infof("No vehicles actively charging — ending session.")
			return p.raised
		}
		amps, ok := 0.0, false
		if cars != nil {
			*vehicleID = cars[0].vehicle.ID
			amps, ok = h.amps(cfg)
		}
		if ok {
			failures = 0
			step := h.raise
			if amps > cfg.HomeMaxAmps {
				step = h.reduce
			}
			if step(cars, amps, cfg, &p) {
				return p.raised
			}
		} else if failures++; failures >= maxFailures {
			h.Log.Warnf("The cars or the main meter could not be read %d times in a row — ending session.", failures)
			return p.raised
		}
		if !h.sleep(cfg) {
			return p.raised
		}
	}
}
