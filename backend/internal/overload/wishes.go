package overload

import (
	"maps"
	"slices"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/jsonx"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
)

// Wish is what a driver asked for, and every value this app sent to that car since. A request
// that is none of those was made by the driver. Without this, a car that a session left at
// low amps would seem to be set to them by its driver, and would never return.
type Wish struct {
	Amps float64 `json:"amps"`
	Sent []int   `json:"sent"`
}

// request returns the amps the car is set to, which it may not be drawing yet.
func request(data tesla.Data) (float64, bool) {
	return jsonx.LooseNumber(data.Charge["charge_current_request"])
}

// requestedAmps returns what the driver asked for in the vehicle app, else the configured
// maximum. charge_amps is the measured current, so it is only a fallback.
func requestedAmps(data tesla.Data, vehicle settings.Vehicle) float64 {
	if amps, ok := request(data); ok {
		return amps
	}
	if amps, ok := jsonx.LooseNumber(data.Charge["charge_amps"]); ok {
		return amps
	}
	return vehicle.ChargerMaxAmps
}

// observe updates the wish for a car from what it reports now. A manual change made through
// this app during the session is newer than the report, so it stays. The caller holds mu.
func (h *Handler) observe(vehicle settings.Vehicle, data tesla.Data) {
	target := vehicle.Target()
	if _, asked := h.asked[target]; asked {
		return
	}
	wish, known := h.wishes[target]
	if !known {
		h.setWish(target, Wish{Amps: requestedAmps(data, vehicle)})
		return
	}
	if amps, reported := request(data); reported && !slices.Contains(wish.Sent, int(amps)) {
		wish.Amps = amps
		h.setWish(target, wish)
	}
}

func (h *Handler) setWish(target string, wish Wish) {
	if h.wishes == nil {
		h.wishes = map[string]Wish{}
	}
	h.wishes[target] = wish
}

// sending notes a command before it leaves, because it may arrive even if it seems to fail.
func (h *Handler) sending(target string, amps int) {
	h.mu.Lock()
	wish, known := h.wishes[target]
	if known && !slices.Contains(wish.Sent, amps) {
		wish.Sent = append(slices.Clone(wish.Sent), amps)
		h.wishes[target] = wish
	}
	h.mu.Unlock()
	h.remember()
}

// restored forgets the commands to a car that is back at its amps.
func (h *Handler) restored(target string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if wish, known := h.wishes[target]; known {
		wish.Sent = nil
		h.wishes[target] = wish
	}
}

// remember stores the wishes, so that a restart does not leave a car at low amps.
func (h *Handler) remember() {
	if h.Remember == nil {
		return
	}
	h.storing.Lock()
	defer h.storing.Unlock()
	h.mu.Lock()
	pending := maps.Clone(h.wishes)
	h.mu.Unlock()
	maps.DeleteFunc(pending, func(_ string, wish Wish) bool { return len(wish.Sent) == 0 })
	if err := h.Remember(pending); err != nil {
		h.Log.Errorf("Could not store the amps to return to: %v", err)
	}
}

// Recall takes over the wishes that an earlier run of the app stored.
func (h *Handler) Recall(wishes map[string]Wish) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.wishes = wishes
}

// settle ends a session: only the wishes of cars that are still to be restored are kept.
func (h *Handler) settle() {
	h.mu.Lock()
	maps.DeleteFunc(h.wishes, func(_ string, wish Wish) bool { return len(wish.Sent) == 0 })
	h.mu.Unlock()
	h.remember()
}

// waiting reports whether a car in use is still to be restored, and forgets those that are
// not in the settings any more. The caller holds mu.
func (h *Handler) waiting() bool {
	enabled := map[string]bool{}
	for _, vehicle := range h.Settings.Vehicles() {
		enabled[vehicle.Target()] = vehicle.Enabled
	}
	found := false
	maps.DeleteFunc(h.wishes, func(target string, wish Wish) bool {
		_, exists := enabled[target]
		found = found || enabled[target] && len(wish.Sent) > 0
		return !exists
	})
	return found
}

// Restore starts to raise the cars that an earlier session left at low amps, when the home
// has room for it. A car that is not charging is asked less and less often, because asking
// can keep it awake.
func (h *Handler) Restore(headroom float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if headroom < 2*margin || len(h.wishes) == 0 || h.active || h.triggering ||
		h.Now().Before(h.restoreAt) || !h.waiting() {
		return
	}
	h.applied = map[string]int{}
	h.asked = map[string]float64{}
	h.active = true
	h.Start(h.restore)
}

func (h *Handler) restore() {
	raised := false
	h.session("Restoring the charging amps", func() { raised = h.adjust(new(string)) })
	h.mu.Lock()
	defer h.mu.Unlock()
	if raised {
		h.restoreWait = firstRestoreWait
	} else {
		h.restoreWait = min(2*max(h.restoreWait, firstRestoreWait), maxRestoreWait)
	}
	h.restoreAt = h.Now().Add(h.restoreWait)
}
