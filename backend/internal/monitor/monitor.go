// Package monitor has the jobs that run in the background: reading the meters and keeping the
// Tesla tokens fresh.
package monitor

import (
	"context"
	"sync"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/energy"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
)

const (
	pollInterval = 15 * time.Second
	// maxReadingAge allows for a poll delayed by throttling cars.
	maxReadingAge = 60 * time.Second
	// maxTriggerWait limits how long a car that starts charging in an overload goes unnoticed.
	maxTriggerWait = time.Minute
)

// Every runs job after first and then again after each interval it returns, until ctx is done.
func Every(ctx context.Context, first time.Duration, log *logging.Logger, name string, job func() time.Duration) {
	EveryOr(ctx, nil, first, log, name, job)
}

// EveryOr also runs the job when wake says so.
func EveryOr(
	ctx context.Context, wake <-chan struct{}, first time.Duration, log *logging.Logger, name string,
	job func() time.Duration,
) {
	log.Infof("%s started.", name)
	defer log.Infof("%s stopped.", name)
	for wait := first; ; {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(wait):
		}
		wait = guarded(log, name, job)
	}
}

func guarded(log *logging.Logger, name string, job func() time.Duration) (wait time.Duration) {
	wait = pollInterval
	defer func() {
		if cause := recover(); cause != nil {
			log.Errorf("Unhandled error in %s: %v", name, cause)
		}
	}()
	return job()
}

// Main watches the main meter and triggers overload handling.
type Main struct {
	Settings func() settings.System
	Read     func(meter.Main) (meter.Consumption, error)
	Trigger  func() (bool, string)
	// Busy reports whether a session is already dealing with the amps.
	Busy func() bool
	// Restore hears how many amps are free.
	Restore func(headroom float64)
	Now     func() time.Time
	Log     *logging.Logger

	mu      sync.Mutex
	running bool
	meter   meter.Main
	state   State
	lastOK  time.Time
	// While no car can be lowered, the cars are asked less often: by nextTrigger, after
	// triggerWait.
	nextTrigger time.Time
	triggerWait time.Duration
}

// State is the result of the last poll. Amps is nil until the meter was read.
type State struct {
	Last  energy.Measurement
	Amps  *float64
	Error string
}

func (m *Main) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// Active reports whether the monitor is running and has a meter to read.
func (m *Main) Active() bool {
	m.mu.Lock()
	running := m.running
	m.mu.Unlock()
	return running && configured(meter.MainOf(m.Settings()))
}

func configured(main meter.Main) bool { return main.Host != "" && main.CheckType() == nil }

// Protecting reports whether an overload would be noticed: the latest reading worked and is
// recent.
func (m *Main) Protecting() bool {
	active := m.Active()
	m.mu.Lock()
	defer m.mu.Unlock()
	return active && !m.lastOK.IsZero() && m.Now().Sub(m.lastOK) < maxReadingAge
}

// Run polls until ctx is done. Without a meter it waits for one to be configured.
func (m *Main) Run(ctx context.Context) {
	m.setRunning(true)
	defer m.setRunning(false)
	Every(ctx, pollInterval, m.Log, "Energy monitor", func() time.Duration {
		m.Poll()
		return pollInterval
	})
}

func (m *Main) setRunning(running bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.running = running
}

// Poll reads the meter once and starts an overload session if it has to.
func (m *Main) Poll() {
	cfg := m.Settings()
	main := meter.MainOf(cfg)
	m.mu.Lock()
	if !main.Equal(m.meter) {
		m.meter, m.state, m.lastOK = main, State{}, time.Time{}
		m.Log.Infof("Main meter: type=%q address=%q channels=%v", main.Type, main.Host, main.Channels)
	}
	m.mu.Unlock()
	if !configured(main) {
		m.fail("misconfigured")
		return
	}
	read, err := m.Read(main)
	if err != nil {
		m.fail(meter.Code(err))
		m.Log.Errorf("Main meter could not be read (%s) — overload protection is not working until it can: %v",
			meter.Code(err), err)
		return
	}
	amps := read.Watts / max(cfg.Voltage, 1)
	now := m.Now()
	m.mu.Lock()
	m.state = State{Last: energy.Measurement{Watts: read.Watts, At: now}, Amps: &amps, Error: read.Fault}
	m.lastOK = now
	over := amps > cfg.HomeMaxAmps
	if !over {
		m.triggerWait, m.nextTrigger = 0, time.Time{}
	}
	due := !now.Before(m.nextTrigger)
	m.mu.Unlock()
	if read.Fault != "" {
		m.Log.Warnf("Main meter reports a channel fault — consumption may read low.")
	}
	if m.Busy() {
		return
	}
	if !over {
		m.Restore(cfg.HomeMaxAmps - amps)
	} else if due {
		m.Log.Warnf("Overload detected! %.2f A > %.2f A", amps, cfg.HomeMaxAmps)
		m.trigger()
	}
}

func (m *Main) fail(code string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Error = code
	m.lastOK = time.Time{}
}

func (m *Main) trigger() {
	started, message := m.Trigger()
	m.mu.Lock()
	defer m.mu.Unlock()
	if started {
		m.triggerWait, m.nextTrigger = 0, time.Time{}
		return
	}
	m.triggerWait = min(max(2*m.triggerWait, pollInterval), maxTriggerWait)
	m.nextTrigger = m.Now().Add(m.triggerWait)
	m.Log.Infof("Overload trigger skipped: %s", message)
}

// RunSources polls the solar and battery meters on its own, so that a slow one never holds up
// the main meter that overload protection depends on.
func RunSources(ctx context.Context, sources *energy.Sources, cfg func() settings.System, log *logging.Logger) {
	Every(ctx, 0, log, "Energy sources", func() time.Duration {
		sources.Poll(cfg())
		return pollInterval
	})
}
