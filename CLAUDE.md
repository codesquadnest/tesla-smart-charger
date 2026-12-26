# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Stack

| Layer | Tech |
|---|---|
| Backend | Go 1.26 (`backend/`), standard library `net/http` |
| Frontend | React 19, Vite, Tailwind CSS v3, React Router v7, TanStack Query v5 |
| Database | SQLite (`modernc.org/sqlite`, pure Go) |
| Tesla API | Fleet API (Bearer token) + `tesla-http-proxy` sidecar (HTTPS + mTLS + VIN) |
| Energy Monitor | Shelly EM (`http://{host}/status/`) |
| Auth | HTTP Basic Auth (bcrypt) |
| Config | `config/system.json`, `config/vehicles.json` (JSON files, written by the onboarding wizard, mounted as a Docker volume) |

## Architecture

```text
tesla-http-proxy (port 4443, TLS + mTLS)  ←  tesla-smart-charger (Go)
                                                          │
        ┌─────────────────────────────────────────────────┤
        │                          │                      │
   Fleet API               Energy Monitor           Dashboard
   (Bearer token)          (Shelly EM HTTP)         (React SPA)
```

`backend/internal/app` puts the parts together (`cmd/tesla-smart-charger` only
calls it): it opens the settings, starts the background jobs, serves the API and
the built React SPA from `dashboard/dist/` (503 telling you to build it when it is
missing), and stops everything within 8 s on SIGTERM. Routes are matched in the
order of the table in `internal/api/api.go`; its last entry serves `index.html` for
client-side React Router paths, through `os.Root` so nothing outside
`dashboard/dist/` can be read.

Background jobs (`internal/monitor`, stopped through a shared context):
- token refresh — always started.
- main meter and solar/battery polling — only with `-m`/`--monitor` (Docker's
  default CMD always passes it), each on its own goroutine. The main meter job keeps
  running without a configured meter and picks one up once it is set.

When the main meter shows more than `homeMaxAmps`, the monitor calls
`overload.Handler.Trigger` directly (no internal HTTP round-trip); the legacy `GET
/overload` endpoint exists only for manual/back-compat triggering.

**Layout**: sticky sidebar (`w-60`, icons only at `w-16` below `md`) + `<main>` with `overflow-y-auto`
(scrollable). Sidebar rendered first in DOM, main after.

## Critical context

- **VIN is required** for proxy command URLs — `Car.command` uses the VIN (17 chars), not the numeric `teslaVehicleId`. The proxy validates VIN length and rejects Fleet API IDs with 404.
- **Tesla 109.0 firmware** blocks the partner-token vehicle data endpoint — `Car.Data` via Fleet API returns 408. A proxy-based data route may be needed as an alternative.
- **408 is expected** when the car is asleep — logged at `debug` level, no error surfaced to the dashboard. The API answers commands with 504 instead, because Chrome sends a request again by itself after a 408, which repeated the command.
- **Offline vehicle cache TTL**: 300s default, drops to 30s during an active overload session.
- **`telemetry.Cache.Invalidate` bumps a per-vehicle generation counter**, and a refresh discards its result if the generation moved while it was in flight. Without this, a fetch started before a command lands after it and repopulates the cache with pre-command data for a full TTL. Any new code path that starts a refresh must carry the generation through — see `Refresh`/`refresh`.
- **Overload sessions remember what each driver asked for** (`overload/wishes.go`): the amps and every value the app sent since, by `Vehicle.Target()`, stored in the `session_state` table. A request that the app did not send is the driver's. `Handler.Restore`, called by the monitor when there is room, raises cars that a session left low; it backs off up to an hour because asking keeps a car awake.
- **One car must never delay another**: cars are asked and lowered in parallel (`inParallel`), a 408 or 401 is not retried, and each Tesla request opens its own connection, because a kept one that died silently made every retry fail.
- **Files that cannot be read are never overwritten**: a damaged `system.json` or `vehicles.json` makes saves fail, and an invalid field or vehicle is ignored but kept in the file. An unreadable login fails closed (`Store.AuthUnreadable`).
- **Password checks are limited** (`api/security.go`, `slot`): unlimited bcrypt let a flood of logins starve overload protection. The last working login is recognised without bcrypt.
- **Energy monitor IP validation**: `POST /api/v1/test-energy-monitor` rejects loopback, link-local, multicast, and reserved IPs.
- **OAuth flow**: redirect URI is `https://tesla.nalgascorp.org/done.html` (cannot change). A reverse proxy serves the static `done.html`. `/auth/start` uses POST (not GET) to avoid leaking `client_secret` in logs. If the reverse proxy serves a static page instead of forwarding the callback, the dashboard's Step 4 has a manual-paste fallback that extracts the OAuth code/issuer from a pasted URL.
- **Onboarding completion is all-or-nothing**: Step 10 only flips `configured: true` after system config, vehicles, and auth all save successfully — a partial failure does not mark the app configured, so a stale status cache (not a real failure) is the usual cause of the wizard looping back to Step 1.
- **`Wake` goes direct to the Fleet API**, not through the proxy — waking needs no command signing, so it keeps working when the proxy is down. It uses the numeric `teslaVehicleId`; the VIN preference elsewhere exists only because the proxy rejects numeric ids on `/command/` paths.
- **`go install pkg@version` cannot build `teslamotors/vehicle-command`** — its `go.mod` has `replace` directives, which `go install` refuses. The Dockerfiles shallow-clone the pinned tag and `go build` from the module root instead. The version lives in `ARG VEHICLE_COMMAND_VERSION` (declared *inside* the builder stage — a pre-`FROM` ARG is out of scope after `FROM` and silently expands empty) and is overridable via `build.args` in `docker-compose.yaml`.
- **Auth coverage**: every route in `internal/api/api.go` names its guard; commands use `credentials`, which **fails closed** (403 when Basic Auth is unconfigured), so put any new command with physical-world effects (unlock, trunk) there. `auth/setup` and every change to settings or vehicles, `test-energy-monitor` included, require the current credentials once auth is configured; until then `allowWithoutLogin` refuses requests that a browser sends from another website (`corsOrigins: ["*"]` does not count). Reading (`/api/v1/status`, `GET /api/v1/config`, history) stays open to anyone who can reach port 8000. `TestEveryRouteIsProtectedAsListed` fails for a new route until its guard is listed there too.
- **`/overload` token is optional** (`overloadAuth`, off by default): `Authorization: Bearer <token>` or `?token=<token>`, only a SHA-256 hash is stored, and it fails closed if enabled without a usable hash. A new token is generated first and takes effect only on activation. Config GET/POST never returns the hash or changes it. The energy monitor cron calls the handler directly, so it needs no token.
- **`POST /api/v1/vehicles` with an existing VIN returns 409** unless the body sends `updateExisting: true` (only the setup wizard does); it never adds a duplicate.
- **The dashboard unlocks commands per tab** — `lib/authStore.ts` keeps `base64(user:pass)` in sessionStorage, `api/client.ts` attaches it as an `Authorization` header and clears it on any 401. `GET /api/v1/status` exposes `authEnabled` so the UI can lock the controls and explain why instead of firing requests that are guaranteed to fail.
- **Request validation answers are the ones FastAPI gave**, because the dashboard and other clients read them. `internal/api/testdata/fastapi_cases.json` was recorded from the Python backend, which no longer exists, so it cannot be recorded again. `internal/api/openapi.json` is kept by hand; a test compares its routes with the table.
- **The container runs as root** so that files written by earlier images stay writable.
- **Logging**: 10MB per file, 3 rotations (Docker logging driver `json-file`). Outside Docker the app also writes `tesla-smart-charger.log` (`TESLA_LOG_FILE`, empty for none), which starts again at 10 MB.
- **CORS**: wildcard origin (`*`) is incompatible with `allow_credentials=True` in browsers; credentials are only enabled when origins are explicitly listed (see `internal/api/cors.go`); they are read once, at start.

## Conventions

- Go: `gofmt`, `go vet` and `go tool staticcheck` must be clean. Inject the network, the clock and sleeping, so tests need neither (`internal/testkit`). Run tests in parallel and keep no global state.
- TypeScript: **single quotes, no semicolons**, 2-space indent (no Prettier is configured — match the surrounding files). `npx tsc --noEmit` must pass.
- React: function components, named exports, `interface Props` local to file, Tailwind classes inline.
- New components: look at existing ones for conventions first.
- Do **not** add comments to generated code.
- Do **not** commit unless explicitly asked.

## Dev commands

```sh
# Backend (run from backend/)
gofmt -l . && go vet ./... && go tool staticcheck ./...
./coverage.sh                                      # all tests with the race detector (gate: 90%)
go test ./internal/overload                        # one package
go test ./internal/overload -run TestName          # one test

# Frontend (run from dashboard/)
npm install
npm run dev             # Vite dev server, http://localhost:5173, proxies /api,/auth,/overload to :8000
npx tsc --noEmit         # typecheck
npm run build            # tsc -b && vite build -> dashboard/dist/
npm run lint             # eslint .

# Running the backend directly (without Docker)
go build -C backend -o ../bin/tesla-smart-charger ./cmd/tesla-smart-charger
./bin/tesla-smart-charger -m         # -m/--monitor enables the energy monitor
./bin/tesla-smart-charger vehicles   # print Tesla vehicles for configured accounts and exit

# Docs
uv run mkdocs build      # or: uv run mkdocs serve
```

Local full-stack dev without Docker: run the backend (`./bin/tesla-smart-charger -m`) and `cd dashboard && npm run dev` in separate terminals — no CORS config needed, Vite's dev proxy handles it. For Docker-based dev, copy `docker-compose.override.example.yml` to `docker-compose.override.yml` (git-ignored); it swaps in a live Vite server, builds the backend from the source at start, and puts `tesla-http-proxy` behind a `proxy` Compose profile so you can exercise onboarding Steps 1–4 without any certificates.

## Key files

| File | Purpose |
|---|---|
| `backend/internal/app/app.go` | Command line, wiring, background jobs, HTTP server and shutdown |
| `backend/internal/settings/` | Settings models; loads and atomically saves `config/system.json` + `vehicles.json` |
| `backend/internal/validate/` | Request and file validation with FastAPI's error answers |
| `backend/internal/tesla/` | Tesla API client (Fleet API + proxy) |
| `backend/internal/overload/` | Overload trigger, manual amps (`overload.go`) and the supervised session (`session.go`) |
| `backend/internal/monitor/` | Main meter polling and overload detection, source polling, token refresh |
| `backend/internal/meter/` | Shelly meters |
| `backend/internal/energy/` | Meter settings checks + the `energy` snapshot in the status API |
| `backend/internal/telemetry/` | Per-vehicle telemetry cache (TTLs, background refresh, generation-guarded invalidation) |
| `backend/internal/history/` | Overload sessions in SQLite |
| `backend/internal/api/api.go` | Route table with the guard of each route |
| `backend/internal/api/security.go` | Password hashing + the guards |
| `backend/internal/api/{status,config,vehicles,auth,oauth,pages}.go` | Route handlers |
| `dashboard/src/components/layout/Sidebar.tsx` | Left sidebar navigation |
| `dashboard/src/components/layout/MainLayout.tsx` | Layout wrapper |
| `dashboard/src/pages/Settings/index.tsx` | Settings page (all 4 cards) |
| `dashboard/src/pages/Vehicles/index.tsx` | Vehicles list + add/edit forms |
| `dashboard/src/pages/Onboarding/steps/` | 10-step onboarding wizard |
| `docker-compose.yaml` | Services: `tesla-smart-charger` (app) + `tesla-http-proxy`. Keygen is not a service — `Dockerfile.tesla-keygen` is built on demand for cert generation |
| `docs/quick-start.md` | End-user setup guide + full settings reference — read this for onboarding/config semantics not covered above |
