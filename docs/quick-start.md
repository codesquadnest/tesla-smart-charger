# Quick start

This guide walks you through installing and configuring Tesla Smart Charger v2.

## Prerequisites

- Home server or Raspberry Pi with Git and Docker installed.
- Shelly EM (or compatible energy monitor).
- A public HTTPS endpoint you control for hosting the Tesla public key and OAuth
  callback URL (e.g. a subdomain served by Nginx).
- A Tesla developer account and a registered Tesla application.
- One or more Tesla vehicles.

---

## 1. Tesla developer setup

### 1.1 Create a Tesla application

1. Go to [developer.tesla.com](https://developer.tesla.com) and log in.
2. Create a new application. You will need:
   - A **public hostname** where you can host the public key and callback URL.
   - A **callback URL** in the form `https://<your-domain>/auth/callback`
     (this should point to your running tesla-smart-charger instance or a
     reverse-proxy in front of it).
3. Copy the **Client ID** — you will enter it in the onboarding wizard.
4. Copy the **Client Secret** — needed only for the partner registration step
   below.

### 1.2 Generate keys

Tesla Fleet API requires a signed ECDH key pair.  The private key stays on your
server; the public key must be reachable at:

```
https://<your-domain>/.well-known/appspecific/com.tesla.3p.public-key.pem
```

**Option A — using Go (tesla-keygen):**

```bash
git clone --branch v0.4.1 https://github.com/teslamotors/vehicle-command.git
cd vehicle-command/cmd/tesla-keygen
go build ./...
./tesla-keygen -key-file private-key.pem -keyring-type file -output public-key.pem create
```

**Option B — using Docker (no Go required):**

```bash
docker build -f Dockerfile.tesla-keygen -t tesla-keygen:latest .
docker run --rm -v "$PWD/certs:/app/certs" --name tesla-keygen tesla-keygen:latest
sudo chown $USER:$USER certs/*
```

Copy the generated files into the `certs/` directory at the project root.

### 1.3 Register your app with Tesla (one-time partner step)

Obtain a partner access token, then register your domain with the Fleet API.
Replace the placeholders below with your actual values.

```bash
# 1 — get a partner token
curl -s -X POST \
  -H 'Content-Type: application/x-www-form-urlencoded' \
  --data-urlencode 'grant_type=client_credentials' \
  --data-urlencode "client_id=$CLIENT_ID" \
  --data-urlencode "client_secret=$CLIENT_SECRET" \
  --data-urlencode 'scope=openid offline_access user_data vehicle_device_data vehicle_cmds vehicle_charging_cmds' \
  --data-urlencode "audience=https://fleet-api.prd.eu.vn.cloud.tesla.com" \
  'https://fleet-auth.prd.vn.cloud.tesla.com/oauth2/v3/token' | jq -r .access_token

# 2 — register your domain
curl -s -X POST \
  -H "Authorization: Bearer $PARTNER_TOKEN" \
  -H 'Content-Type: application/json' \
  --data "{\"domain\": \"https://<your-domain>\"}" \
  https://fleet-api.prd.eu.vn.cloud.tesla.com/api/1/partner_accounts
```

> Change the Fleet API base URL for your region:
> - EU: `fleet-api.prd.eu.vn.cloud.tesla.com`
> - NA: `fleet-api.prd.na.vn.cloud.tesla.com`
> - AP: `fleet-api.prd.ap.vn.cloud.tesla.com`

### 1.4 Generate a TLS certificate for the HTTP proxy

The `tesla-http-proxy` sidecar needs a self-signed certificate.  Replace
`$PROXY_IP` with the LAN IP of your server.

```bash
export PROXY_IP=127.0.0.1

openssl req -x509 -nodes -newkey ec \
  -pkeyopt ec_paramgen_curve:secp521r1 \
  -pkeyopt ec_param_enc:named_curve \
  -subj '/CN=localhost' \
  -keyout certs/tls-key.pem \
  -out   certs/tls-cert.pem \
  -sha256 -days 3650 \
  -addext "subjectAltName = DNS:localhost, IP:$PROXY_IP" \
  -addext "extendedKeyUsage = serverAuth" \
  -addext "keyUsage = digitalSignature, keyCertSign, keyAgreement"
```

> Avoid the name `HTTPS_PROXY` here — it is a reserved environment variable that
> tools like `curl` interpret as a proxy to route requests through.

---

## 2. Start the stack

```bash
git clone https://github.com/codesquadnest/tesla-smart-charger.git
cd tesla-smart-charger

# Make sure certs/ contains: private-key.pem, public-key.pem, tls-key.pem, tls-cert.pem
docker compose up --build -d
```

The dashboard is served at `http://<server-ip>:8000`.

### Updating an existing install

**Coming from a version that kept the overload history inside the container?**
Copy it out before running any `docker compose up`, which recreates the
container and erases it:

```bash
mkdir -p data
sudo docker compose cp tesla-smart-charger:/app/tesla_smart_charger.db data/
ls -l data/tesla_smart_charger.db
```

Do not continue until the last command shows the file, unless the copy reported
that the container has no such file (there is no history yet). Skip these steps
if `data/tesla_smart_charger.db` already exists, because the copy would
overwrite it.

**Is there a `docker-compose.override.yml`?** Older examples of it start the
backend with Python, which is gone, and then the app does not start and nothing
protects your home. Delete it on a server. For development, copy the
[current example](#7-local-development) again.

Then update. On a small server the first build takes several minutes, and 1 GB
of memory may need swap space:

```bash
git pull
docker compose up -d --build
```

`--build` is required, not optional: both services are built from source and
the React dashboard is compiled *into* the app image, so `docker compose up -d`
on its own keeps serving the old bundle.

Your `config/`, `data/` and `certs/` directories carry over untouched. After
updating, note that the new manual
[vehicle controls](#vehicle-controls) stay locked until you enable Basic Auth.

---

## 3. Onboarding wizard

On first access the dashboard displays a **10-step setup wizard**.  No manual
JSON editing is needed.

| Step | What you configure |
|------|-------------------|
| 1 — Welcome | Overview |
| 2 — Region & Voltage | Tesla Fleet API region (EU / NA / AP) and grid voltage |
| 3 — Tesla Application | Client ID, Client Secret, OAuth redirect URI, and HTTP proxy URL (where `tesla-http-proxy` is reachable) |
| 4 — Authorize | Opens Tesla sign-in in a popup; tokens are captured automatically. If your reverse proxy serves a static callback page instead of forwarding to the backend, paste the callback URL manually or use the hash-fallback method |
| 5 — Select Vehicles | Pick which vehicles from your Tesla account to manage |
| 6 — Charger Settings | Per-vehicle max/min charge amps |
| 7 — Energy Monitor | Shelly EM IP address and type — "Test connection" probes the device through the backend (no CORS issues). Choose the main meter's channels and, optionally, add [solar and battery meters](energy-sources.md). These settings are checked when you press *Continue* |
| 8 — Circuit & Strategy | Home circuit limit, overload strategy (proportional or priority) |
| 9 — Security | HTTP Basic Auth. Optional, but the manual vehicle controls stay locked until you enable it — see [Vehicle controls](#vehicle-controls). You can also require a token for [`/overload`](#overload-endpoint) |
| 10 — Done | Review and apply — config is written to `config/system.json` and `config/vehicles.json`. If you asked for an overload token, it is shown here once |

After the wizard completes the application is fully operational.

If setup stops halfway, open the dashboard and carry on. Applying again updates
vehicles that were already added instead of adding them twice, and keeps their
saved limits unless you change them. Passwords and the Tesla sign-in are not kept
when the page reloads, so you have to enter them again before applying.

---

## 4. Settings reference

These settings can be changed after onboarding via the dashboard **Settings** page (`GET /api/v1/config`) or directly in `config/system.json`.

### System

| Setting | Description |
|---------|-------------|
| `region` | Tesla Fleet API region: `eu`, `na`, or `ap`. Matches your vehicle's market. |
| `voltage` | Home grid voltage (V). Used to convert power (watts) to current (amps). |
| `hostIp` | Kept for older clients; the app does not use it. |
| `apiPort` | Kept for older clients. The port is set with `-p`, or in `docker-compose.yaml`. |

### Energy Monitor

| Setting | Description |
|---------|-------------|
| `energyMonitorType` | Hardware model. Currently only `shelly_em` is supported. |
| `energyMonitorIp` | IP address or hostname of the energy monitor on the local network. Do not add a port or path: `host:port` is refused, because the app always uses port 80. |
| `energyMonitorChannels` | Meter channels added together as the home's grid draw, counting from 0. Default `[0, 1]`. Leave out any channel whose clamp is on a solar or battery circuit. |
| `solarSource`, `batterySource` | Optional, display-only meters. See [Solar and home battery](energy-sources.md). |

### Circuit & Strategy

| Setting | Description |
|---------|-------------|
| `homeMaxAmps` | Main breaker or circuit limit (A). Total consumption will not be allowed to exceed this. |
| `overloadStrategy` | How to distribute load reduction: `proportional` (all vehicles equally) or `priority` (lowest-priority vehicle first). |
| `sleepTimeSecs` | Seconds between adjustment steps during an overload event. Lower values react faster but may cause more API calls. |
| `downStepPercentage` | First-response factor when overload is detected (0.1–1.0). Current charge amps are multiplied by this (e.g. 0.5 = halve). |
| `upStepPercentage` | Factor used when ramping charge back up after overload clears (0.0–1.0). Applied to the amp range (max - min). |
| `maxSessionDuration` | Maximum seconds a supervised overload session can run before automatically ending. If the car is still at lower amps by then, they are raised again once the home has room. |

### Per-Vehicle (configured in `config/vehicles.json`)

| Setting | Description |
|---------|-------------|
| `chargerMaxAmps` | Maximum charging current (A) for this vehicle. The handler will not exceed this. |
| `chargerMinAmps` | Minimum charging current (A). The handler will not reduce below this. |
| `priority` | Overload priority (1 = highest). Higher numbers are reduced first in priority mode. |

### Security

| Setting | Description |
|---------|-------------|
| `auth.enabled` | Enable HTTP Basic Auth. Required for the manual vehicle controls — see [Vehicle controls](#vehicle-controls). Also required to change settings and vehicles once it is on. Reading stays open. |
| `auth.username` | Basic Auth username. ASCII only, without a colon. |
| `auth.passwordHash` | Stored password hash (never returned by the API). |
| `overloadAuth.enabled` | Require a token for `/overload`. Off by default. See [Overload endpoint](#overload-endpoint). |
| `overloadAuth.tokenHash` | SHA-256 of the token (never returned by the API). Turn the token on in the dashboard rather than here. If `enabled` is `true` without a valid hash, every call is refused. |

> **Warning:** Once it is on, Basic Auth covers the vehicle commands (see the
> table under [Vehicle controls](#vehicle-controls)) and every change to
> vehicles, settings, credentials and the overload token. Anyone who can reach
> the API port can still read the status, the settings and the history, and use
> `/overload` unless you require a token for it. Keep the app on a trusted
> network — enabling Basic Auth is not a substitute for that.
>
> With Basic Auth off, anyone on your network can change the settings. Other
> websites cannot: the app refuses changes that a browser sends from another
> address. If you open the dashboard over plain HTTP through a reverse proxy
> that changes the `Host` header, let it keep that header, or add the address of
> the dashboard to `corsOrigins` in `config/system.json` and restart the app.

The app removes the access of other users of the computer to `system.json` and
`vehicles.json` when it starts, because they hold the Tesla tokens and the login.

---

## Overload endpoint

`GET /overload` starts an overload session, which reduces charging. The app's
own energy monitor does not need it. It is there for other devices, such as a
second meter, and for testing by hand.

It is open by default. To require a token, use **Settings → Overload endpoint →
Require a token**, or tick the option in step 9 of the setup wizard:

1. The app generates a token and shows it **once**. Copy it.
2. Press the confirm button. Only then does the token take effect.
3. Add the token to every device that calls `/overload`.

Send the token in either form:

```sh
curl -H "Authorization: Bearer YOUR_TOKEN" http://<server-ip>:8000/overload
curl "http://<server-ip>:8000/overload?token=YOUR_TOKEN"
```

Use the second form for callers that can only open a URL, such as Shelly
webhooks. Prefer the header where you can: the app removes the token from its own
logs, but a reverse proxy, a browser's history or the calling device may keep the
full URL.

| Status | Meaning |
|---|---|
| `200` | A session was started. |
| `202` | The call was accepted but no session was started. The message says why. |
| `401` | The token is missing or wrong, or no usable token is stored. |

The token protects only this endpoint. The configuration API has no login, so
someone on your network could still cause a session by lowering `homeMaxAmps`.

### Replacing or turning off the token

Both are in **Settings → Overload endpoint**. A new token replaces the current
one when you confirm it, and the old one stops working at that moment.

- With Basic Auth on, sign in. You do not need the current token.
- With Basic Auth off, you need the current token. You also need it to turn on
  Basic Auth, because the new credentials could then be used to replace it.

### Going back to an older version

Versions without this feature ignore the token, so `/overload` is open while one
runs. They also delete the token from `config/system.json` the next time they save
settings, and `/overload` then stays open after you upgrade again. Back up
`config/` before you downgrade. After upgrading again, restore `overloadAuth` from
the backup, or generate a new token and update every device that calls
`/overload`.

### Lost overload token

With Basic Auth on, sign in and generate a new one. With Basic Auth off:

1. Stop the app.
2. In `config/system.json`, set `enabled` under `overloadAuth` to `false`.
3. Start the app. `/overload` is now open. Generate a new token in Settings.

---

## Vehicle controls

The dashboard can wake a car, control charging, climate, locks, Sentry Mode and
lights, and force a telemetry refetch. These change your car's physical state,
so they always require authentication and **fail closed**: with Basic Auth
switched off the endpoints refuse the request rather than allowing it. The car
needs a VIN; add a missing one under **Vehicles → Edit**.

| Endpoint | Effect |
|---|---|
| `POST /api/v1/vehicles/{id}/wake` | Asks Tesla to wake the car. Returns `202` as soon as Tesla accepts — the car takes a few more seconds to come online. |
| `POST /api/v1/vehicles/{id}/charge-limit` | Sets the target state of charge. Body: `{"percent": 50-100}`. |
| `POST /api/v1/vehicles/{id}/refresh` | Drops cached telemetry and refetches in the background. Returns `202`; fresh data arrives on a later poll. |
| `POST /api/v1/vehicles/{id}/charge/start`<br>`POST /api/v1/vehicles/{id}/charge/stop` | Starts or stops charging. |
| `POST /api/v1/vehicles/{id}/charge-amps` | Sets the charging amps. Body: `{"amps": 16}`, a whole number between the vehicle's `chargerMinAmps` and `chargerMaxAmps`. Refused with `409` during an overload session, and for a disabled vehicle. |
| `POST /api/v1/vehicles/{id}/charge-port/open`<br>`POST /api/v1/vehicles/{id}/charge-port/close` | Opens or closes the charge port. |
| `POST /api/v1/vehicles/{id}/climate/start`<br>`POST /api/v1/vehicles/{id}/climate/stop` | Starts or stops climate preconditioning. |
| `POST /api/v1/vehicles/{id}/doors/lock`<br>`POST /api/v1/vehicles/{id}/doors/unlock` | Locks or unlocks the car. |
| `POST /api/v1/vehicles/{id}/sentry-mode` | Turns Sentry Mode on or off. Body: `{"on": true}`. |
| `POST /api/v1/vehicles/{id}/flash-lights` | Flashes the headlights. |

> **Warning:** These credentials can unlock the car. Basic Auth sends them with
> every request, so use HTTPS if the connection leaves your home network, and
> pick a strong password.

### Manual amps and overload protection

- During an overload session, manual amps are refused.
- Once consumption is back under the limit, the session raises the amps step by
  step, up to what each car was set to. The cars share the room that is left, and
  1 A stays free, so raising them does not cause the next overload.
- If a session ends before that, for example because the overload lasts long or
  the energy monitor cannot be read, the app remembers the amps and raises them
  later. It also remembers them over a restart. A car that is not charging then is
  asked again at growing intervals, up to an hour.
- Amps that you set in the vehicle app replace the remembered ones. The one
  exception is a value that the session itself had set: the app cannot tell the
  two apart, so it raises the car again. Set the amps in the dashboard instead.
- Outside a session, a manual value can still push the house over
  `homeMaxAmps`. The energy monitor then starts a session and lowers it, but
  never below the vehicle's `chargerMinAmps`. If the house is still over the
  limit at that point, the session ends and nothing more is reduced.
- Nothing lowers it if the energy monitor is off or cannot be read. The
  dashboard warns you when there is no reading, and the API answers with
  `"overloadProtection": false`.
- Disabled vehicles are not covered by overload handling, so their amps cannot
  be set here.

### Enabling them

1. **Settings → Security → Edit**, tick *Enable Basic Auth*, set a username and
   password, and save.
2. On the **Dashboard**, a sign-in panel appears above the vehicle cards. Enter
   the same credentials to unlock the controls.

Credentials are held for that browser tab only and cleared when you close it,
so each new tab signs in again. Use the **Lock** button to sign out early.

Once Basic Auth is on, changing or switching it off needs the current
credentials.

### Lost or unusable credentials

> **Upgrading?** Usernames and passwords with accented or other non-ASCII
> characters, usernames with a colon, and passwords over 72 characters can no
> longer be saved, because they never worked for signing in to the controls. If
> yours is one of these, you now have to reset it as described below. You could
> previously overwrite it in Settings without signing in.

1. Stop the app.
2. In `config/system.json`, set `enabled` under `auth` to `false`.
3. Start the app and set new credentials under **Settings → Security**. Do this
   straight away: until then, anyone who can reach the app can set them. If you
   use an [overload token](#overload-endpoint), you are asked for it here.

Leaving Basic Auth off is a supported choice — the energy monitor and automatic
overload handling work exactly the same either way. You simply get no manual
controls, and each card shows *Controls locked*.

### Responses you may see

| Status | Meaning |
|---|---|
| `403` | Basic Auth is not enabled — nothing to sign in to. Turn it on in Settings. |
| `401` | Missing or wrong credentials. |
| `409` | The car refused the command, usually because it is asleep. Wake it and retry. For charging amps, also returned while an overload session is active. |
| `504` | The car did not answer in time — normal when it is asleep. |

---

## 5. Directory layout

```
tesla-smart-charger/
├── config/
│   ├── system.json     ← system-wide settings (written by wizard)
│   └── vehicles.json   ← per-vehicle credentials & settings (written by wizard)
├── data/               ← SQLite event database
└── certs/              ← TLS + vehicle command keys
```

These directories are mounted as Docker volumes so data survives container
rebuilds.

---

## 5. Running the energy monitor

The energy monitor (Shelly EM poller) is enabled by the `-m` / `--monitor` flag.

- **Docker:** it is **already enabled** — the image's default command is
  `tesla-smart-charger --monitor --verbose`, so no action is needed.
- **Running without Docker:** pass the flag yourself:

  ```bash
  ./bin/tesla-smart-charger -m
  ```

When consumption exceeds `homeMaxAmps`, the monitor triggers overload handling
directly (throttling charging vehicles); no internal HTTP call is made.

---

## 6. Stopping the stack

```bash
docker compose down
```

---

## 7. Local development

A `docker-compose.override.example.yml` is included for rapid development.  It
replaces the static dashboard bundle with a live Vite dev server (port 5173)
and builds the Go backend from the source when it starts; after changing the
backend run `docker compose restart tesla-smart-charger`.  Copy it to the (git-ignored)
`docker-compose.override.yml`, which Compose then merges automatically:

```bash
cp docker-compose.override.example.yml docker-compose.override.yml
docker compose up       # backend + dashboard only — no certs needed
# Dashboard hot-reload: http://localhost:5173
# API:                  http://localhost:8000
```

The dev override puts `tesla-http-proxy` behind a **`proxy` profile**, so it is
**not started by default** — you can build the UI and walk through onboarding
Steps 1–4 with no certificates at all. When you need the proxy (Step 5 onward),
generate certs into `certs/` (see [§1.2](#12-generate-keys) and
[§1.4](#14-generate-a-tls-certificate-for-the-http-proxy)) and start it too:

```bash
docker compose --profile proxy up
```

> Requires Docker Compose ≥ 2.24 (for the `!reset` tag used to drop the proxy
> dependency in dev).

Or run the services separately without Docker (needs Go 1.26 or later):

```bash
# Terminal 1 — backend, started in the repository folder
go build -C backend -o ../bin/tesla-smart-charger ./cmd/tesla-smart-charger
./bin/tesla-smart-charger -m

# Terminal 2 — dashboard
cd dashboard
npm install
npm run dev             # http://localhost:5173
```

Vite proxies `/api`, `/auth`, and `/overload` to the backend, so no CORS
configuration is needed during development. The proxy target defaults to
`http://localhost:8000` and can be overridden with the `VITE_API_PROXY_TARGET`
environment variable — the `docker-compose.override.yml` sets it to
`http://tesla-smart-charger:8000` so the dashboard container reaches the backend
container (inside Docker, `localhost` would point at the dashboard container
itself).

---

## 8. Troubleshooting

### `tesla-http-proxy` keeps restarting — `open /app/certs/private-key.pem: no such file or directory`

The proxy can't find its certificates. It needs **four** files in `certs/`:
`private-key.pem`, `public-key.pem` (see [§1.2](#12-generate-keys)) and
`tls-key.pem`, `tls-cert.pem` (see [§1.4](#14-generate-a-tls-certificate-for-the-http-proxy)).
Generate all four, then `docker compose up -d tesla-http-proxy`. Certificates are
**not** committed to the repo, so they must be generated on each host that runs
the stack.

In **dev**, you can avoid this entirely: the dev override keeps the proxy behind
the `proxy` profile, so `docker compose up` starts backend + dashboard only (no
certs needed). Add `--profile proxy` once you need the proxy — see
[§7](#7-local-development).

### The dashboard says that `system.json` or `vehicles.json` cannot be read

The file is damaged, for example by a mistake in a manual edit. The app then uses
default settings, refuses commands and changes, and never writes to that file, so
nothing in it is lost. Correct the file, or delete it to start over, and run
`docker compose restart tesla-smart-charger`. If only one value is invalid, the
rest of the file is still used and the dashboard names the value.

### After updating, the container stops with `exec: "python": executable file not found`

Your `docker-compose.override.yml` was copied from an older example, which ran the
backend with Python. Delete the file on a server, or copy the
[current example](#7-local-development) again for development, and run
`docker compose up -d --build`.

### Dashboard shows `502` / `/api/v1/status` fails, and onboarding "refreshes" every ~10s

The dashboard polls `GET /api/v1/status` every 10 seconds; a `502` means the
browser (or Vite's dev proxy) can't reach the backend on port `8000`.

- **Production:** confirm the `tesla-smart-charger` container is up and healthy
  (`docker compose ps`, `docker compose logs tesla-smart-charger`).
- **Dev (Vite in its own container):** ensure `VITE_API_PROXY_TARGET` points at
  the backend **service** (`http://tesla-smart-charger:8000`), not `localhost` —
  see [§7](#7-local-development). `localhost:8000` inside the dashboard container
  is the dashboard itself.

### `GET /` returns `503 — Dashboard not built`

The backend serves the compiled dashboard from `dashboard/dist/`. Build it
(`cd dashboard && npm install && npm run build`) or use Docker, which builds it
automatically. Without a build there is no SPA to serve.

### Onboarding never finishes / keeps returning to Step 1

Onboarding is only marked complete after **all** of Step 10's writes succeed
(system config → vehicles → auth → `configured: true`). If Step 10 shows an
error, fix that cause and re-apply — the app intentionally does not mark itself
configured on a partial save. A transient status-fetch failure alone no longer
forces you back into the wizard.

If clicking "Go to Dashboard" redirects back to `/onboarding`, the status query
may still return stale cached data. The fix awaits the refetch before navigating
— rebuild the dashboard image if you're on an older build.

### Authorisation popup shows a static page or "Not Found"

Your reverse proxy may serve a static file for the callback URL instead of
forwarding to the backend. When the popup cannot reach
`/auth/callback` on the backend, Step 4 provides a **manual paste** fallback:
copy the callback URL from the popup's address bar, paste it into the input
field, and click "Verify". The backend extracts the OAuth code and issuer
from the URL and completes the exchange.

### Tesla sign-in works but vehicle data / commands fail (proxy is up)

Getting tokens (Step 4) talks to Tesla directly, but reading vehicle data and
sending charge commands go through `tesla-http-proxy`, which requires your
**public key to be hosted** at
`https://<your-domain>/.well-known/appspecific/com.tesla.3p.public-key.pem` and
your **domain registered** with the Fleet API — see
[§1.2](#12-generate-keys) and [§1.3](#13-register-your-app-with-tesla-one-time-partner-step).
