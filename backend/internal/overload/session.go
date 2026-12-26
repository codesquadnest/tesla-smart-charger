package overload

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/jsonx"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
)

const (
	// maxIdleSteps ends a session in which no car could be lowered any more.
	maxIdleSteps = 5
	// atMaxNeeded is how many steps in a row the cars must be back at their amps.
	atMaxNeeded = 3
	// stableNeeded guards against taking a short dip for the end of the overload.
	stableNeeded = 3
	// stabilisationSteps leaves room to confirm a streak that starts near its end.
	stabilisationSteps = 10 + stableNeeded - 1
)

type chargingCar struct {
	Car
	vehicle settings.Vehicle
	amps    float64
}

type progress struct {
	idleSteps int
	rampUp    bool
	rampStart time.Time
	atMax     int
}

func (h *Handler) sleep(cfg settings.System) bool {
	return h.Sleep(time.Duration(max(cfg.SleepTimeSecs, 1)) * time.Second)
}

// amps returns the consumption of the home, or 0 when it cannot be read.
func (h *Handler) amps(cfg settings.System) float64 {
	read, err := h.Consumption(meter.MainOf(cfg))
	if err != nil {
		h.Log.Errorf("Error reading consumption: %v", err)
		return 0
	}
	if cfg.Voltage == 0 {
		h.Log.Errorf("Error reading consumption: the voltage is set to 0")
		return 0
	}
	return read.Watts / cfg.Voltage
}

// rethrottle lowers any car whose requested amps rose above what the session applied.
func (h *Handler) rethrottle() {
	for _, vehicle := range h.Settings.Vehicles() {
		h.mu.Lock()
		applied, throttled := h.applied[vehicle.Target()]
		h.mu.Unlock()
		if !throttled || !vehicle.Enabled {
			continue
		}
		car := h.Car(vehicle)
		data, err := car.Data()
		if err != nil {
			h.Log.Errorf("Failed to throttle %s again: %v", vehicle.ID, err)
			continue
		}
		requested, ok := jsonx.LooseNumber(data.Charge["charge_current_request"])
		if !ok {
			requested, ok = jsonx.LooseNumber(data.Charge["charger_actual_current"])
		}
		if !ok || requested <= float64(applied) {
			continue
		}
		h.Log.Warnf("Vehicle %s is back at %gA during an overload; lowering to %dA.",
			vehicle.ID, requested, applied)
		h.setAmps(car, vehicle, applied)
	}
}

// stabilise waits for the first reduction to show. It returns once enough readings in a row
// are within the limit, or when the time is up; the adjustment steps take over in both cases.
// It returns false when the app is stopping.
func (h *Handler) stabilise() bool {
	cfg := h.Settings.System()
	streak := 0
	for range stabilisationSteps {
		if !h.sleep(cfg) {
			return false
		}
		cfg = h.Settings.System()
		if h.amps(cfg) > cfg.HomeMaxAmps {
			streak = 0
			h.rethrottle()
			continue
		}
		streak++
		if streak >= stableNeeded {
			h.Log.Infof("Consumption within limits for %d consecutive reads — entering adjustment loop.", streak)
			return true
		}
	}
	h.Log.Infof("Overload still present after stabilisation wait.")
	return true
}

func (h *Handler) chargingCars() []chargingCar {
	var cars []chargingCar
	for _, vehicle := range h.Settings.Vehicles() {
		if !vehicle.Enabled {
			continue
		}
		car := h.Car(vehicle)
		data, err := car.Data()
		if err != nil {
			h.Log.Warnf("Could not fetch data for vehicle %s — skipping.", vehicle.ID)
			continue
		}
		amps, charging := data.Charging()
		if !charging {
			continue
		}
		cars = append(cars, chargingCar{Car: car, vehicle: vehicle, amps: amps})
		// A car that started charging after the trigger keeps its own request.
		h.mu.Lock()
		if _, known := h.intended[vehicle.Target()]; !known {
			h.intended[vehicle.Target()] = requestedAmps(data, vehicle)
		}
		h.mu.Unlock()
	}
	return cars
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
	changed := false
	for _, car := range cars {
		limit := int(math.Floor(car.amps - excess*(car.amps/total)))
		limit = max(int(car.vehicle.ChargerMinAmps), min(limit, int(car.vehicle.ChargerMaxAmps)))
		if limit != int(math.Floor(car.amps)) {
			changed = h.setAmps(car, car.vehicle, limit) || changed
		}
	}
	return changed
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
		if limit != int(math.Floor(car.amps)) && h.setAmps(car, car.vehicle, limit) {
			excess -= reduction
			changed = true
		}
	}
	return changed
}

// reduce takes one step down and reports whether the session is over.
func (h *Handler) reduce(cars []chargingCar, amps float64, cfg settings.System, p *progress) bool {
	p.rampUp = false
	p.atMax = 0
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
	if intended, known := h.intended[vehicle.Target()]; known {
		return min(intended, vehicle.ChargerMaxAmps)
	}
	return vehicle.ChargerMaxAmps
}

// raise takes one step up and reports whether the session is over.
func (h *Handler) raise(cars []chargingCar, amps float64, cfg settings.System, p *progress) bool {
	if !p.rampUp {
		p.rampUp = true
		p.rampStart = h.Now()
		p.atMax = 0
		h.Log.Infof("Consumption within limits (%.2fA ≤ %.2fA) — ramping up.", amps, cfg.HomeMaxAmps)
	}
	if h.Now().Sub(p.rampStart) > time.Duration(cfg.MaxSessionDuration)*time.Second {
		h.Log.Infof("Ramp-up phase max duration reached — ending session.")
		return true
	}
	allAtMax := true
	for _, car := range cars {
		ceiling := h.ceiling(car.vehicle)
		if car.amps < ceiling-1 {
			allAtMax = false
		}
		if car.amps >= ceiling {
			continue
		}
		step := cfg.UpStepPercentage * (car.vehicle.ChargerMaxAmps - car.vehicle.ChargerMinAmps)
		limit := max(int(car.vehicle.ChargerMinAmps), int(math.Floor(min(car.amps+step, ceiling))))
		if limit > int(math.Floor(car.amps)) && h.setAmps(car, car.vehicle, limit) {
			h.Log.Infof("Ramping up %s: %.0fA → %dA", cmp.Or(car.vehicle.Name, car.vehicle.ID), car.amps, limit)
		}
	}
	if !allAtMax {
		p.atMax = 0
		return false
	}
	p.atMax++
	h.Log.Infof("All vehicles at max amp — count %d/%d", p.atMax, atMaxNeeded)
	if p.atMax >= atMaxNeeded {
		h.Log.Infof("Overload resolved — ending session.")
		return true
	}
	return false
}

// run is one supervised session. It always stores the event and releases the session.
func (h *Handler) run() {
	h.setActive(true)
	start := h.Now()
	vehicleID := ""
	h.Log.Infof("Overload handler started. Supervised session begun.")
	defer func() {
		if cause := recover(); cause != nil {
			h.Log.Errorf("Unhandled error in overload handler: %v", cause)
		}
		if err := h.Save(start, h.Now(), vehicleID); err != nil {
			h.Log.Errorf("Error saving overload event: %v", err)
		}
		h.setActive(false)
		h.Log.Infof("Overload handler finished. Supervised session ended.")
	}()
	if err := meter.MainOf(h.Settings.System()).CheckType(); err != nil {
		h.Log.Errorf("%v", err)
		return
	}
	if !h.stabilise() {
		return
	}
	h.adjust(&vehicleID)
}

func (h *Handler) adjust(vehicleID *string) {
	var p progress
	start := h.Now()
	for {
		cfg := h.Settings.System()
		if elapsed := h.Now().Sub(start); elapsed > time.Duration(cfg.MaxSessionDuration)*time.Second {
			h.Log.Infof("Session max duration reached (%.0fs) — ending session.", elapsed.Seconds())
			return
		}
		cars := h.chargingCars()
		if cars == nil {
			h.Log.Infof("No vehicles actively charging — ending session.")
			return
		}
		*vehicleID = cars[0].vehicle.ID
		amps := h.amps(cfg)
		if amps == 0 {
			h.Log.Warnf("Consumption read returned 0 — ending session.")
			return
		}
		step := h.raise
		if amps > cfg.HomeMaxAmps {
			step = h.reduce
		}
		if step(cars, amps, cfg, &p) || !h.sleep(cfg) {
			return
		}
	}
}
