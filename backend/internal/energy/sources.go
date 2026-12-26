package energy

import (
	"errors"
	"sync"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
)

const (
	staleAfter       = 45 * time.Second
	unavailableAfter = 120 * time.Second
	homeTolerance    = 50.0
)

// Reading is one power value with its freshness. Watts is nil when it is unusable.
type Reading struct {
	State   string   `json:"state"`
	Watts   *float64 `json:"watts"`
	AgeSecs *float64 `json:"ageSecs"`
	Error   *string  `json:"error"`
}

// Status has the power flows around the home in watts. Grid is positive when importing, solar
// when generating and battery when discharging; home is derived from them.
type Status struct {
	Grid    Reading `json:"grid"`
	Solar   Reading `json:"solar"`
	Battery Reading `json:"battery"`
	Home    Reading `json:"home"`
}

// Measurement is a value and when it was read; the zero value means never.
type Measurement struct {
	Watts float64
	At    time.Time
}

type sample struct {
	source settings.Source
	last   Measurement
	err    string
}

// Sources keeps the latest solar and battery readings. They are only for display.
type Sources struct {
	Read func(settings.Source) (float64, error)
	Now  func() time.Time
	Log  *logging.Logger

	mu      sync.Mutex
	samples map[string]sample
}

func NewSources(reader *meter.Reader, log *logging.Logger) *Sources {
	return &Sources{Read: reader.Source, Now: time.Now, Log: log, samples: map[string]sample{}}
}

// previous returns the stored sample, or a blank one if the settings have changed since.
func (s *Sources) previous(field string, source settings.Source) sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	if stored, ok := s.samples[field]; ok && stored.source.Equal(source) {
		return stored
	}
	return sample{source: source}
}

// Poll reads each enabled source once; one failing never affects the other.
func (s *Sources) Poll(cfg settings.System) {
	for _, field := range settings.SourceFields {
		source := cfg.Source(field.Name)
		if !source.Enabled {
			continue
		}
		next := s.read(cfg, field, s.previous(field.Name, source))
		s.mu.Lock()
		s.samples[field.Name] = next
		s.mu.Unlock()
	}
}

func (s *Sources) read(cfg settings.System, field settings.SourceField, previous sample) (next sample) {
	next = sample{source: previous.source}
	defer func() {
		if cause := recover(); cause != nil {
			s.Log.Errorf("Unexpected error reading %s: %v", field.Name, cause)
			next = sample{source: previous.source, err: "bad_response"}
		}
	}()
	err := checkSource(cfg, field)
	if err == nil {
		var watts float64
		if watts, err = s.Read(previous.source); err == nil {
			next.last = Measurement{Watts: watts, At: s.Now()}
			return next
		}
	}
	var problem settings.Problem
	if errors.As(err, &problem) {
		next.err = "misconfigured"
	} else {
		next.err = meter.Code(err)
		next.last = previous.last
	}
	if previous.err != next.err {
		s.Log.Warnf("%s could not be read (%s): %v", field.Name, next.err, err)
	}
	return next
}

func state(name, code string) Reading {
	reading := Reading{State: name}
	if code != "" {
		reading.Error = &code
	}
	return reading
}

func (s *Sources) reading(last Measurement, code string) Reading {
	if last.At.IsZero() {
		if code != "" {
			return state("unavailable", code)
		}
		return state("pending", "")
	}
	age := s.Now().Sub(last.At)
	seconds := age.Seconds()
	if age > unavailableAfter {
		if code == "" {
			code = "no_recent_reading"
		}
		reading := state("unavailable", code)
		reading.AgeSecs = &seconds
		return reading
	}
	reading := state("ok", code)
	if code != "" || age > staleAfter {
		reading.State = "stale"
	}
	reading.Watts, reading.AgeSecs = &last.Watts, &seconds
	return reading
}

func (s *Sources) source(cfg settings.System, field string, active bool) Reading {
	source := cfg.Source(field)
	if !source.Enabled {
		return state("not_configured", "")
	}
	if !active {
		return state("unavailable", "monitor_inactive")
	}
	stored := s.previous(field, source)
	return s.reading(stored.last, stored.err)
}

func (s *Sources) grid(cfg settings.System, last Measurement, code string, active bool) Reading {
	if cfg.EnergyMonitorIP == "" {
		return state("not_configured", "")
	}
	if !active {
		return state("unavailable", "monitor_inactive")
	}
	if code != "channel_invalid" {
		return s.reading(last, code)
	}
	reading := s.reading(last, "")
	reading.Error = &code
	if reading.State == "ok" {
		reading.State = "degraded"
	}
	return reading
}

func home(readings ...Reading) Reading {
	total, oldest := 0.0, 0.0
	for _, reading := range readings {
		if reading.State == "not_configured" {
			continue
		}
		if reading.State != "ok" {
			return state("unavailable", "missing_source")
		}
		total += *reading.Watts
		oldest = max(oldest, *reading.AgeSecs)
	}
	if total < -homeTolerance {
		return state("unavailable", "inconsistent")
	}
	total = max(total, 0)
	return Reading{State: "ok", Watts: &total, AgeSecs: &oldest}
}

// Snapshot combines the last poll of the main meter with the stored source readings.
func (s *Sources) Snapshot(cfg settings.System, last Measurement, code string, active bool) Status {
	status := Status{
		Grid:    s.grid(cfg, last, code, active),
		Solar:   s.source(cfg, "solarSource", active),
		Battery: s.source(cfg, "batterySource", active),
	}
	if status.Grid.State == "not_configured" {
		status.Home = state("unavailable", "missing_source")
	} else {
		status.Home = home(status.Grid, status.Solar, status.Battery)
	}
	return status
}
