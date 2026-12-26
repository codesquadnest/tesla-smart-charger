// Package telemetry caches what each car last reported, so that a request never waits for Tesla.
package telemetry

import (
	"net/http"
	"sync"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
)

const (
	ttlOnline  = 30 * time.Second
	ttlOffline = 5 * time.Minute
)

// Status is a vehicle's settings and live state. The live values are passed on as Tesla sent
// them and are null when unknown.
type Status struct {
	ID                   string   `json:"id"`
	Name                 string   `json:"name"`
	VIN                  string   `json:"vin"`
	TeslaVehicleID       string   `json:"teslaVehicleId"`
	TeslaHTTPProxy       string   `json:"teslaHttpProxy"`
	ChargerMaxAmps       float64  `json:"chargerMaxAmps"`
	ChargerMinAmps       float64  `json:"chargerMinAmps"`
	Priority             int      `json:"priority"`
	Enabled              bool     `json:"enabled"`
	Online               bool     `json:"online"`
	ChargingState        any      `json:"chargingState"`
	ChargerActualCurrent any      `json:"chargerActualCurrent"`
	BatteryLevel         any      `json:"batteryLevel"`
	ChargeLimitSoc       any      `json:"chargeLimitSoc"`
	ChargeCurrentRequest any      `json:"chargeCurrentRequest"`
	MinutesToFullCharge  any      `json:"minutesToFullCharge"`
	ChargePortOpen       any      `json:"chargePortOpen"`
	ClimateOn            any      `json:"climateOn"`
	Pending              bool     `json:"pending"`
	TelemetryAgeSecs     *float64 `json:"telemetryAgeSecs"`
	Refreshing           bool     `json:"refreshing"`
}

func baseStatus(vehicle settings.Vehicle) Status {
	return Status{
		ID: vehicle.ID, Name: vehicle.Name, VIN: vehicle.VIN, TeslaVehicleID: vehicle.TeslaVehicleID,
		TeslaHTTPProxy: vehicle.TeslaHTTPProxy, ChargerMaxAmps: vehicle.ChargerMaxAmps,
		ChargerMinAmps: vehicle.ChargerMinAmps, Priority: vehicle.Priority, Enabled: vehicle.Enabled,
	}
}

type entry struct {
	at     time.Time
	status Status
}

// Cache holds the telemetry by vehicle id. Invalidate moves a vehicle's generation, and a
// refresh that started under an earlier one is discarded: its data predates the command that
// prompted the invalidation, and would otherwise be served as fresh.
type Cache struct {
	Fetch func(settings.Vehicle) (tesla.Data, error)
	Now   func() time.Time
	Start func(func())
	Log   *logging.Logger

	mu          sync.Mutex
	entries     map[string]entry
	generations map[string]int
	refreshing  map[string]bool
}

func NewCache(fetch func(settings.Vehicle) (tesla.Data, error), log *logging.Logger) *Cache {
	return &Cache{
		Fetch: fetch, Now: time.Now, Start: func(run func()) { go run() }, Log: log,
		entries: map[string]entry{}, generations: map[string]int{}, refreshing: map[string]bool{},
	}
}

// Invalidate drops a vehicle's telemetry, including what a refresh in flight will bring.
func (c *Cache) Invalidate(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, id)
	c.generations[id]++
}

// Refresh starts a background fetch unless one is in flight; it reports whether it did.
func (c *Cache) Refresh(vehicle settings.Vehicle) bool {
	c.mu.Lock()
	if c.refreshing[vehicle.ID] {
		c.mu.Unlock()
		return false
	}
	c.refreshing[vehicle.ID] = true
	generation := c.generations[vehicle.ID]
	c.mu.Unlock()
	c.Start(func() { c.refresh(vehicle, generation) })
	return true
}

func (c *Cache) fetch(vehicle settings.Vehicle) (status Status) {
	status = baseStatus(vehicle)
	defer func() {
		if cause := recover(); cause != nil {
			c.Log.Errorf("Live telemetry fetch failed for vehicle %s: %v", vehicle.ID, cause)
		}
	}()
	data, err := c.Fetch(vehicle)
	if err != nil {
		if tesla.Status(err) == http.StatusRequestTimeout {
			c.Log.Debugf("Vehicle %s is asleep; skipping telemetry update.", vehicle.ID)
		} else {
			c.Log.Errorf("Live telemetry fetch failed for vehicle %s: %v", vehicle.ID, err)
		}
		return status
	}
	status.Online = data.State == "online"
	status.ChargingState = data.Charge["charging_state"]
	status.ChargerActualCurrent = data.Charge["charger_actual_current"]
	status.BatteryLevel = data.Charge["battery_level"]
	status.ChargeLimitSoc = data.Charge["charge_limit_soc"]
	status.ChargeCurrentRequest = data.Charge["charge_current_request"]
	status.MinutesToFullCharge = data.Charge["minutes_to_full_charge"]
	status.ChargePortOpen = data.Charge["charge_port_door_open"]
	status.ClimateOn = data.Climate["is_climate_on"]
	return status
}

func (c *Cache) refresh(vehicle settings.Vehicle, generation int) {
	status := c.fetch(vehicle)
	c.mu.Lock()
	superseded := c.generations[vehicle.ID] != generation
	if !superseded {
		c.entries[vehicle.ID] = entry{at: c.Now(), status: status}
	}
	delete(c.refreshing, vehicle.ID)
	c.mu.Unlock()
	if superseded {
		c.Log.Debugf("Discarding superseded telemetry for vehicle %s; refetching.", vehicle.ID)
		c.Refresh(vehicle)
	}
}

// Age returns how long ago the telemetry was fetched, nil if it is not cached.
func (c *Cache) Age(id string) *float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.age(id)
}

func (c *Cache) age(id string) *float64 {
	cached, ok := c.entries[id]
	if !ok {
		return nil
	}
	seconds := c.Now().Sub(cached.at).Seconds()
	return &seconds
}

// Get returns the best telemetry known now, and starts a refresh when it is missing or old.
// During an overload session an offline car is also asked again after the shorter time, so
// that the dashboard follows the changing amps.
func (c *Cache) Get(vehicle settings.Vehicle, overloadActive bool) Status {
	if !vehicle.Enabled || vehicle.TeslaVehicleID == "" {
		return baseStatus(vehicle)
	}
	c.mu.Lock()
	cached, known := c.entries[vehicle.ID]
	c.mu.Unlock()
	ttl := ttlOffline
	if cached.status.Online || overloadActive {
		ttl = ttlOnline
	}
	if !known || c.Now().Sub(cached.at) >= ttl {
		c.Refresh(vehicle)
	}
	status := cached.status
	if !known {
		status = baseStatus(vehicle)
		status.Pending = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	status.TelemetryAgeSecs = c.age(vehicle.ID)
	status.Refreshing = c.refreshing[vehicle.ID]
	return status
}
