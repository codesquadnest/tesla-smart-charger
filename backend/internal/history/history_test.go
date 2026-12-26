package history

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var start = time.Date(2024, 1, 1, 12, 0, 0, 0, time.Local)

func TestTheFolderIsCreated(t *testing.T) {
	t.Parallel()
	db := DB{filepath.Join(t.TempDir(), "data", "history.db")}
	if err := db.Init(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(db.Path); err != nil {
		t.Error(err)
	}
}

func TestSaveAndList(t *testing.T) {
	t.Parallel()
	db := DB{filepath.Join(t.TempDir(), "history.db")}
	if err := db.Save(start, start.Add(90*time.Second), "car"); err != nil {
		t.Fatal(err)
	}
	events, err := db.List(Filter{Limit: 5})
	if err != nil || len(events) != 1 {
		t.Fatal(events, err)
	}
	e := events[0]
	if e.Start != "2024-01-01 12:00:00" || *e.End != "2024-01-01 12:01:30" || e.Duration != int64(90) || *e.VehicleID != "car" {
		t.Error(e)
	}
}

func TestADatabaseFromVersionOneIsUpgraded(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "history.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`CREATE TABLE overloads (id INTEGER PRIMARY KEY AUTOINCREMENT, start TEXT NOT NULL, end TEXT, duration TEXT);
		INSERT INTO overloads (start, end, duration) VALUES ('2023-01-01 00:00:00', NULL, '0:01:30')`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	db := DB{path}
	for range 2 {
		if err := db.Init(); err != nil {
			t.Fatal(err)
		}
	}
	events, err := db.List(Filter{Limit: 5, To: "2024"})
	if err != nil || len(events) != 1 || events[0].End != nil || events[0].Duration != "0:01:30" || *events[0].VehicleID != "" {
		t.Error(events, err)
	}
}

func TestAnUnusablePath(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("this is certainly not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if (DB{file}).Init() == nil || (DB{filepath.Join(file, "x", "db")}).Init() == nil {
		t.Error("no error")
	}
}

func TestStateIsKept(t *testing.T) {
	t.Parallel()
	db := DB{Path: filepath.Join(t.TempDir(), "history.db")}
	state := map[string]int{"kept": 1}
	if err := db.LoadState(&state); err != nil || state["kept"] != 1 {
		t.Error(state, err)
	}
	for _, value := range []int{2, 3} {
		if err := db.SaveState(map[string]int{"a": value}); err != nil {
			t.Fatal(err)
		}
	}
	state = nil
	if err := db.LoadState(&state); err != nil || len(state) != 1 || state["a"] != 3 {
		t.Error(state, err)
	}
	if db.SaveState(func() {}) == nil {
		t.Error("no error")
	}
}
