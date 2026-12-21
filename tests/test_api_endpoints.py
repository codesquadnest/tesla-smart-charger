"""
Integration-level tests for FastAPI endpoints.

Each test creates its own isolated AppConfig backed by a temporary directory,
injects it directly into the route modules (bypassing __main__.py startup), and
uses FastAPI's TestClient for HTTP calls.  No real Tesla API or DB calls are made.
"""

from pathlib import Path

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

from tesla_smart_charger import constants, security
from tesla_smart_charger.app_config import AppConfig
from tesla_smart_charger.routes import (
    auth_routes,
    config_routes,
    history_routes,
    status_routes,
    vehicle_routes,
)

# ─── Helpers ──────────────────────────────────────────────────────────────────


def _make_app(tmp_path: Path) -> tuple[FastAPI, AppConfig]:
    """Build a minimal FastAPI app wired to a fresh AppConfig in tmp_path."""
    app_cfg = AppConfig(str(tmp_path / "config"))
    # Prevent migration from picking up the project-root config.json
    app_cfg._legacy_file = tmp_path / "no_legacy.json"
    app_cfg.load()

    app = FastAPI()

    security.init(app_cfg)
    config_routes.init(app_cfg)
    vehicle_routes.init(app_cfg)
    auth_routes.init(app_cfg)
    status_routes.init(
        app_cfg,
        monitor_active_fn=lambda: False,
        overload_active_fn=lambda: False,
    )

    app.include_router(status_routes.router)
    app.include_router(config_routes.router)
    app.include_router(vehicle_routes.router)
    app.include_router(auth_routes.router)
    app.include_router(history_routes.router)

    return app, app_cfg


# ─── GET /api/v1/status ───────────────────────────────────────────────────────


def test_status_returns_200(tmp_path: Path) -> None:
    """GET /api/v1/status returns 200 with the expected top-level fields."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app, raise_server_exceptions=True)

    r = client.get("/api/v1/status")
    assert r.status_code == 200
    body = r.json()
    assert "configured" in body
    assert "homeMaxAmps" in body
    assert "vehicles" in body
    assert isinstance(body["vehicles"], list)


def test_status_configured_false_by_default(tmp_path: Path) -> None:
    """A freshly created AppConfig reports configured=False."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    r = client.get("/api/v1/status")
    assert r.json()["configured"] is False


def test_status_reports_auth_disabled_by_default(tmp_path: Path) -> None:
    """The dashboard locks its command controls off this flag, so it must be honest."""
    app, _ = _make_app(tmp_path)

    assert TestClient(app).get("/api/v1/status").json()["authEnabled"] is False


def test_status_reports_auth_enabled_once_configured(tmp_path: Path) -> None:
    """The flag flips only when a username *and* password hash are both stored."""
    app, app_cfg = _make_app(tmp_path)
    client = TestClient(app)

    app_cfg.update_system(
        {"auth": {"enabled": True, "username": "u", "passwordHash": ""}}
    )
    assert client.get("/api/v1/status").json()["authEnabled"] is False

    app_cfg.update_system({"auth": {"passwordHash": security.hash_password("pw")}})
    assert client.get("/api/v1/status").json()["authEnabled"] is True


def test_status_reports_auth_disabled_with_blank_username(tmp_path: Path) -> None:
    """Enabled + passwordHash but no username must not report auth as usable."""
    app, app_cfg = _make_app(tmp_path)
    client = TestClient(app)

    app_cfg.update_system(
        {
            "auth": {
                "enabled": True,
                "username": "",
                "passwordHash": security.hash_password("pw"),
            }
        }
    )

    assert client.get("/api/v1/status").json()["authEnabled"] is False


def test_status_monitor_and_overload_flags(tmp_path: Path) -> None:
    """Status reflects the injected monitor_active_fn/overload_active_fn callbacks."""
    app_cfg = AppConfig(str(tmp_path / "config"))
    app_cfg._legacy_file = tmp_path / "no_legacy.json"
    app_cfg.load()

    app = FastAPI()
    status_routes.init(
        app_cfg, monitor_active_fn=lambda: True, overload_active_fn=lambda: True
    )
    app.include_router(status_routes.router)

    client = TestClient(app)
    body = client.get("/api/v1/status").json()
    assert body["monitorActive"] is True
    assert body["overloadActive"] is True


# ─── GET /api/v1/config ───────────────────────────────────────────────────────


def test_get_config_returns_200(tmp_path: Path) -> None:
    """GET /api/v1/config returns 200 and never leaks the password hash."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    r = client.get("/api/v1/config")
    assert r.status_code == 200
    body = r.json()
    assert "homeMaxAmps" in body
    assert "voltage" in body
    # Password hash must NOT be in the response
    auth = body.get("auth", {})
    assert "passwordHash" not in auth


def test_post_config_updates_field(tmp_path: Path) -> None:
    """POST /api/v1/config updates and persists a single field."""
    app, app_cfg = _make_app(tmp_path)
    client = TestClient(app)

    r = client.post("/api/v1/config", json={"homeMaxAmps": 55.0})
    assert r.status_code == 200
    assert r.json()["homeMaxAmps"] == 55.0
    # Persisted
    assert app_cfg.system.homeMaxAmps == 55.0


def test_post_config_empty_body_returns_400(tmp_path: Path) -> None:
    """POST /api/v1/config with no fields to update returns 400."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    r = client.post("/api/v1/config", json={})
    assert r.status_code == 400


def test_post_config_invalid_field_ignored(tmp_path: Path) -> None:
    """Unknown fields are ignored (Pydantic strips them)."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    # Only send an unknown key — should be treated as empty update
    r = client.post("/api/v1/config", json={"nonexistentField": "foo"})
    assert r.status_code == 400


# ─── Vehicle CRUD ─────────────────────────────────────────────────────────────


VEHICLE_PAYLOAD = {
    "name": "Model Y",
    "vin": "5YJYGDEE1MF000001",
    "teslaVehicleId": "777",
    "teslaAccessToken": "at_test",
    "teslaRefreshToken": "rt_test",
    "teslaHttpProxy": "http://localhost:4443",
    "teslaClientId": "cid_test",
    "chargerMaxAmps": 32.0,
    "chargerMinAmps": 6.0,
    "priority": 1,
    "enabled": True,
}


def test_list_vehicles_empty(tmp_path: Path) -> None:
    """GET /api/v1/vehicles returns an empty list for a fresh config."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    r = client.get("/api/v1/vehicles")
    assert r.status_code == 200
    assert r.json() == []


def test_add_vehicle_returns_201(tmp_path: Path) -> None:
    """POST /api/v1/vehicles creates a vehicle and redacts its tokens."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    r = client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD)
    assert r.status_code == 201
    body = r.json()
    assert body["name"] == "Model Y"
    # Tokens should be redacted in the response
    assert body["teslaAccessToken"] == "***"
    assert body["teslaRefreshToken"] == "***"
    assert "id" in body


def test_get_vehicle_by_id(tmp_path: Path) -> None:
    """GET /api/v1/vehicles/{id} returns the matching vehicle."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    vid = client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD).json()["id"]
    r = client.get(f"/api/v1/vehicles/{vid}")
    assert r.status_code == 200
    assert r.json()["id"] == vid


def test_get_vehicle_not_found_returns_404(tmp_path: Path) -> None:
    """GET /api/v1/vehicles/{id} returns 404 for an unknown id."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    r = client.get("/api/v1/vehicles/no-such-id")
    assert r.status_code == 404


def test_patch_vehicle(tmp_path: Path) -> None:
    """PATCH /api/v1/vehicles/{id} updates the given field."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    vid = client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD).json()["id"]
    r = client.patch(f"/api/v1/vehicles/{vid}", json={"chargerMaxAmps": 16.0})
    assert r.status_code == 200
    assert r.json()["chargerMaxAmps"] == 16.0


def test_patch_vehicle_empty_body_returns_400(tmp_path: Path) -> None:
    """PATCH /api/v1/vehicles/{id} with no fields to update returns 400."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    vid = client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD).json()["id"]
    r = client.patch(f"/api/v1/vehicles/{vid}", json={})
    assert r.status_code == 400


def test_delete_vehicle(tmp_path: Path) -> None:
    """DELETE /api/v1/vehicles/{id} removes the vehicle."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    vid = client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD).json()["id"]
    r = client.delete(f"/api/v1/vehicles/{vid}")
    assert r.status_code == 200

    r2 = client.get(f"/api/v1/vehicles/{vid}")
    assert r2.status_code == 404


def test_delete_vehicle_not_found_returns_404(tmp_path: Path) -> None:
    """DELETE /api/v1/vehicles/{id} returns 404 for an unknown id."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    r = client.delete("/api/v1/vehicles/no-such-id")
    assert r.status_code == 404


def test_vehicles_persist_across_reload(tmp_path: Path) -> None:
    """Vehicles written via POST should survive a fresh AppConfig load."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD)

    app2_cfg = AppConfig(str(tmp_path / "config"))
    app2_cfg._legacy_file = tmp_path / "no_legacy.json"
    app2_cfg.load()
    assert len(app2_cfg.vehicles) == 1
    assert app2_cfg.vehicles[0].name == "Model Y"


# ─── Auth setup / verify ──────────────────────────────────────────────────────


def test_auth_setup_enable(tmp_path: Path) -> None:
    """POST /api/v1/auth/setup enables auth and stores a password hash."""
    app, app_cfg = _make_app(tmp_path)
    client = TestClient(app)

    r = client.post(
        "/api/v1/auth/setup",
        json={"enabled": True, "username": "admin", "password": "secret"},
    )
    assert r.status_code == 200
    assert app_cfg.system.auth.enabled is True
    assert app_cfg.system.auth.username == "admin"
    assert app_cfg.system.auth.passwordHash != ""


def test_auth_setup_enable_missing_password_returns_400(tmp_path: Path) -> None:
    """Enabling auth without a password returns 400."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    r = client.post("/api/v1/auth/setup", json={"enabled": True, "username": "admin"})
    assert r.status_code == 400


def test_auth_verify_no_auth_always_valid(tmp_path: Path) -> None:
    """POST /api/v1/auth/verify is always valid when auth is disabled."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    r = client.post(
        "/api/v1/auth/verify", json={"username": "anyone", "password": "whatever"}
    )
    assert r.status_code == 200
    assert r.json()["valid"] is True


def test_auth_verify_correct_credentials(tmp_path: Path) -> None:
    """POST /api/v1/auth/verify accepts the correct username/password."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    client.post(
        "/api/v1/auth/setup",
        json={"enabled": True, "username": "admin", "password": "correctpassword"},
    )
    r = client.post(
        "/api/v1/auth/verify", json={"username": "admin", "password": "correctpassword"}
    )
    assert r.status_code == 200
    assert r.json()["valid"] is True


def test_auth_verify_wrong_password_returns_401(tmp_path: Path) -> None:
    """POST /api/v1/auth/verify rejects an incorrect password."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    client.post(
        "/api/v1/auth/setup",
        json={"enabled": True, "username": "admin", "password": "correctpassword"},
    )
    r = client.post(
        "/api/v1/auth/verify", json={"username": "admin", "password": "wrongpassword"}
    )
    assert r.status_code == 401


def test_auth_disable(tmp_path: Path) -> None:
    """POST /api/v1/auth/setup can disable auth after enabling it."""
    app, app_cfg = _make_app(tmp_path)
    client = TestClient(app)

    # Enable first, then disable
    client.post(
        "/api/v1/auth/setup",
        json={"enabled": True, "username": "admin", "password": "s3cr3t"},
    )
    r = client.post(
        "/api/v1/auth/setup", json={"enabled": False}, auth=("admin", "s3cr3t")
    )
    assert r.status_code == 200
    assert app_cfg.system.auth.enabled is False


OWNER = ("owner", "owner-password")


def _client_with_auth(tmp_path: Path) -> tuple[TestClient, AppConfig, str]:
    """Return a client for an app with one vehicle and Basic Auth configured."""
    app, app_cfg = _make_app(tmp_path)
    client = TestClient(app)
    vid = client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD).json()["id"]
    r = client.post(
        "/api/v1/auth/setup",
        json={"enabled": True, "username": OWNER[0], "password": OWNER[1]},
    )
    assert r.status_code == 200
    return client, app_cfg, vid


@pytest.mark.parametrize("auth", [None, ("owner", "guess"), ("x", "y")])
@pytest.mark.parametrize(
    "body",
    [{"enabled": True, "username": "x", "password": "y"}, {"enabled": False}],
)
def test_auth_setup_needs_the_current_credentials(
    tmp_path: Path, body: dict, auth: tuple[str, str] | None
) -> None:
    """Nobody can replace or switch off credentials they do not hold."""
    client, app_cfg, _ = _client_with_auth(tmp_path)
    before = app_cfg.system.auth

    r = client.post("/api/v1/auth/setup", json=body, auth=auth)

    assert r.status_code == 401
    assert app_cfg.system.auth == before


def test_auth_setup_changes_credentials_with_the_current_ones(tmp_path: Path) -> None:
    """The owner can change the password, after which the old one stops working."""
    client, _, vid = _client_with_auth(tmp_path)
    body = {"enabled": True, "username": "owner", "password": "new-password"}

    assert client.post("/api/v1/auth/setup", json=body, auth=OWNER).status_code == 200
    path = f"/api/v1/vehicles/{vid}"
    assert client.patch(path, json={"name": "A"}, auth=OWNER).status_code == 401
    new = ("owner", "new-password")
    assert client.patch(path, json={"name": "A"}, auth=new).status_code == 200


@pytest.mark.parametrize(
    ("username", "password"),
    [
        ("owner", "pässword"),
        ("öwner", "password"),
        ("a:b", "password"),
        ("a", "x" * 73),
    ],
)
def test_auth_setup_rejects_credentials_that_cannot_sign_in(
    tmp_path: Path, username: str, password: str
) -> None:
    """Saving credentials Basic Auth cannot carry would lock the owner out."""
    app, app_cfg = _make_app(tmp_path)

    r = TestClient(app).post(
        "/api/v1/auth/setup",
        json={"enabled": True, "username": username, "password": password},
    )

    assert r.status_code == 400
    assert app_cfg.system.auth.enabled is False


def test_vehicle_changes_need_credentials_once_configured(tmp_path: Path) -> None:
    """Adding, editing and removing vehicles are refused without signing in."""
    client, app_cfg, vid = _client_with_auth(tmp_path)
    path = f"/api/v1/vehicles/{vid}"
    before = app_cfg.vehicles[0]

    responses = [
        client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD),
        client.patch(path, json={"teslaHttpProxy": "https://evil.example"}),
        client.delete(path),
    ]

    assert [r.status_code for r in responses] == [401, 401, 401]
    assert app_cfg.vehicles == [before]


def test_vehicle_changes_work_with_credentials(tmp_path: Path) -> None:
    """Signing in restores add, edit and remove; reading never needed it."""
    client, _, vid = _client_with_auth(tmp_path)
    path = f"/api/v1/vehicles/{vid}"

    assert client.get(path).status_code == 200
    assert client.patch(path, json={"name": "A"}, auth=OWNER).status_code == 200
    assert client.delete(path, auth=OWNER).status_code == 200
    r = client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD, auth=OWNER)
    assert r.status_code == 201


# ─── GET /api/v1/history ──────────────────────────────────────────────────────


def test_history_returns_200_with_in_memory_db(tmp_path: Path) -> None:
    """History endpoint should succeed even with an in-memory/new SQLite DB."""
    db_path = str(tmp_path / "test.db")
    original_db_type = constants.DB_TYPE
    original_db_path = constants.DB_FILE_PATH

    constants.DB_TYPE = "sqlite"
    constants.DB_FILE_PATH = db_path

    try:
        app, _ = _make_app(tmp_path)
        client = TestClient(app)

        r = client.get("/api/v1/history")
        assert r.status_code == 200
        body = r.json()
        assert "data" in body
        assert "count" in body
        assert body["data"] == []
    finally:
        constants.DB_TYPE = original_db_type
        constants.DB_FILE_PATH = original_db_path


# ─── OAuth callback HTML ─────────────────────────────────────────────────────


def test_auth_callback_invalid_state_returns_html_error(tmp_path: Path) -> None:
    """Bad state should return 200 HTML page with error payload (not a JSON 400)."""
    app, _ = _make_app(tmp_path)
    client = TestClient(app)

    r = client.get("/auth/callback?code=abc&state=invalid_state")
    assert r.status_code == 200
    assert "text/html" in r.headers["content-type"]
    assert "tesla-auth-callback" in r.text
    assert "Invalid or expired" in r.text


# ─── Adding a missing VIN ─────────────────────────────────────────────────────


def test_missing_vin_can_be_added(tmp_path: Path) -> None:
    """Migrated vehicles may lack the VIN that vehicle controls need."""
    app, app_cfg = _make_app(tmp_path)
    client = TestClient(app)
    vid = client.post("/api/v1/vehicles", json={**VEHICLE_PAYLOAD, "vin": ""}).json()[
        "id"
    ]

    r = client.patch(f"/api/v1/vehicles/{vid}", json={"vin": "5YJYGDEE1MF000001"})

    assert r.status_code == 200
    assert app_cfg.vehicles[0].vin == "5YJYGDEE1MF000001"


@pytest.mark.parametrize(
    "vin", ["", "5YJYGDEE1MF00000", "5YJYGDEE1MF0000011", "5YJYGDEE1MF00000O", "../x"]
)
def test_invalid_vin_is_rejected(tmp_path: Path, vin: str) -> None:
    """The VIN becomes part of the command URL, so only real ones are stored."""
    app, app_cfg = _make_app(tmp_path)
    client = TestClient(app)
    vid = client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD).json()["id"]

    r = client.patch(f"/api/v1/vehicles/{vid}", json={"vin": vin})

    assert r.status_code == 422
    assert app_cfg.vehicles[0].vin == VEHICLE_PAYLOAD["vin"]


# ─── Credentials stored by earlier versions ───────────────────────────────────


def test_verify_overlong_password_returns_401(tmp_path: Path) -> None:
    """A password bcrypt cannot process is wrong, not a server error."""
    client, _, _ = _client_with_auth(tmp_path)

    r = client.post(
        "/api/v1/auth/verify", json={"username": OWNER[0], "password": "p" * 80}
    )

    assert r.status_code == 401


def test_verify_explains_unusable_stored_credentials(tmp_path: Path) -> None:
    """Correct but unusable credentials point to the recovery steps."""
    app, app_cfg = _make_app(tmp_path)
    password_hash = security.hash_password("pässword1")
    app_cfg.update_system(
        {"auth": {"enabled": True, "username": "öwner", "passwordHash": password_hash}}
    )
    client = TestClient(app)

    r = client.post(
        "/api/v1/auth/verify", json={"username": "öwner", "password": "pässword1"}
    )

    assert r.status_code == 400
    assert "quick-start" in r.json()["detail"]
    r = client.post("/api/v1/vehicles", json=VEHICLE_PAYLOAD, auth=("a", "b"))
    assert r.status_code == 401
