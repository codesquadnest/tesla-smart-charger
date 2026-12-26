package settings

import (
	"encoding/json"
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
	// rejectedVehicles are entries of vehicles.json that could not be read. They are saved
	// again as they are.
	rejectedVehicles []any
	// damaged has the files that could not be read at all. They are never overwritten, because
	// they may hold the only copy of the login or of the Tesla tokens.
	damaged map[string]bool
}

// Open loads the settings in dir, or migrates the flat legacyFile of version 1 when dir has
// none yet.
func Open(dir, legacyFile string, log *logging.Logger) (*Store, error) {
	dir = filepath.Clean(dir)
	s := &Store{
		systemFile:   filepath.Join(dir, "system.json"),
		vehiclesFile: filepath.Join(dir, "vehicles.json"),
		log:          log,
		files:        defaultFileOps(),
		system:       DefaultSystem(),
		damaged:      map[string]bool{},
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s.makePrivate(s.systemFile)
	s.makePrivate(s.vehiclesFile)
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

// readFile returns nil when there is no such file. Any other failure marks it as damaged.
func (s *Store) readFile(path string) any {
	data, err := readJSON(path)
	if errors.Is(err, fs.ErrNotExist) {
		s.log.Infof("%s not found — using defaults.", filepath.Base(path))
		return nil
	}
	if err != nil {
		s.markDamaged(path, err)
		return nil
	}
	return data
}

func (s *Store) markDamaged(path string, err error) {
	s.log.Errorf("Failed to load %s: %v. It will not be changed.", filepath.Base(path), err)
	s.damaged[path] = true
}

// loadSystem ignores the fields that are invalid, one by one, so that a mistake in one never
// resets the limits or turns off the login.
func (s *Store) loadSystem() {
	raw := s.readFile(s.systemFile)
	data, ok := raw.(map[string]any)
	if raw != nil && !ok {
		s.markDamaged(s.systemFile, errors.New("not a JSON object"))
	}
	s.rejected = map[string]any{}
	for _, field := range systemModel {
		s.loadField(data, field.Name, func(raw any) (any, error) {
			values, errs := validate.Model{field}.Validate(map[string]any{field.Name: raw})
			if errs != nil {
				return nil, errs
			}
			if field.Name == "energyMonitorChannels" {
				if err := ValidateChannels(toInts(values[field.Name].([]int64)), "Main meter"); err != nil {
					return nil, err
				}
			}
			return values[field.Name], nil
		})
	}
	s.loadField(data, "corsOrigins", func(raw any) (any, error) { return parseStrings(raw) })
	// These fail closed: nobody gets in until the file is corrected.
	if s.AuthUnreadable() {
		s.system.Auth = Auth{Enabled: true}
	}
	if _, invalid := s.rejected["overloadAuth"]; invalid || s.damaged[s.systemFile] {
		s.system.OverloadAuth = OverloadAuth{Enabled: true}
	}
	if _, invalid := s.rejected["corsOrigins"]; invalid {
		s.system.CORSOrigins = []string{}
	}
}

func (s *Store) loadField(data map[string]any, name string, parse func(any) (any, error)) {
	raw, present := data[name]
	if !present {
		return
	}
	value, err := parse(raw)
	if err == nil {
		var next System
		if next, err = s.system.With(map[string]any{name: value}); err == nil {
			s.system = next
			return
		}
	}
	s.log.Errorf("Ignoring invalid %s in system.json: %v", name, err)
	s.rejected[name] = raw
}

// AuthUnreadable reports that there may be a login that could not be read. Then nobody may
// set up a new one.
func (s *Store) AuthUnreadable() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, rejected := s.rejected["auth"]
	return rejected || s.damaged[s.systemFile]
}

func toInts(numbers []int64) []int {
	ints := make([]int, len(numbers))
	for i, number := range numbers {
		ints[i] = int(number)
	}
	return ints
}

func (s *Store) loadVehicles() {
	raw := s.readFile(s.vehiclesFile)
	list, ok := raw.([]any)
	if raw != nil && !ok {
		s.markDamaged(s.vehiclesFile, errors.New("not a JSON list"))
	}
	for i, item := range list {
		vehicle := NewVehicle()
		var err error
		if values, errs := VehicleModel.Validate(item, i); errs != nil {
			err = errs
		} else {
			err = validate.Merge(&vehicle, values)
		}
		if err != nil {
			s.log.Errorf("Ignoring an invalid vehicle in vehicles.json: %v", err)
			s.rejectedVehicles = append(s.rejectedVehicles, item)
			continue
		}
		s.vehicles = append(s.vehicles, vehicle)
	}
}

// isPlaceholder recognises the example config.json that is part of the repository.
func isPlaceholder(old map[string]any) bool {
	return old["teslaAccessToken"] == "12345" && old["teslaRefreshToken"] == "12345"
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
	if isPlaceholder(old) {
		s.log.Infof("config.json only has example values — using defaults.")
		s.loadVehicles()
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
	if exists(s.vehiclesFile) {
		s.loadVehicles()
	} else if err := s.commitVehicles([]Vehicle{vehicle}); err != nil {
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

// Warnings returns a message for everything in the files that had to be ignored.
func (s *Store) Warnings() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	warnings := []string{}
	for _, path := range []string{s.systemFile, s.vehiclesFile} {
		if s.damaged[path] {
			warnings = append(warnings, damagedFile(path).Error())
		}
	}
	names := []string{"solarSource", "batterySource", "energyMonitorChannels"}
	for _, name := range slices.Sorted(maps.Keys(s.rejected)) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		if _, rejected := s.rejected[name]; !rejected {
			continue
		}
		warning, known := loadWarnings[name]
		if !known {
			warning = fmt.Sprintf("The value of %s in system.json is invalid, so the default is used. "+
				"Set it again and save.", name)
		}
		warnings = append(warnings, warning)
	}
	if count := len(s.rejectedVehicles); count > 0 {
		warnings = append(warnings, fmt.Sprintf("%d vehicle(s) in vehicles.json are invalid and are ignored. "+
			"Correct the file and restart the app.", count))
	}
	return warnings
}

func damagedFile(path string) error {
	return Problemf("%s cannot be read, so its settings are not in use and nothing can be saved to it. "+
		"Correct or remove the file and restart the app.", filepath.Base(path))
}

// writeSystem puts back the rejected values, so that an unrelated save does not turn a
// fallback into the configured value.
func (s *Store) writeSystem(system System, rejected map[string]any) error {
	if len(rejected) == 0 {
		return s.save(s.systemFile, system)
	}
	content, err := jsonx.Marshal(system, "")
	if err != nil {
		return err
	}
	stored := map[string]any{}
	if err := json.Unmarshal(content, &stored); err != nil {
		return err
	}
	maps.Copy(stored, rejected)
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
	stored := make([]any, 0, len(vehicles)+len(s.rejectedVehicles))
	for _, vehicle := range vehicles {
		stored = append(stored, vehicle)
	}
	if err := s.save(s.vehiclesFile, append(stored, s.rejectedVehicles...)); err != nil {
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
