// Package overload lowers the charging amps while the home exceeds its limit, and raises them
// again afterwards.
package overload

import (
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
)

// Refused explains why a manual change of the amps was not even tried.
type Refused string

func (r Refused) Error() string { return string(r) }

type Car interface {
	Data() (tesla.Data, error)
	SetAmpLimit(amps int) error
	SetChargingAmps(amps int) error
}

type Settings interface {
	System() settings.System
	Vehicles() []settings.Vehicle
}

// Handler runs at most one session at a time. Sleep returns false when the app is stopping.
type Handler struct {
	Settings    Settings
	Car         func(settings.Vehicle) Car
	Invalidate  func(vehicleID string)
	Consumption func(meter.Main) (meter.Consumption, error)
	Save        func(start, end time.Time, vehicleID string) error
	Sleep       func(time.Duration) bool
	Now         func() time.Time
	Start       func(func())
	Log         *logging.Logger
	// Remember, when set, stores the amps to return to.
	Remember func(map[string]Wish) error

	mu         sync.Mutex
	active     bool
	triggering bool
	manual     map[string]bool
	// By settings.Vehicle.Target: the amps the session applied, those a person asked for
	// through this app since it began, and the amps to return to.
	applied map[string]int
	asked   map[string]float64
	wishes  map[string]Wish

	restoreAt   time.Time
	restoreWait time.Duration
	storing     sync.Mutex
}

func (h *Handler) Active() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.active
}

func (h *Handler) setActive(active bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.active = active
}

func (h *Handler) beginTrigger() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active || h.triggering {
		return false
	}
	h.triggering = true
	h.asked = map[string]float64{}
	h.applied = map[string]int{}
	return true
}

func (h *Handler) endTrigger(started bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.triggering = false
	if !started {
		h.active = false
	}
}

// takeControl records what the session is about to do to a car, before the command is sent.
// A manual change that finishes earlier is overridden by that command; one that finishes
// later finds the applied amps here and lowers them again itself. The result is less than
// applied when a manual change that just finished asked for less.
func (h *Handler) takeControl(vehicle settings.Vehicle, data tesla.Data, applied int) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.active = true
	h.observe(vehicle, data)
	target := vehicle.Target()
	if asked, changed := h.asked[target]; changed {
		applied = min(applied, int(asked))
	}
	h.applied[target] = applied
	return applied
}

func (h *Handler) beginManual(vehicle settings.Vehicle) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active {
		return Refused("An overload session is controlling the charging amps; try again once it ends")
	}
	if h.manual[vehicle.ID] {
		return Refused("Another charging amps change is in progress for this vehicle")
	}
	if h.manual == nil {
		h.manual = map[string]bool{}
	}
	h.manual[vehicle.ID] = true
	// Whatever is found here afterwards was applied while this change was in flight.
	delete(h.applied, vehicle.Target())
	return nil
}

func (h *Handler) finishManual(target string, amps int) (applied int, throttled bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	applied, throttled = h.applied[target]
	wish := Wish{Amps: float64(amps), Sent: h.wishes[target].Sent}
	switch {
	case h.active || h.triggering:
		h.asked[target] = float64(amps)
		h.setWish(target, wish)
	case throttled && amps > applied:
		h.setWish(target, wish)
	default:
		delete(h.wishes, target)
	}
	if throttled && amps < applied {
		h.applied[target] = amps
	}
	return applied, throttled
}

// SetManualAmps sets a car's amps for a person, giving way to overload sessions. A session
// never waits for a manual change in flight, so if one took control meanwhile the amps are
// lowered again here. The result is false if the session's value may have replaced amps.
func (h *Handler) SetManualAmps(vehicle settings.Vehicle, amps int) (bool, error) {
	if err := h.beginManual(vehicle); err != nil {
		return false, err
	}
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.manual, vehicle.ID)
	}()
	car := h.Car(vehicle)
	if err := car.SetChargingAmps(amps); err != nil {
		return false, err
	}
	applied, throttled := h.finishManual(vehicle.Target(), amps)
	h.remember()
	if !throttled || amps == applied {
		return true, nil
	}
	if amps > applied {
		if err := car.SetAmpLimit(applied); err != nil {
			h.Log.Errorf("Failed to lower amps again for %s: %v", vehicle.ID, err)
		}
	}
	return false, nil
}

// setAmps sends a session's command and reports whether the car took it.
func (h *Handler) setAmps(car Car, vehicle settings.Vehicle, amps int) bool {
	h.sending(vehicle.Target(), amps)
	if err := car.SetAmpLimit(amps); err != nil {
		h.Log.Errorf("Failed to set charge limit for %s: %v", vehicle.ID, err)
		return false
	}
	h.Invalidate(vehicle.ID)
	return true
}

// Trigger lowers every charging car at once and starts a supervised session. When it did not
// start one, the text says why.
func (h *Handler) Trigger() (started bool, message string) {
	if len(h.Settings.Vehicles()) == 0 {
		return false, "no vehicles configured"
	}
	if !h.beginTrigger() {
		return false, "overload handling session already active"
	}
	defer func() { h.endTrigger(started) }()
	if !h.throttleAll() {
		return false, "no charging vehicle could be throttled"
	}
	h.Start(h.run)
	return true, "overload handler session started"
}

// fraction guards against a percentage entered as 50, which would raise the amps.
func fraction(value, fallback float64) float64 {
	if value < 0 || value > 1 {
		return fallback
	}
	return value
}

func enabled(vehicles []settings.Vehicle) []settings.Vehicle {
	return slices.DeleteFunc(vehicles, func(v settings.Vehicle) bool { return !v.Enabled })
}

// inParallel runs do for every item at once, so that a car that does not answer never delays
// the others. A panic is passed on to the caller.
func inParallel[T any](items []T, do func(int, T)) {
	var all sync.WaitGroup
	causes := make([]any, len(items))
	for i, item := range items {
		all.Go(func() {
			defer func() { causes[i] = recover() }()
			do(i, item)
		})
	}
	all.Wait()
	for _, cause := range causes {
		if cause != nil {
			panic(cause)
		}
	}
}

func (h *Handler) throttleAll() bool {
	factor := fraction(h.Settings.System().DownStepPercentage, settings.DefaultSystem().DownStepPercentage)
	var throttled atomic.Bool
	inParallel(enabled(h.Settings.Vehicles()), func(_ int, vehicle settings.Vehicle) {
		car := h.Car(vehicle)
		data, err := car.Data()
		if err != nil {
			return
		}
		current, charging := data.Charging()
		if !charging {
			return
		}
		amps := max(int(vehicle.ChargerMinAmps), int(math.RoundToEven(current*factor)))
		set, reported := request(data)
		if !reported {
			set = current
		}
		if float64(amps) >= set {
			return
		}
		if h.setAmps(car, vehicle, h.takeControl(vehicle, data, amps)) {
			throttled.Store(true)
		}
	})
	return throttled.Load()
}
