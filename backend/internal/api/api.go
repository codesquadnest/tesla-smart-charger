// Package api is the HTTP interface: the dashboard's API and its static files.
package api

import (
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/energy"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/history"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/monitor"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/overload"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/telemetry"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
)

// Deps are the parts of the app that the API uses.
type Deps struct {
	Settings  *settings.Store
	Checker   *energy.Checker
	Meter     *meter.Reader
	Sources   *energy.Sources
	Monitor   *monitor.Main
	Telemetry *telemetry.Cache
	Overload  *overload.Handler
	Tesla     *tesla.Client
	History   history.DB
	Dashboard string
	Log       *logging.Logger
	AccessLog *logging.Logger
	Now       func() time.Time
}

type API struct {
	Deps
	BcryptCost int

	cors cors
	// sameSite recognises requests that another website makes the browser send.
	sameSite *http.CrossOriginProtection
	routes   []route
	oauth    oauthStore

	// tokenChange makes each check of who may change the token and its save one step.
	tokenChange  sync.Mutex
	pendingToken string

	hashing    chan struct{}
	waiting    atomic.Int32
	digestKey  []byte
	knownLogin atomic.Pointer[[]byte]
}

// New wires the routes. The allowed origins are read once, at start.
func New(deps Deps) *API {
	a := &API{
		Deps: deps, BcryptCost: 12, cors: newCORS(deps.Settings.System().CORSOrigins),
		oauth:   oauthStore{sessions: map[string]oauthSession{}, results: map[string]oauthResult{}},
		hashing: make(chan struct{}, max(1, runtime.NumCPU()/2)), digestKey: []byte(randomText(32)),
	}
	a.sameSite = http.NewCrossOriginProtection()
	for _, origin := range a.cors.origins {
		// "*" is not an origin, so allowing every website to read never lets them change anything.
		_ = a.sameSite.AddTrustedOrigin(origin)
	}
	a.routes = a.table()
	return a
}

func (a *API) table() []route {
	const (
		get, post, patch, remove = http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodDelete

		vehicle = "/api/v1/vehicles/{id}"
	)
	return []route{
		{get, "/openapi.json", open, serveOpenAPI},
		{get, "/docs", open, servePage(docsPage)},
		{get, "/redoc", open, servePage(redocPage)},

		{get, "/api/v1/status", open, a.status},

		{post, "/api/v1/test-energy-monitor", credentialsIfSet, a.testMeter},
		{get, "/api/v1/config", open, a.config},
		{post, "/api/v1/config/validate", credentialsIfSet, a.validateConfig},
		{post, "/api/v1/config", credentialsIfSet, a.updateConfig},

		{get, "/api/v1/vehicles", open, a.listVehicles},
		{post, "/api/v1/vehicles", credentialsIfSet, a.addVehicle},
		{get, vehicle, open, a.getVehicle},
		{patch, vehicle, credentialsIfSet, a.patchVehicle},
		{remove, vehicle, credentialsIfSet, a.deleteVehicle},
		{get, vehicle + "/tesla-vehicles", credentialsIfSet, a.listTeslaVehicles},

		{post, vehicle + "/wake", credentials, a.wake},
		{post, vehicle + "/charge-limit", credentials, a.setChargeLimit},
		{post, vehicle + "/refresh", credentials, a.refresh},
		{post, vehicle + "/charge/start", credentials, a.command("charge_start", "Charge start requested", true)},
		{post, vehicle + "/charge/stop", credentials, a.command("charge_stop", "Charge stop requested", true)},
		{post, vehicle + "/charge-amps", credentials, a.setChargeAmps},
		{post, vehicle + "/charge-port/open", credentials, a.command("charge_port_door_open", "Charge port open requested", true)},
		{post, vehicle + "/charge-port/close", credentials, a.command("charge_port_door_close", "Charge port close requested", true)},
		{post, vehicle + "/climate/start", credentials, a.command("auto_conditioning_start", "Climate start requested", true)},
		{post, vehicle + "/climate/stop", credentials, a.command("auto_conditioning_stop", "Climate stop requested", true)},
		{post, vehicle + "/doors/lock", credentials, a.command("door_lock", "Lock requested", false)},
		{post, vehicle + "/doors/unlock", credentials, a.command("door_unlock", "Unlock requested", false)},
		{post, vehicle + "/flash-lights", credentials, a.command("flash_lights", "Flash lights requested", false)},
		{post, vehicle + "/sentry-mode", credentials, a.setSentryMode},

		{post, "/auth/start", open, a.authStart},
		{get, "/auth/callback", open, a.authCallback},
		// For Tesla apps registered with this redirect address instead of /auth/callback.
		{get, "/done.html", open, a.authCallback},
		{get, "/auth/result/{state}", open, a.authResult},
		{post, "/auth/exchange", open, a.authExchange},
		{post, "/auth/vehicles", open, a.authVehicles},
		{post, "/api/v1/auth/setup", inHandler, a.setupAuth},
		{post, "/api/v1/auth/verify", open, a.verifyAuth},
		{post, "/api/v1/auth/overload-token", inHandler, a.generateToken},
		{post, "/api/v1/auth/overload-token/activate", inHandler, a.activateToken},
		{post, "/api/v1/auth/overload-token/disable", inHandler, a.disableToken},

		{get, "/api/v1/history", open, a.listHistory},
		{get, "/api/v1/history/{num_records}", open, a.listRecentHistory},

		{get, "/overload", overloadToken, a.triggerOverload},
		{post, "/underload", open, underload},

		{get, "/assets/{path...}", open, a.asset},
		{http.MethodHead, "/assets/{path...}", open, a.asset},
		{get, "/", open, a.index},
		{get, "/{path...}", open, a.dashboardFile},
	}
}
