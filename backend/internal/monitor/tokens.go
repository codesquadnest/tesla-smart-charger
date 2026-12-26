package monitor

import (
	"context"
	"sync"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
)

const (
	refreshInterval = 3 * time.Hour
	refreshRetry    = 5 * time.Minute
)

// Tokens keeps the Tesla sign-in of every vehicle alive.
type Tokens struct {
	Settings *settings.Store
	Refresh  func(vehicle settings.Vehicle, region string) (access, refresh string, err error)
	Log      *logging.Logger

	mu   sync.Mutex
	last time.Time
	wake chan struct{}
}

func NewTokens(
	store *settings.Store, refresh func(settings.Vehicle, string) (string, string, error), log *logging.Logger,
) *Tokens {
	return &Tokens{Settings: store, Refresh: refresh, Log: log, wake: make(chan struct{}, 1)}
}

// Unauthorised brings the next refresh forward, because Tesla refused an access token. It does
// nothing right after a refresh, so that a sign-in that was withdrawn is not tried forever.
func (t *Tokens) Unauthorised() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.last.IsZero() && time.Since(t.last) < refreshRetry {
		return
	}
	t.last = time.Now()
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// RefreshAll reports whether every vehicle that can be refreshed was. Disabled ones are
// included, so that they are protected as soon as they are enabled again.
func (t *Tokens) RefreshAll() bool {
	defer func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.last = time.Now()
	}()
	region := t.Settings.System().Region
	allOK := true
	for _, vehicle := range t.Settings.Vehicles() {
		if vehicle.TeslaClientID == "" || vehicle.TeslaRefreshToken == "" {
			t.Log.Warnf("Vehicle %s (%s) has no Tesla client ID or refresh token — skipping.", vehicle.ID, vehicle.Name)
			continue
		}
		access, refresh, err := t.Refresh(vehicle, region)
		if err != nil {
			t.Log.Errorf("Token refresh FAILED for vehicle %s (%s): %v", vehicle.ID, vehicle.Name, err)
			allOK = allOK && !vehicle.Enabled
			continue
		}
		stored, err := t.Settings.UpdateVehicleTokens(vehicle, access, refresh)
		switch {
		case err != nil:
			t.Log.Errorf("Refreshed token of vehicle %s (%s) could not be saved: %v", vehicle.ID, vehicle.Name, err)
			allOK = false
		case !stored:
			t.Log.Infof("Discarded refreshed token for vehicle %s (%s): it was removed or signed in again meanwhile.",
				vehicle.ID, vehicle.Name)
		default:
			t.Log.Infof("Token refreshed for vehicle %s (%s).", vehicle.ID, vehicle.Name)
		}
	}
	return allOK
}

func (t *Tokens) Run(ctx context.Context) {
	EveryOr(ctx, t.wake, 0, t.Log, "Token refresh", func() time.Duration {
		if t.RefreshAll() {
			return refreshInterval
		}
		return refreshRetry
	})
}
