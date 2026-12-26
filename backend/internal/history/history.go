// Package history stores the overload sessions in SQLite.
package history

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure Go driver, so the binary needs no C library
)

const timeFormat = "2006-01-02 15:04:05"

// Event is one stored session. Duration keeps the type found in old databases.
type Event struct {
	ID        int64   `json:"id"`
	Start     string  `json:"start"`
	End       *string `json:"end"`
	Duration  any     `json:"duration"`
	VehicleID *string `json:"vehicle_id"`
}

type Filter struct {
	Limit     int64
	VehicleID string
	From      string
	To        string
}

// DB is a database file, opened for each operation.
type DB struct{ Path string }

func (d DB) with(run func(*sql.DB) error) error {
	if err := os.MkdirAll(filepath.Dir(d.Path), 0o777); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", d.Path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS overloads (
		id        INTEGER PRIMARY KEY AUTOINCREMENT,
		start     TEXT NOT NULL,
		end       TEXT,
		duration  INTEGER,
		vehicle_id TEXT DEFAULT ''
	)`); err != nil {
		return err
	}
	var columns int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info('overloads') WHERE name = 'vehicle_id'`,
	).Scan(&columns); err != nil {
		return err
	}
	if columns == 0 {
		if _, err := db.Exec(`ALTER TABLE overloads ADD COLUMN vehicle_id TEXT DEFAULT ''`); err != nil {
			return err
		}
	}
	if _, err := db.Exec(
		`CREATE TABLE IF NOT EXISTS session_state (id INTEGER PRIMARY KEY CHECK (id = 1), content TEXT NOT NULL)`,
	); err != nil {
		return err
	}
	return run(db)
}

// Init creates the database, or brings one from version 1 up to date.
func (d DB) Init() error {
	return d.with(func(*sql.DB) error { return nil })
}

// Save stores a session, in local time.
func (d DB) Save(start, end time.Time, vehicleID string) error {
	return d.with(func(db *sql.DB) error {
		_, err := db.Exec(`INSERT INTO overloads (start, end, duration, vehicle_id) VALUES (?, ?, ?, ?)`,
			start.Format(timeFormat), end.Format(timeFormat),
			int64(end.Sub(start).Round(time.Second).Seconds()), vehicleID)
		return err
	})
}

// SaveState stores what an overload session must not forget if the app restarts.
func (d DB) SaveState(state any) error {
	content, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return d.with(func(db *sql.DB) error {
		_, err := db.Exec(`INSERT OR REPLACE INTO session_state (id, content) VALUES (1, ?)`, string(content))
		return err
	})
}

// LoadState reads the stored state into target, which stays as it is if there is none.
func (d DB) LoadState(target any) error {
	return d.with(func(db *sql.DB) error {
		var content string
		err := db.QueryRow(`SELECT content FROM session_state WHERE id = 1`).Scan(&content)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return json.Unmarshal([]byte(content), target)
	})
}

// List returns the newest sessions first. The date bounds are inclusive.
func (d DB) List(filter Filter) ([]Event, error) {
	var conditions []string
	var args []any
	for _, c := range []struct{ condition, value string }{
		{"vehicle_id = ?", filter.VehicleID}, {"start >= ?", filter.From}, {"start <= ?", filter.To},
	} {
		if c.value != "" {
			conditions = append(conditions, c.condition)
			args = append(args, c.value)
		}
	}
	query := "SELECT id, start, end, duration, vehicle_id FROM overloads"
	if conditions != nil {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	events := []Event{}
	err := d.with(func(db *sql.DB) error {
		rows, err := db.Query(query+" ORDER BY id DESC LIMIT ?", append(args, filter.Limit)...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var event Event
			if err := rows.Scan(&event.ID, &event.Start, &event.End, &event.Duration, &event.VehicleID); err != nil {
				return err
			}
			events = append(events, event)
		}
		return rows.Err()
	})
	return events, err
}
