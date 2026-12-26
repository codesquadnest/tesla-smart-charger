// Package app puts the parts together: command line, background jobs and HTTP server.
package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/api"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/energy"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/history"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/jsonx"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/monitor"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/overload"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/telemetry"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
)

const (
	logFile = "tesla-smart-charger.log"
	// stopTimeout is below the 10 s after which Docker kills the container.
	stopTimeout = 8 * time.Second
)

// Env is what the app takes from the outside, so that tests can replace it.
type Env struct {
	Lookup func(name string) (string, bool)
	Stdout io.Writer
	Stderr io.Writer
	// Fleet and Devices are the networks of the Tesla cloud and of the meters.
	Fleet   http.RoundTripper
	Devices http.RoundTripper
	// Ready, when set, gets the address of the server once it listens.
	Ready func(address string)
}

// OSEnv is the real environment.
func OSEnv() Env {
	return Env{
		Lookup: os.LookupEnv, Stdout: os.Stdout, Stderr: os.Stderr,
		Fleet: http.DefaultTransport, Devices: http.DefaultTransport,
	}
}

func (e Env) get(name, fallback string) string {
	if value, set := e.Lookup(name); set {
		return value
	}
	return fallback
}

type options struct {
	port     int
	monitor  bool
	verbose  bool
	vehicles bool
}

func parseArgs(args []string, stderr io.Writer) (options, error) {
	var opts options
	var database string
	flags := flag.NewFlagSet("tesla-smart-charger", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: tesla-smart-charger [options] [vehicles]\n\n"+
			"  vehicles\tprint the vehicle list from the Tesla API and exit")
		flags.PrintDefaults()
	}
	flags.StringVar(&database, "database", "sqlite", "database backend `type`")
	for _, name := range []string{"p", "port"} {
		flags.IntVar(&opts.port, name, 8000, "HTTP `port`")
	}
	for _, name := range []string{"m", "monitor"} {
		flags.BoolVar(&opts.monitor, name, false, "enable energy monitor polling")
	}
	for _, name := range []string{"v", "verbose"} {
		flags.BoolVar(&opts.verbose, name, false, "log the Tesla answers when TSM_VERBOSE is set")
	}
	for len(args) > 0 {
		if err := flags.Parse(args); err != nil {
			return opts, err
		}
		args = flags.Args()
		if len(args) > 0 {
			opts.vehicles = true
			args = args[1:]
		}
	}
	if database != "sqlite" {
		return opts, fmt.Errorf("invalid implementation type: %s", database)
	}
	return opts, nil
}

// Main runs the app until ctx is done and returns the exit code.
func Main(ctx context.Context, args []string, env Env) int {
	opts, err := parseArgs(args, env.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintln(env.Stderr, err)
		return 2
	}
	_, debug := env.Lookup("TSM_VERBOSE")
	outputs := []io.Writer{env.Stderr}
	if file, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		defer func() { _ = file.Close() }()
		outputs = append(outputs, file)
	}
	log := logging.New(debug, outputs...)
	if err := run(ctx, opts, env, log); err != nil {
		log.Errorf("%v", err)
		return 1
	}
	return 0
}

func run(ctx context.Context, opts options, env Env, log *logging.Logger) error {
	store, err := settings.Open(env.get("TESLA_CONFIG_DIR", "config"), "config.json", log)
	if err != nil {
		return fmt.Errorf("could not load the settings: %w", err)
	}
	var proxyURL *string
	if address, set := env.Lookup("TESLA_PROXY_URL"); set {
		proxyURL = &address
	}
	certs := env.get("TESLA_CERTS_DIR", "certs")
	client := tesla.NewClient(filepath.Join(certs, "tls-cert.pem"), filepath.Join(certs, "tls-key.pem"),
		proxyURL, log, opts.verbose)
	client.Fleet = env.Fleet
	if opts.vehicles {
		return printVehicles(store.Vehicles(), client, env.Stdout, log)
	}
	database := history.DB{Path: filepath.Join(env.get("TESLA_DATA_DIR", "."), "tesla_smart_charger.db")}
	if err := database.Init(); err != nil {
		return fmt.Errorf("database initialisation failed: %w", err)
	}
	listener, err := net.Listen("tcp", ":"+strconv.Itoa(opts.port))
	if err != nil {
		return err
	}
	return serve(ctx, listener, build(ctx, store, client, database, env, log), opts.monitor, log, env.Ready)
}

func printVehicles(vehicles []settings.Vehicle, client *tesla.Client, out io.Writer, log *logging.Logger) error {
	if len(vehicles) == 0 {
		_, err := fmt.Fprintln(out, "No vehicles configured yet. Complete the onboarding wizard first.")
		return err
	}
	for _, vehicle := range vehicles {
		found, err := client.Car(vehicle).List()
		if err != nil {
			log.Errorf("Could not fetch vehicles for %s: %v", vehicle.ID, err)
			continue
		}
		list, _ := found.([]any)
		for _, item := range list {
			car := jsonx.Object(item)
			_, _ = fmt.Fprintf(out, "%-10v - %v - VIN - %-30v\n%s\n",
				car["id"], car["display_name"], car["vin"], strings.Repeat("-", 60))
		}
	}
	return nil
}

type parts struct {
	handler  http.Handler
	store    *settings.Store
	tokens   *monitor.Tokens
	main     *monitor.Main
	sources  *energy.Sources
	sessions *sync.WaitGroup
}

func build(
	ctx context.Context, store *settings.Store, client *tesla.Client, database history.DB, env Env, log *logging.Logger,
) parts {
	reader := meter.NewReader(env.Devices)
	sessions := &sync.WaitGroup{}
	cache := telemetry.NewCache(func(vehicle settings.Vehicle) (tesla.Data, error) {
		return client.Car(vehicle).Data()
	}, log)
	sources := energy.NewSources(reader, log)
	handler := &overload.Handler{
		Settings:    store,
		Car:         func(vehicle settings.Vehicle) overload.Car { return client.Car(vehicle) },
		Invalidate:  cache.Invalidate,
		Consumption: reader.Consumption,
		Save:        database.Save,
		Now:         time.Now,
		Start:       sessions.Go,
		Log:         log,
		Sleep: func(wait time.Duration) bool {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(wait):
				return true
			}
		},
	}
	main := &monitor.Main{
		Settings: store.System, Read: reader.Consumption, Trigger: handler.Trigger, Now: time.Now, Log: log,
	}
	return parts{
		store: store, main: main, sources: sources, sessions: sessions,
		tokens: &monitor.Tokens{Settings: store, Log: log, Refresh: func(vehicle settings.Vehicle, region string) (string, string, error) {
			return client.Car(vehicle).RefreshToken(region)
		}},
		handler: api.New(api.Deps{
			Settings: store, Checker: energy.NewChecker(reader, log), Meter: reader, Sources: sources, Monitor: main,
			Telemetry: cache, Overload: handler, Tesla: client, History: database,
			Dashboard: filepath.Join("dashboard", "dist"), Log: log, AccessLog: logging.New(false, env.Stderr), Now: time.Now,
		}),
	}
}

func serve(
	ctx context.Context, listener net.Listener, p parts, withMonitor bool, log *logging.Logger, ready func(string),
) error {
	jobs := &sync.WaitGroup{}
	jobs.Go(func() { p.tokens.Run(ctx) })
	if withMonitor {
		jobs.Go(func() { p.main.Run(ctx) })
		jobs.Go(func() { monitor.RunSources(ctx, p.sources, p.store.System, log) })
	}
	server := &http.Server{
		Handler: p.handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		IdleTimeout: 2 * time.Minute,
	}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	log.Infof("Tesla Smart Charger listening on %s.", listener.Addr())
	if ready != nil {
		ready(listener.Addr().String())
	}
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	log.Infof("Tesla Smart Charger shutting down.")
	stop, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	if err := server.Shutdown(stop); err != nil {
		log.Warnf("Some requests were cut off: %v", err)
	}
	// A token refresh in flight must be saved, because Tesla may have spent the old token.
	finished := make(chan struct{})
	go func() {
		jobs.Wait()
		p.sessions.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-stop.Done():
		log.Warnf("Some background jobs did not stop in time.")
	}
	return nil
}
