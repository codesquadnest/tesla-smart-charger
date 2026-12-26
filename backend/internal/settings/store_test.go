package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
)

type object = map[string]any

const car1 = "5YJTEST0000000001"

func quiet() *logging.Logger { return logging.New(true, &bytes.Buffer{}) }

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir, filepath.Join(dir, "no_legacy.json"), quiet())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) object {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data object
	if err := json.Unmarshal(content, &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func update(t *testing.T, s *Store, values object) {
	t.Helper()
	if _, err := s.UpdateSystem(values); err != nil {
		t.Fatal(err)
	}
}

func add(t *testing.T, s *Store, change func(*Vehicle)) Vehicle {
	t.Helper()
	vehicle := NewVehicle()
	change(&vehicle)
	if err := s.AddVehicle(vehicle); err != nil {
		t.Fatal(err)
	}
	return vehicle
}

func TestDefaults(t *testing.T) {
	t.Parallel()
	s := open(t, filepath.Join(t.TempDir(), "config"))
	cfg := s.System()
	if cfg.HomeMaxAmps != 30 || cfg.Voltage != 230 || cfg.Region != "eu" || cfg.Configured || len(s.Vehicles()) != 0 {
		t.Error(cfg)
	}
}

func TestExistingFilesAreRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "system.json"), `{"homeMaxAmps": 40.0, "voltage": 120.0, "region": "na",
		"energyMonitorIp": "192.168.1.10", "energyMonitorType": "shelly_em", "sleepTimeSecs": 60,
		"overloadStrategy": "priority", "hostIp": "192.168.1.1", "apiPort": 9000, "corsOrigins": ["https://a"],
		"auth": {"enabled": false, "username": "", "passwordHash": ""}, "configured": true}`)
	write(t, filepath.Join(dir, "vehicles.json"), `[{"id": "one", "name": "Model Y", "vin": "5YJYGDEE1MF000001",
		"teslaVehicleId": "111", "chargerMaxAmps": 32.0, "priority": 1, "enabled": true}]`)
	s := open(t, dir)
	cfg := s.System()
	if cfg.HomeMaxAmps != 40 || cfg.Voltage != 120 || cfg.Region != "na" || cfg.APIPort != 9000 ||
		cfg.OverloadStrategy != StrategyPriority || !cfg.Configured || cfg.CORSOrigins[0] != "https://a" ||
		cfg.DownStepPercentage != 0.5 {
		t.Error(cfg)
	}
	vehicles := s.Vehicles()
	if len(vehicles) != 1 || vehicles[0].ID != "one" || vehicles[0].ChargerMaxAmps != 32 || vehicles[0].ChargerMinAmps != 6 {
		t.Error(vehicles)
	}
}

func TestBrokenFilesLoadAsDefaults(t *testing.T) {
	t.Parallel()
	for _, content := range []string{`{}`, `{"homeMaxAmps": "a lot"}`, `{"corsOrigins": ["*"], "voltage": []}`} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "system.json"), content)
		if cfg := open(t, dir).System(); !reflect.DeepEqual(cfg, DefaultSystem()) {
			t.Errorf("%s: %+v", content, cfg)
		}
	}
	for _, content := range []string{"{", `{}`, `[1]`, `[{"enabled": "maybe"}]`} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "vehicles.json"), content)
		if vehicles := open(t, dir).Vehicles(); len(vehicles) != 0 {
			t.Errorf("%s: %+v", content, vehicles)
		}
	}
}

func TestOpenNeedsAFolder(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	write(t, file, "")
	if _, err := Open(filepath.Join(file, "config"), "", quiet()); err == nil {
		t.Error("no error")
	}
}

const legacy = `{"homeMaxAmps": "25", "chargerMaxAmps": 20.0, "chargerMinAmps": 6.0, "downStepPercentage": 0.5,
	"upStepPercentage": 0.25, "sleepTimeSecs": 30, "energyMonitorIp": "10.0.0.1", "energyMonitorType": "shelly_em",
	"hostIp": "10.0.0.2", "apiPort": 8000, "teslaVehicleId": 99999, "teslaAccessToken": "at_legacy",
	"teslaRefreshToken": "rt_legacy", "teslaHttpProxy": "http://proxy:4443", "teslaClientId": "cid_legacy"}`

func TestMigrationOfTheFlatFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := filepath.Join(dir, "config.json")
	write(t, old, legacy)
	config := filepath.Join(dir, "config")
	s, err := Open(config, old, quiet())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Store{s, open(t, config)} {
		cfg, vehicles := s.System(), s.Vehicles()
		if cfg.HomeMaxAmps != 25 || cfg.EnergyMonitorIP != "10.0.0.1" || !cfg.Configured || len(vehicles) != 1 {
			t.Fatal(cfg, vehicles)
		}
		if car := vehicles[0]; car.TeslaAccessToken != "at_legacy" || car.ChargerMaxAmps != 20 || car.TeslaVehicleID != "99999" {
			t.Error(car)
		}
	}
}

func TestMigrationIsSkippedWhenThereIsANewFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "config.json"), `{"homeMaxAmps": 99.0}`)
	write(t, filepath.Join(dir, "system.json"), `{"homeMaxAmps": 10.0, "configured": true}`)
	s, err := Open(dir, filepath.Join(dir, "config.json"), quiet())
	if err != nil || s.System().HomeMaxAmps != 10 {
		t.Error(s.System(), err)
	}
}

func TestMigrationOfAnUnusableFile(t *testing.T) {
	t.Parallel()
	for content, configured := range map[string]bool{"": false, "{": false, "[]": false, "{}": true, `{"homeMaxAmps": "x"}`: true} {
		dir := t.TempDir()
		old := filepath.Join(dir, "config.json")
		write(t, old, content)
		s, err := Open(filepath.Join(dir, "config"), old, quiet())
		if err != nil {
			t.Fatal(err)
		}
		if cfg := s.System(); cfg.HomeMaxAmps != 30 || cfg.Configured != configured || (len(s.Vehicles()) == 1) != configured {
			t.Errorf("%q: %+v", content, cfg)
		}
	}
}

func TestSystemRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := open(t, dir)
	update(t, s, object{"homeMaxAmps": 50.0, "voltage": 110.0})
	update(t, s, object{"auth": object{"enabled": true, "username": "admin", "passwordHash": "hash123"}})
	update(t, s, object{"auth": object{"username": "other"}, "configured": true})
	for _, s := range []*Store{s, open(t, dir)} {
		cfg := s.System()
		if cfg.HomeMaxAmps != 50 || cfg.Voltage != 110 || cfg.SleepTimeSecs != 30 || !cfg.Configured ||
			cfg.Auth != (Auth{Enabled: true, Username: "other", PasswordHash: "hash123"}) {
			t.Error(cfg)
		}
	}
	cfg := s.System()
	cfg.EnergyMonitorChannels[0], cfg.CORSOrigins[0] = 9, "x"
	if s.System().EnergyMonitorChannels[0] != 0 || s.System().CORSOrigins[0] != "*" {
		t.Error("a copy changed the settings")
	}
}

func TestVehicleCRUD(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := open(t, dir)
	a := add(t, s, func(v *Vehicle) { v.Name = "Car A" })
	b := add(t, s, func(v *Vehicle) { v.Name = "Car B" })
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(a.ID) || a.ID == b.ID {
		t.Error(a.ID, b.ID)
	}
	if found, ok := s.Vehicle(b.ID); !ok || found != b {
		t.Error(found, ok)
	}
	if _, ok := s.Vehicle("nonexistent"); ok {
		t.Error("found")
	}
	changed, ok, err := s.UpdateVehicle(a.ID, object{"chargerMaxAmps": 32.0, "name": "Roadster 2"})
	if err != nil || !ok || changed.ChargerMaxAmps != 32 || changed.Name != "Roadster 2" || s.Vehicles()[0] != changed {
		t.Error(changed, ok, err)
	}
	if _, ok, err := s.UpdateVehicle("none", object{"name": "Ghost"}); ok || err != nil {
		t.Error(ok, err)
	}
	if ok, err := s.RemoveVehicle("none"); ok || err != nil {
		t.Error(ok, err)
	}
	if ok, err := s.RemoveVehicle(a.ID); !ok || err != nil {
		t.Error(ok, err)
	}
	if vehicles := open(t, dir).Vehicles(); len(vehicles) != 1 || vehicles[0] != b {
		t.Error(vehicles)
	}
}

func TestValuesOfTheWrongTypeAreErrors(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	car := add(t, s, func(v *Vehicle) { v.VIN = car1 })
	wrong := object{"vin": car1, "name": 5}
	if _, err := s.UpdateSystem(object{"homeMaxAmps": "x"}); err == nil {
		t.Error("system")
	}
	if _, _, err := s.UpdateVehicle(car.ID, wrong); err == nil {
		t.Error("vehicle")
	}
	if _, _, err := s.AddOrUpdateVehicle(wrong, true); err == nil {
		t.Error("new vehicle")
	}
	if s.Vehicles()[0] != car {
		t.Error("changed")
	}
}

func TestTokens(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	signedIn := func(v *Vehicle) { v.TeslaClientID, v.TeslaAccessToken, v.TeslaRefreshToken = "client-a", "a1", "r1" }
	car := add(t, s, signedIn)
	if ok, err := s.UpdateVehicleTokens(car, "a2", "r2"); !ok || err != nil {
		t.Error(ok, err)
	}
	if now, _ := s.Vehicle(car.ID); now.TeslaAccessToken != "a2" || now.TeslaRefreshToken != "r2" {
		t.Error(now)
	}
	for name, change := range map[string]func(Vehicle) error{
		"signed in again": func(v Vehicle) error {
			_, _, err := s.UpdateVehicle(v.ID, object{"teslaAccessToken": "a9", "teslaRefreshToken": "r9"})
			return err
		},
		"other client": func(v Vehicle) error {
			_, _, err := s.UpdateVehicle(v.ID, object{"teslaClientId": "client-b"})
			return err
		},
		"removed": func(v Vehicle) error { _, err := s.RemoveVehicle(v.ID); return err },
	} {
		car := add(t, s, signedIn)
		if err := change(car); err != nil {
			t.Fatal(err)
		}
		before := s.Vehicles()
		if ok, err := s.UpdateVehicleTokens(car, "stale", "stale"); ok || err != nil || !reflect.DeepEqual(s.Vehicles(), before) {
			t.Errorf("%s: %v %v", name, ok, err)
		}
	}
}

func diskFull(fileOps, string, []byte) error { return syscall.ENOSPC }

func TestRefreshedTokensSurviveAFailedSave(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	car := add(t, s, func(v *Vehicle) { v.TeslaAccessToken, v.TeslaRefreshToken = "a0", "r0" })
	s.files.write = diskFull
	if _, err := s.UpdateVehicleTokens(car, "a1", "r1"); !errors.Is(err, syscall.ENOSPC) {
		t.Error(err)
	}
	if now, _ := s.Vehicle(car.ID); now.TeslaAccessToken != "a1" || now.TeslaRefreshToken != "r1" {
		t.Error(now)
	}
}

func hidden(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, ".*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestAnInterruptedSaveKeepsTheOldFile(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"sync", "rename"} {
		dir := t.TempDir()
		s := open(t, dir)
		update(t, s, object{"homeMaxAmps": 10.0})
		car := add(t, s, func(v *Vehicle) { v.Name = "Old" })
		if step == "sync" {
			s.files.sync = func(*os.File) error { return syscall.ENOSPC }
		} else {
			s.files.rename = func(string, string) error { return syscall.ENOSPC }
		}
		if _, err := s.UpdateSystem(object{"homeMaxAmps": 11.0}); !errors.Is(err, syscall.ENOSPC) {
			t.Error(err)
		}
		if err := s.AddVehicle(NewVehicle()); !errors.Is(err, syscall.ENOSPC) {
			t.Error(err)
		}
		again := open(t, dir)
		if again.System().HomeMaxAmps != 10 || !reflect.DeepEqual(again.Vehicles(), []Vehicle{car}) || hidden(t, dir) != nil {
			t.Errorf("%s: %+v %v", step, again.System(), hidden(t, dir))
		}
	}
}

func TestExistingFilesBecomePrivate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := []string{filepath.Join(dir, "system.json"), filepath.Join(dir, "vehicles.json")}
	for i, content := range []string{"{}", "[]"} {
		if err := os.WriteFile(files[i], []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(files[i], 0o644); err != nil {
			t.Fatal(err)
		}
	}
	open(t, dir)
	for _, file := range files {
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o640 {
			t.Error(file, info.Mode(), err)
		}
	}
}

func TestSavesKeepThePermissions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := open(t, dir)
	file := filepath.Join(dir, "system.json")
	update(t, s, object{"homeMaxAmps": 1.0})
	for mode, want := range map[os.FileMode]os.FileMode{0o600: 0o600, 0o640: 0o640, 0o664: 0o660} {
		if err := os.Chmod(file, mode); err != nil {
			t.Fatal(err)
		}
		update(t, s, object{"homeMaxAmps": 12.0})
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != want {
			t.Error(info.Mode(), err)
		}
	}
}

func TestALeftoverTempFileDoesNotBlockSaves(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := open(t, dir)
	write(t, filepath.Join(dir, ".system.json.tmp"), "{")
	update(t, s, object{"homeMaxAmps": 13.0})
	if read(t, filepath.Join(dir, "system.json"))["homeMaxAmps"] != 13.0 || hidden(t, dir) != nil {
		t.Error("not saved cleanly")
	}
	blocked := filepath.Join(dir, ".system.json.tmp", "x")
	if err := os.MkdirAll(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateSystem(object{"homeMaxAmps": 1.0}); err == nil {
		t.Error("no error")
	}
}

func TestSavesKeepASymlink(t *testing.T) {
	t.Parallel()
	for name, target := range map[string]string{"existing": "elsewhere.json", "missing": "later.json"} {
		dir := t.TempDir()
		s := open(t, dir)
		write(t, filepath.Join(dir, "elsewhere.json"), "{}")
		for _, to := range []string{target, filepath.Join(dir, target)} {
			link := filepath.Join(dir, "system.json")
			_ = os.Remove(link)
			if err := os.Symlink(to, link); err != nil {
				t.Fatal(err)
			}
			update(t, s, object{"homeMaxAmps": 14.0})
			if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("%s: %v %v", name, info, err)
			}
			if read(t, filepath.Join(dir, target))["homeMaxAmps"] != 14.0 {
				t.Errorf("%s: not saved", name)
			}
		}
	}
}

func TestAFileThatCannotBeSwappedIsWrittenInPlace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := open(t, dir)
	s.files.rename = func(string, string) error { return &os.LinkError{Op: "rename", Err: syscall.EBUSY} }
	update(t, s, object{"homeMaxAmps": 15.0})
	if read(t, filepath.Join(dir, "system.json"))["homeMaxAmps"] != 15.0 {
		t.Error("not saved")
	}
}

func TestAFailedVehicleSaveChangesNothing(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	car := add(t, s, func(v *Vehicle) { v.Name, v.VIN = "Car", car1 })
	s.files.write = diskFull
	for name, change := range map[string]func() error{
		"add":    func() error { return s.AddVehicle(NewVehicle()) },
		"upsert": func() error { _, _, err := s.AddOrUpdateVehicle(object{"vin": car1, "name": "New"}, true); return err },
		"update": func() error { _, _, err := s.UpdateVehicle(car.ID, object{"name": "New"}); return err },
		"remove": func() error { _, err := s.RemoveVehicle(car.ID); return err },
	} {
		if err := change(); !errors.Is(err, syscall.ENOSPC) || !reflect.DeepEqual(s.Vehicles(), []Vehicle{car}) {
			t.Errorf("%s: %v %v", name, err, s.Vehicles())
		}
	}
}

func TestSystemChangesAreNotVisibleBeforeTheyAreSaved(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	update(t, s, object{"overloadAuth": object{"enabled": true}})
	var seen bool
	s.files.write = func(fileOps, string, []byte) error {
		seen = s.System().OverloadAuth.Enabled
		return syscall.ENOSPC
	}
	if _, err := s.UpdateSystem(object{"overloadAuth": object{"enabled": false}}); !errors.Is(err, syscall.ENOSPC) {
		t.Error(err)
	}
	if !seen || !s.System().OverloadAuth.Enabled {
		t.Error("an unsaved policy was used")
	}
}

func TestBadHandEditsDoNotResetTheLimits(t *testing.T) {
	t.Parallel()
	for _, channels := range []string{"[]", "[0, 0]", "[9]", "[1.5]", `"x"`, "null"} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "system.json"), `{"homeMaxAmps": 42, "energyMonitorChannels": `+channels+`,
			"solarSource": {"channels": "nope"}, "batterySource": {"enabled": true, "ip": "192.168.1.20"}}`)
		s := open(t, dir)
		cfg := s.System()
		if cfg.HomeMaxAmps != 42 || !reflect.DeepEqual(cfg.EnergyMonitorChannels, []int{0, 1}) ||
			cfg.SolarSource.Enabled || !cfg.BatterySource.Enabled {
			t.Errorf("%s: %+v", channels, cfg)
		}
		if warnings := s.Warnings(); len(warnings) != 2 || !strings.Contains(warnings[0], "solar") {
			t.Error(warnings)
		}
		update(t, s, object{"voltage": 220.0})
		saved := read(t, filepath.Join(dir, "system.json"))
		if !reflect.DeepEqual(saved["solarSource"], object{"channels": "nope"}) {
			t.Error("the rejected value was replaced by an unrelated save")
		}
	}
}

func TestTargetFollowsTheCar(t *testing.T) {
	t.Parallel()
	a := Vehicle{ID: "1", VIN: " " + strings.ToLower(car1), TeslaVehicleID: "9"}
	if a.Target() != "1|"+car1 || (Vehicle{ID: "1", TeslaVehicleID: "9"}).Target() != "1|9" {
		t.Error(a.Target())
	}
}

// Resetting them would turn the login off, and the next save would destroy the only copy.
func TestDamagedFilesAreNeitherUsedNorOverwritten(t *testing.T) {
	t.Parallel()
	for _, content := range []string{`{"homeMaxAmps": 20, "auth"`, "[]", `{"voltage": NaN}`} {
		dir := t.TempDir()
		system, vehicles := filepath.Join(dir, "system.json"), filepath.Join(dir, "vehicles.json")
		write(t, system, content)
		write(t, vehicles, "{")
		s := open(t, dir)
		if !s.AuthUnreadable() || !s.System().OverloadAuth.Enabled || len(s.Warnings()) != 2 {
			t.Error(s.System(), s.Warnings())
		}
		if _, err := s.UpdateSystem(object{"voltage": 220.0}); err == nil {
			t.Error("the settings were overwritten")
		}
		if err := s.AddVehicle(NewVehicle()); err == nil || len(s.Vehicles()) != 0 {
			t.Error("the vehicles were overwritten")
		}
		if kept, _ := os.ReadFile(system); string(kept) != content {
			t.Errorf("%s", kept)
		}
	}
}

func TestOneInvalidFieldDoesNotAffectTheOthers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "system.json")
	write(t, path, `{"region": "EU", "homeMaxAmps": 20, "corsOrigins": 5,
		"auth": {"enabled": true, "username": "me", "passwordHash": "h"}}`)
	s := open(t, dir)
	cfg := s.System()
	if cfg.Region != "eu" || cfg.HomeMaxAmps != 20 || cfg.Auth.Username != "me" || s.AuthUnreadable() || len(cfg.CORSOrigins) != 0 {
		t.Error(cfg)
	}
	if warnings := s.Warnings(); len(warnings) != 2 || !strings.Contains(warnings[1], "region") {
		t.Error(warnings)
	}
	update(t, s, object{"voltage": 220.0})
	if saved := read(t, path); saved["region"] != "EU" || saved["voltage"] != 220.0 {
		t.Error(saved)
	}
	update(t, s, object{"region": "na"})
	if saved := read(t, path); saved["region"] != "na" || len(s.Warnings()) != 1 {
		t.Error(saved)
	}
}

func TestAnInvalidLoginIsNotTakenForNone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "system.json"), `{"auth": {"enabled": "perhaps"}}`)
	if s := open(t, dir); !s.AuthUnreadable() || !s.System().Auth.Enabled || len(s.Warnings()) != 1 {
		t.Error(s.System().Auth, s.Warnings())
	}
}

func TestAnInvalidVehicleIsKeptInTheFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "vehicles.json")
	write(t, path, `[{"id": "good"}, {"id": "bad", "vin": null, "teslaRefreshToken": "precious"}]`)
	s := open(t, dir)
	if vehicles := s.Vehicles(); len(vehicles) != 1 || vehicles[0].ID != "good" || len(s.Warnings()) != 1 {
		t.Fatal(vehicles, s.Warnings())
	}
	add(t, s, func(v *Vehicle) { v.ID = "new" })
	content, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(content), "precious") || len(open(t, dir).Vehicles()) != 2 {
		t.Error(string(content), err)
	}
}

func TestMigrationKeepsExistingVehicles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := filepath.Join(dir, "config.json")
	write(t, old, legacy)
	write(t, filepath.Join(dir, "vehicles.json"), `[{"id": "one"}, {"id": "two"}]`)
	s, err := Open(dir, old, quiet())
	if err != nil || len(s.Vehicles()) != 2 || s.System().HomeMaxAmps != 25 {
		t.Error(s.Vehicles(), err)
	}
}

func TestTheExampleFileIsNotMigrated(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "config"), filepath.Join("..", "..", "..", "config.json"), quiet())
	if err != nil || s.System().Configured || len(s.Vehicles()) != 0 {
		t.Error(s.System(), s.Vehicles(), err)
	}
}

func TestNewFilesArePrivate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	add(t, open(t, dir), func(*Vehicle) {})
	if info, err := os.Stat(filepath.Join(dir, "vehicles.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Error(info, err)
	}
}
