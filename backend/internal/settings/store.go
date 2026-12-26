package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/jsonx"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

// ErrDuplicateVIN is returned when a vehicle to be added has the VIN of an existing one.
var ErrDuplicateVIN = Problem("A vehicle with this VIN already exists. Edit that one, or remove it first.")

// signInFields belong to one Tesla sign-in: tokens only work with the client ID, proxy and
// region they were issued for.
var signInFields = []string{
	"teslaAccessToken", "teslaRefreshToken", "teslaClientId", "teslaHttpProxy", "region",
}

// Store keeps the settings in memory and in config/system.json and config/vehicles.json.
// Readers see a change only once it is on disk.
type Store struct {
	systemFile   string
	vehiclesFile string
	log          *logging.Logger
	files        fileOps

	writing sync.Mutex

	mu       sync.RWMutex
	system   System
	vehicles []Vehicle
	rejected map[string]any
}

// Open loads the settings in dir, or migrates the flat legacyFile of version 1 when dir has
// none yet.
func Open(dir, legacyFile string, log *logging.Logger) (*Store, error) {
	s := &Store{
		systemFile:   filepath.Join(dir, "system.json"),
		vehiclesFile: filepath.Join(dir, "vehicles.json"),
		log:          log,
		files:        defaultFileOps(),
		system:       DefaultSystem(),
	}
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return nil, err
	}
	if exists(legacyFile) && !exists(s.systemFile) {
		log.Infof("Legacy config.json detected — migrating to new format.")
		return s, s.migrate(legacyFile)
	}
	s.loadSystem()
	s.loadVehicles()
	return s, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func readJSON(path string) (any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return jsonx.Decode(data)
}

func (s *Store) loadSystem() {
	raw, err := readJSON(s.systemFile)
	if errors.Is(err, fs.ErrNotExist) {
		s.log.Infof("system.json not found — using defaults.")
		return
	}
	data, ok := raw.(map[string]any)
	if err == nil && !ok {
		err = errors.New("not a JSON object")
	}
	if err != nil {
		s.log.Errorf("Failed to load system.json: %v", err)
		return
	}
	s.system.OverloadAuth = s.loadOverloadAuth(data)
	delete(data, "overloadAuth")
	s.rejected = s.setAsideInvalid(data)
	system, err := parseSystem(s.system, data)
	if err != nil {
		s.log.Errorf("Failed to load system.json: %v", err)
		return
	}
	s.system = system
}

func parseSystem(base System, data map[string]any) (System, error) {
	values, errs := systemModel.Validate(data)
	if errs != nil {
		return base, errs
	}
	if raw, present := data["corsOrigins"]; present {
		origins, err := parseStrings(raw)
		if err != nil {
			return base, err
		}
		values["corsOrigins"] = origins
	}
	return base.With(values)
}

// loadOverloadAuth makes invalid token settings refuse every call instead of allowing it.
func (s *Store) loadOverloadAuth(data map[string]any) OverloadAuth {
	var auth OverloadAuth
	raw, present := data["overloadAuth"]
	if !present {
		return auth
	}
	values, errs := overloadAuthModel.Validate(raw)
	if errs != nil || validate.Merge(&auth, values) != nil {
		s.log.Errorf("Invalid overloadAuth in system.json — /overload refuses all calls.")
		return OverloadAuth{Enabled: true}
	}
	return auth
}

// setAsideInvalid removes malformed metering fields. Without this, a typo in a display-only
// source would drop the overload limits back to their defaults.
func (s *Store) setAsideInvalid(data map[string]any) map[string]any {
	rejected := map[string]any{}
	reject := func(field string, err error) {
		s.log.Errorf("Ignoring invalid %s in system.json: %v", field, err)
		rejected[field] = data[field]
		delete(data, field)
	}
	for _, field := range SourceFields {
		if raw, present := data[field.Name]; present {
			if _, errs := SourceModel.Validate(raw); errs != nil {
				reject(field.Name, errs)
			}
		}
	}
	if raw, present := data["energyMonitorChannels"]; present {
		numbers, errs := validate.Integers(raw)
		if errs != nil {
			reject("energyMonitorChannels", errs)
		} else if err := ValidateChannels(toInts(numbers), "Main meter"); err != nil {
			reject("energyMonitorChannels", err)
		}
	}
	return rejected
}

func toInts(numbers []int64) []int {
	ints := make([]int, len(numbers))
	for i, number := range numbers {
		ints[i] = int(number)
	}
	return ints
}

func (s *Store) loadVehicles() {
	raw, err := readJSON(s.vehiclesFile)
	if errors.Is(err, fs.ErrNotExist) {
		s.log.Infof("vehicles.json not found — starting with empty vehicle list.")
		return
	}
	list, ok := raw.([]any)
	if err == nil && !ok {
		err = errors.New("not a JSON list")
	}
	if err != nil {
		s.log.Errorf("Failed to load vehicles.json: %v", err)
		return
	}
	vehicles := make([]Vehicle, len(list))
	for i, item := range list {
		vehicles[i] = NewVehicle()
		values, errs := VehicleModel.Validate(item, i)
		if errs != nil {
			s.log.Errorf("Failed to load vehicles.json: %v", errs)
			return
		}
		if err := validate.Merge(&vehicles[i], values); err != nil {
			s.log.Errorf("Failed to load vehicles.json: %v", err)
			return
		}
	}
	s.vehicles = vehicles
}

func (s *Store) migrate(legacyFile string) error {
	raw, err := readJSON(legacyFile)
	old, ok := raw.(map[string]any)
	if err == nil && !ok {
		err = errors.New("not a JSON object")
	}
	if err != nil {
		s.log.Errorf("Migration failed — could not read config.json: %v", err)
		return nil
	}
	number := func(key string, target *float64) {
		if value, ok := jsonx.LooseNumber(old[key]); ok {
			*target = value
		}
	}
	whole := func(key string, target *int) {
		if value, ok := jsonx.LooseNumber(old[key]); ok {
			*target = int(value)
		}
	}
	text := func(key string, target *string) {
		if value := old[key]; value != nil {
			*target = fmt.Sprint(value)
		}
	}
	system := &s.system
	number("homeMaxAmps", &system.HomeMaxAmps)
	text("energyMonitorIp", &system.EnergyMonitorIP)
	text("energyMonitorType", &system.EnergyMonitorType)
	whole("sleepTimeSecs", &system.SleepTimeSecs)
	number("downStepPercentage", &system.DownStepPercentage)
	number("upStepPercentage", &system.UpStepPercentage)
	text("hostIp", &system.HostIP)
	whole("apiPort", &system.APIPort)
	system.Configured = true

	vehicle := NewVehicle()
	vehicle.Name = "My Tesla"
	text("teslaVehicleId", &vehicle.TeslaVehicleID)
	text("teslaAccessToken", &vehicle.TeslaAccessToken)
	text("teslaRefreshToken", &vehicle.TeslaRefreshToken)
	text("teslaHttpProxy", &vehicle.TeslaHTTPProxy)
	text("teslaClientId", &vehicle.TeslaClientID)
	number("chargerMaxAmps", &vehicle.ChargerMaxAmps)
	number("chargerMinAmps", &vehicle.ChargerMinAmps)
	s.vehicles = []Vehicle{vehicle}

	if err := s.save(s.vehiclesFile, s.vehicles); err != nil {
		return err
	}
	if err := s.writeSystem(s.system, nil); err != nil {
		return err
	}
	s.log.Infof("Migration complete. New config files written to %s/", filepath.Dir(s.systemFile))
	return nil
}

// System returns a copy of the current settings.
func (s *Store) System() System {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.system.Clone()
}

// Vehicles returns a copy of the current vehicle list, never nil.
func (s *Store) Vehicles() []Vehicle {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Vehicle{}, s.vehicles...)
}

func (s *Store) Vehicle(id string) (Vehicle, bool) {
	for _, vehicle := range s.Vehicles() {
		if vehicle.ID == id {
			return vehicle, true
		}
	}
	return Vehicle{}, false
}

// Warnings returns a message for each system.json field that had to be ignored.
func (s *Store) Warnings() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	warnings := []string{}
	for _, field := range []string{"solarSource", "batterySource", "energyMonitorChannels"} {
		if _, rejected := s.rejected[field]; rejected {
			warnings = append(warnings, loadWarnings[field])
		}
	}
	return warnings
}

// storedSystem puts back the rejected values, so that an unrelated save does not turn a
// fallback into the configured value.
type storedSystem struct {
	System
	EnergyMonitorChannels any `json:"energyMonitorChannels"`
	SolarSource           any `json:"solarSource"`
	BatterySource         any `json:"batterySource"`
}

func (s *Store) writeSystem(system System, rejected map[string]any) error {
	stored := storedSystem{system, system.EnergyMonitorChannels, system.SolarSource, system.BatterySource}
	for field, target := range map[string]*any{
		"energyMonitorChannels": &stored.EnergyMonitorChannels,
		"solarSource":           &stored.SolarSource,
		"batterySource":         &stored.BatterySource,
	} {
		if original, kept := rejected[field]; kept {
			*target = original
		}
	}
	return s.save(s.systemFile, stored)
}

// UpdateSystem applies validated values, saves them and returns the new settings.
func (s *Store) UpdateSystem(values map[string]any) (System, error) {
	s.writing.Lock()
	defer s.writing.Unlock()
	next, err := s.System().With(values)
	if err != nil {
		return System{}, err
	}
	rejected := maps.Clone(s.rejected)
	for field := range values {
		delete(rejected, field)
	}
	if err := s.writeSystem(next, rejected); err != nil {
		return System{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.system, s.rejected = next, rejected
	return next.Clone(), nil
}

func (s *Store) setVehicles(vehicles []Vehicle) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vehicles = vehicles
}

func (s *Store) commitVehicles(vehicles []Vehicle) error {
	if err := s.save(s.vehiclesFile, vehicles); err != nil {
		return err
	}
	s.setVehicles(vehicles)
	return nil
}

func (s *Store) AddVehicle(vehicle Vehicle) error {
	s.writing.Lock()
	defer s.writing.Unlock()
	return s.commitVehicles(append(s.Vehicles(), vehicle))
}

// AddOrUpdateVehicle adds a vehicle made of the given values and reports whether it is new.
// Its VIN must be new unless updateExisting is set, which makes repeating a request safe:
// then only the given values change, and the Tesla sign-in only as a whole.
func (s *Store) AddOrUpdateVehicle(values map[string]any, updateExisting bool) (Vehicle, bool, error) {
	vehicle := NewVehicle()
	if err := validate.Merge(&vehicle, values); err != nil {
		return Vehicle{}, false, err
	}
	vehicle.VIN = normaliseVIN(vehicle.VIN)
	s.writing.Lock()
	defer s.writing.Unlock()
	vehicles := s.Vehicles()
	index := slices.IndexFunc(vehicles, func(v Vehicle) bool {
		return vehicle.VIN != "" && normaliseVIN(v.VIN) == vehicle.VIN
	})
	if index < 0 {
		return vehicle, true, s.commitVehicles(append(vehicles, vehicle))
	}
	if !updateExisting {
		return Vehicle{}, false, ErrDuplicateVIN
	}
	updates := maps.Clone(values)
	updates["vin"] = vehicle.VIN
	delete(updates, "id")
	if vehicle.TeslaAccessToken == "" || vehicle.TeslaRefreshToken == "" {
		for _, field := range signInFields {
			delete(updates, field)
		}
	}
	if err := validate.Merge(&vehicles[index], updates); err != nil {
		return Vehicle{}, false, err
	}
	return vehicles[index], false, s.commitVehicles(vehicles)
}

// UpdateVehicle applies validated values; the result is false when the vehicle is unknown.
func (s *Store) UpdateVehicle(id string, values map[string]any) (Vehicle, bool, error) {
	s.writing.Lock()
	defer s.writing.Unlock()
	vehicles := s.Vehicles()
	index := slices.IndexFunc(vehicles, func(v Vehicle) bool { return v.ID == id })
	if index < 0 {
		return Vehicle{}, false, nil
	}
	if err := validate.Merge(&vehicles[index], values); err != nil {
		return Vehicle{}, true, err
	}
	return vehicles[index], true, s.commitVehicles(vehicles)
}

func (s *Store) RemoveVehicle(id string) (bool, error) {
	s.writing.Lock()
	defer s.writing.Unlock()
	before := s.Vehicles()
	remaining := slices.DeleteFunc(slices.Clone(before), func(v Vehicle) bool { return v.ID == id })
	if len(remaining) == len(before) {
		return false, nil
	}
	return true, s.commitVehicles(remaining)
}

// UpdateVehicleTokens stores the tokens obtained by refreshing refreshed. It changes nothing
// and returns false if the vehicle was removed or signed in again meanwhile. If the save
// fails the tokens are still used from memory, because the old ones may be spent.
func (s *Store) UpdateVehicleTokens(refreshed Vehicle, access, refresh string) (bool, error) {
	s.writing.Lock()
	defer s.writing.Unlock()
	vehicles := s.Vehicles()
	index := slices.IndexFunc(vehicles, func(v Vehicle) bool {
		return v.ID == refreshed.ID && v.TeslaRefreshToken == refreshed.TeslaRefreshToken &&
			v.TeslaClientID == refreshed.TeslaClientID
	})
	if index < 0 {
		return false, nil
	}
	vehicles[index].TeslaAccessToken = access
	vehicles[index].TeslaRefreshToken = refresh
	err := s.commitVehicles(vehicles)
	if err != nil {
		s.setVehicles(vehicles)
	}
	return true, err
}
