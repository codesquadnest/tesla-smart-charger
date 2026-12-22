"""Tests for the optional token on GET /overload and how it is managed."""

import importlib
import io
import json
import logging
import threading
import time
from collections.abc import Iterator
from pathlib import Path
from types import ModuleType

import pytest
import requests
import uvicorn
from fastapi.testclient import TestClient

from tesla_smart_charger import logger, security
from tesla_smart_charger.app_config import AppConfig
from tesla_smart_charger.models import OverloadAuthConfig, VehicleConfig
from tesla_smart_charger.routes import (
    auth_routes,
    config_routes,
    vehicle_routes,
)

OWNER = ("owner", "owner-password")
BASE = "/api/v1/auth/overload-token"
VEHICLE = {
    "name": "Car",
    "vin": "5YJTEST0000000001",
    "teslaVehicleId": "5YJTEST0000000001",
    "teslaAccessToken": "access",
    "teslaRefreshToken": "refresh",
    "teslaHttpProxy": "https://proxy",
    "teslaClientId": "client",
}


def _load_config(tmp_path: Path) -> AppConfig:
    app_cfg = AppConfig(str(tmp_path / "config"))
    app_cfg._legacy_file = tmp_path / "no_legacy.json"
    app_cfg.load()
    return app_cfg


@pytest.fixture
def main(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> ModuleType:
    """Return the real app module, away from the repository's own config files."""
    monkeypatch.chdir(tmp_path)
    module = importlib.import_module("tesla_smart_charger.__main__")
    app_cfg = _load_config(tmp_path)
    monkeypatch.setattr(module, "app_config", app_cfg)
    for target in (security, config_routes, vehicle_routes, auth_routes):
        target.init(app_cfg)
    monkeypatch.setattr(
        module.overload_handler, "trigger_overload", lambda _cfg: (True, "started")
    )
    return module


@pytest.fixture
def client(main: ModuleType) -> TestClient:
    """Return a client for the real app, without starting its cron threads."""
    return TestClient(main.app)


def _enable(client: TestClient, current: str | None = None, **kwargs: object) -> str:
    body = {"currentToken": current}
    token = client.post(BASE, json=body, **kwargs).json()["token"]
    r = client.post(f"{BASE}/activate", json={**body, "token": token}, **kwargs)
    assert r.status_code == 200
    return token


def _enable_basic(client: TestClient, **extra: object) -> int:
    body = {"enabled": True, "username": OWNER[0], "password": OWNER[1], **extra}
    return client.post("/api/v1/auth/setup", json=body).status_code


def _works(client: TestClient, token: str) -> bool:
    return client.get("/overload", params={"token": token}).status_code == 200


# ─── GET /overload ────────────────────────────────────────────────────────────


def test_overload_is_open_by_default(client: TestClient) -> None:
    """Existing installs keep working without a token."""
    assert client.get("/overload").status_code == 200


def test_overload_accepts_header_or_query_token(client: TestClient) -> None:
    """Both forms work, also next to an unrelated Authorization header."""
    token = _enable(client)
    header = {"Authorization": f"Bearer {token}"}

    assert client.get("/overload", headers=header).status_code == 200
    assert _works(client, token)
    r = client.get("/overload", params={"token": token}, auth=OWNER)
    assert r.status_code == 200


@pytest.mark.parametrize(
    ("headers", "params"),
    [
        ({}, {}),
        ({}, {"token": ""}),
        ({}, {"token": "wröng"}),
        ({"Authorization": "Bearer wrong"}, {}),
        ({"Authorization": "Bearer"}, {}),
        ({"Authorization": "Basic b3duZXI6b3duZXI="}, {}),
    ],
)
def test_overload_refuses_missing_or_wrong_token(
    client: TestClient, main: ModuleType, headers: dict, params: dict
) -> None:
    """A refused call gets a 401 and never reaches the handler."""
    _enable(client)
    calls = []
    main.overload_handler.trigger_overload = lambda _cfg: calls.append(1)

    r = client.get("/overload", headers=headers, params=params)

    assert r.status_code == 401
    assert r.headers["WWW-Authenticate"].startswith("Bearer")
    assert calls == []


def test_overload_refuses_the_stored_hash_as_token(
    client: TestClient, main: ModuleType
) -> None:
    """Reading system.json does not reveal something that can be sent."""
    _enable(client)
    assert not _works(client, main.app_config.system.overloadAuth.tokenHash)


@pytest.mark.parametrize(
    "stored",
    [
        {"enabled": True},
        {"enabled": True, "tokenHash": "not-a-hash"},
        {"enabled": True, "tokenHash": 5},
        {"enabled": "maybe"},
        "on",
        None,
    ],
)
def test_overload_fails_closed_without_a_usable_token(
    client: TestClient, tmp_path: Path, stored: object
) -> None:
    """Broken settings refuse calls and leave the other settings alone."""
    path = tmp_path / "config" / "system.json"
    path.parent.mkdir(exist_ok=True)
    path.write_text(json.dumps({"homeMaxAmps": 21, "overloadAuth": stored}))
    app_cfg = _load_config(tmp_path)
    security.init(app_cfg)

    assert app_cfg.system.homeMaxAmps == 21
    assert client.get("/overload").status_code == 401
    assert not _works(client, "not-a-hash")


def test_token_survives_an_unrelated_broken_setting(
    client: TestClient, tmp_path: Path, main: ModuleType
) -> None:
    """Falling back to default settings does not open the endpoint."""
    token = _enable(client)
    path = tmp_path / "config" / "system.json"
    data = main.app_config.system.model_dump()
    path.write_text(json.dumps({**data, "homeMaxAmps": "a lot"}))
    security.init(_load_config(tmp_path))

    assert client.get("/overload").status_code == 401
    assert _works(client, token)


# ─── Managing the token ───────────────────────────────────────────────────────


def test_generated_token_does_nothing_until_activated(client: TestClient) -> None:
    """An interrupted setup or rotation leaves the current state in place."""
    client.post(BASE, json={})
    assert client.get("/overload").status_code == 200

    current = _enable(client)
    new = client.post(BASE, json={"currentToken": current}).json()["token"]
    assert _works(client, current)
    assert not _works(client, new)


def test_rotation_replaces_the_token(client: TestClient) -> None:
    """The old token stops working once the new one is activated."""
    old = _enable(client)
    new = _enable(client, current=old)

    assert new != old
    assert _works(client, new)
    assert not _works(client, old)


def test_activation_can_be_repeated(client: TestClient) -> None:
    """A retry after a lost response succeeds instead of locking the owner out."""
    token = _enable(client)
    r = client.post(f"{BASE}/activate", json={"token": token})
    assert r.status_code == 200


def test_only_a_generated_token_can_be_activated(client: TestClient) -> None:
    """Callers cannot choose their own, weaker token."""
    client.post(BASE, json={})
    r = client.post(f"{BASE}/activate", json={"token": "hunter2"})
    assert r.status_code == 409
    assert client.get("/overload").status_code == 200


@pytest.mark.parametrize("action", ["", "/activate", "/disable"])
def test_changes_need_basic_auth_once_configured(
    client: TestClient, main: ModuleType, action: str
) -> None:
    """With Basic Auth on, not even the current token is enough."""
    token = _enable(client)
    assert _enable_basic(client, currentOverloadToken=token) == 200
    before = main.app_config.system.overloadAuth

    r = client.post(BASE + action, json={"currentToken": token, "token": token})

    assert r.status_code == 401
    assert main.app_config.system.overloadAuth == before


def test_owner_can_replace_a_lost_token_with_basic_auth(client: TestClient) -> None:
    """Basic Auth alone is enough to rotate and disable."""
    assert _enable_basic(client) == 200
    _enable(client, auth=OWNER)
    new = _enable(client, auth=OWNER)

    assert _works(client, new)
    assert client.post(f"{BASE}/disable", json={}, auth=OWNER).status_code == 200
    assert client.get("/overload").status_code == 200


@pytest.mark.parametrize("current", [None, "", "wrong"])
def test_changes_need_the_current_token_without_basic_auth(
    client: TestClient, main: ModuleType, current: str | None
) -> None:
    """Nor can someone set Basic Auth credentials first to get around that."""
    token = _enable(client)
    before = main.app_config.system.model_dump()
    body = {"currentToken": current, "token": "x"}

    for action in ("", "/activate", "/disable"):
        assert client.post(BASE + action, json=body).status_code == 403
    assert _enable_basic(client, currentOverloadToken=current) == 403
    assert main.app_config.system.model_dump() == before

    r = client.post(f"{BASE}/disable", json={"currentToken": token})
    assert r.status_code == 200
    assert main.app_config.system.overloadAuth == OverloadAuthConfig()


@pytest.mark.parametrize("basic", [False, True])
def test_discarding_a_token_leaves_another_one_active(
    client: TestClient, *, basic: bool
) -> None:
    """The wizard can only turn off its own token, not one activated elsewhere."""
    auth = OWNER if basic else None
    if basic:
        assert _enable_basic(client) == 200
    other = _enable(client, auth=auth)

    def _discard(token: str) -> bool:
        body = {"currentToken": token, "onlyToken": token}
        r = client.post(f"{BASE}/disable", json=body, auth=auth)
        assert r.status_code == 200
        return r.json()["changed"]

    assert _discard("the-wizards-token") is False
    assert client.get("/overload").status_code == 401
    assert _works(client, other)
    assert _discard(other) is True
    assert client.get("/overload").status_code == 200


def test_failed_save_changes_nothing(
    client: TestClient, main: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    """A token that could not be written is not enforced either."""
    old = _enable(client)
    new = client.post(BASE, json={"currentToken": old}).json()["token"]

    def _fail(*_args: object) -> None:
        msg = "disk full"
        raise OSError(msg)

    with monkeypatch.context() as patch:
        patch.setattr(main.app_config, "_write_system", _fail)
        with pytest.raises(OSError, match="disk full"):
            client.post(f"{BASE}/activate", json={"currentToken": old, "token": new})

    assert _works(client, old)
    r = client.post(f"{BASE}/activate", json={"currentToken": old, "token": new})
    assert r.status_code == 200
    assert _works(client, new)


# ─── Storage and the config API ───────────────────────────────────────────────


def test_only_the_hash_is_stored(client: TestClient, tmp_path: Path) -> None:
    """The token itself is not on disk, and still works after a restart."""
    token = _enable(client)
    assert token not in (tmp_path / "config" / "system.json").read_text()

    security.init(_load_config(tmp_path))
    assert client.get("/overload").status_code == 401
    assert _works(client, token)


def test_config_api_neither_returns_nor_changes_secrets(
    client: TestClient, main: ModuleType
) -> None:
    """GET and POST show that a token is set, and POST cannot replace it."""
    assert _enable_basic(client) == 200
    token = _enable(client, auth=OWNER)
    before = main.app_config.system
    body = {
        "homeMaxAmps": 22,
        "overloadAuth": {"enabled": False, "tokenHash": ""},
        "auth": {"enabled": False},
    }

    for r in (client.get("/api/v1/config"), client.post("/api/v1/config", json=body)):
        assert r.status_code == 200
        assert r.json()["overloadAuth"] == {"enabled": True, "tokenSet": True}
        assert r.json()["auth"] == {"enabled": True, "username": OWNER[0]}
        assert before.overloadAuth.tokenHash not in r.text
        assert before.auth.passwordHash not in r.text
    assert main.app_config.system.overloadAuth == before.overloadAuth
    assert main.app_config.system.auth == before.auth
    assert _works(client, token)


def test_concurrent_config_saves_keep_the_token(
    client: TestClient, main: ModuleType
) -> None:
    """Saving other settings at the same moment cannot restore an old token."""
    stop = threading.Event()

    def _save() -> None:
        while not stop.is_set():
            main.app_config.update_system({"homeMaxAmps": 20.0})
            stop.wait(0.001)

    writer = threading.Thread(target=_save)
    writer.start()
    try:
        token = None
        for _ in range(20):
            token = _enable(client, current=token)
            assert _works(client, token)
    finally:
        stop.set()
        writer.join()


def test_validate_config_saves_nothing(client: TestClient, main: ModuleType) -> None:
    """The wizard can check meter settings before anything is written."""
    before = main.app_config.system
    solar = {"enabled": True, "ip": "127.0.0.1", "channels": [0]}

    r = client.post("/api/v1/config/validate", json={"solarSource": solar})
    assert r.status_code == 400
    r = client.post("/api/v1/config/validate", json={"homeMaxAmps": 9})
    assert r.json() == {"valid": True}
    assert main.app_config.system == before


# ─── Repeating the wizard ─────────────────────────────────────────────────────


@pytest.mark.parametrize(
    ("sign_in", "replaced"),
    [
        ({"teslaAccessToken": "a2", "teslaRefreshToken": "r2"}, True),
        ({"teslaAccessToken": "", "teslaRefreshToken": ""}, False),
        ({"teslaAccessToken": "", "teslaRefreshToken": "r2"}, False),
        ({"teslaAccessToken": "a2", "teslaRefreshToken": ""}, False),
    ],
)
def test_adding_a_vin_twice_updates_the_vehicle(
    client: TestClient, main: ModuleType, sign_in: dict, *, replaced: bool
) -> None:
    """Repeating the request makes no duplicate and keeps each sign-in whole."""
    first = client.post("/api/v1/vehicles", json=VEHICLE)
    assert first.status_code == 201
    main.app_config.update_vehicle(first.json()["id"], {"enabled": False})

    again = client.post(
        "/api/v1/vehicles",
        json={
            **VEHICLE,
            "vin": f" {VEHICLE['vin'].lower()} ",
            "updateExisting": True,
            "chargerMaxAmps": 16,
            **sign_in,
            "teslaClientId": "other-client",
            "teslaHttpProxy": "https://other-proxy",
            "region": "na",
        },
    )

    assert again.status_code == 200
    [vehicle] = main.app_config.vehicles
    assert vehicle.id == first.json()["id"]
    assert vehicle.vin == VEHICLE["vin"]
    assert vehicle.chargerMaxAmps == 16
    assert (
        vehicle.teslaAccessToken,
        vehicle.teslaRefreshToken,
        vehicle.teslaClientId,
        vehicle.teslaHttpProxy,
        vehicle.region,
    ) == (
        ("a2", "r2", "other-client", "https://other-proxy", "na")
        if replaced
        else ("access", "refresh", "client", "https://proxy", "eu")
    )
    assert vehicle.enabled is False


def test_adding_an_existing_vin_is_refused_by_default(
    client: TestClient, main: ModuleType
) -> None:
    """Adding never edits a vehicle unless the caller asked for that."""
    client.post("/api/v1/vehicles", json={**VEHICLE, "vin": f" {VEHICLE['vin']} "})
    before = main.app_config.vehicles[0]
    assert before.vin == VEHICLE["vin"]

    r = client.post("/api/v1/vehicles", json={**VEHICLE, "name": "Other"})

    assert r.status_code == 409
    assert "already exists" in r.json()["detail"]
    assert main.app_config.vehicles == [before]


def test_vehicles_without_a_vin_are_never_merged(
    client: TestClient, main: ModuleType
) -> None:
    """A blank VIN identifies nothing."""
    for _ in range(2):
        r = client.post("/api/v1/vehicles", json={**VEHICLE, "vin": ""})
        assert r.status_code == 201
    assert len(main.app_config.vehicles) == 2


# ─── Logs ─────────────────────────────────────────────────────────────────────


@pytest.fixture
def server(main: ModuleType) -> Iterator[tuple[str, io.StringIO]]:
    """Run the app in a real uvicorn server and capture its and the app's logs."""
    config = uvicorn.Config(
        main.app, host="127.0.0.1", port=0, lifespan="off", log_level="trace"
    )
    output = io.StringIO()
    handler = logging.StreamHandler(output)
    names = ("uvicorn.access", "uvicorn.error", "uvicorn.asgi")
    loggers = [logging.getLogger(name) for name in names] + [logger.get_logger()]
    for target in loggers:
        target.addHandler(handler)
    instance = uvicorn.Server(config)
    thread = threading.Thread(target=instance.run, daemon=True)
    thread.start()
    deadline = time.monotonic() + 10
    while not instance.started and time.monotonic() < deadline:
        time.sleep(0.01)
    port = instance.servers[0].sockets[0].getsockname()[1]
    yield f"http://127.0.0.1:{port}", output
    instance.should_exit = True
    thread.join(10)
    for target in loggers:
        target.removeHandler(handler)
    for name in names:
        logging.getLogger(name).setLevel(logging.NOTSET)


@pytest.mark.parametrize("key", ["token", "a=1&token", "%74oken", "TOKEN"])
def test_token_is_redacted_from_the_server_log(
    server: tuple[str, io.StringIO], key: str
) -> None:
    """The access log keeps the request but not the token, valid or not."""
    url, output = server
    security._app_config.update_system({"overloadAuth": {"enabled": True}})

    r = requests.get(f"{url}/overload?{key}=s3cret-value", timeout=5)
    assert r.status_code == 401

    deadline = time.monotonic() + 5
    while "GET /overload" not in output.getvalue() and time.monotonic() < deadline:
        time.sleep(0.01)
    assert "GET /overload?[redacted]" in output.getvalue()
    assert "'query_string': [redacted]" in output.getvalue()
    assert "s3cret" not in output.getvalue()


@pytest.mark.parametrize(
    "query", [b"token=s3cret", b"a='&token=s3cret", b"a='\"&token=s3cret"]
)
def test_token_is_redacted_from_structured_arguments(query: bytes) -> None:
    """A logged scope is redacted however it is passed, and never modified."""
    scope = {"path": "/overload", "query_string": query}
    for args in [(scope,), ([scope], 1), (ValueError("/overload?token=s3cret"),)]:
        message = " ".join(["%s"] * len(args))
        record = logging.LogRecord("x", logging.INFO, "", 0, message, args, None)
        assert logger.RedactTokenFilter().filter(record)
        assert "s3cret" not in record.getMessage()
        assert "/overload" in record.getMessage()
    assert scope["query_string"] == query


def test_token_is_redacted_from_the_app_log() -> None:
    """Messages and arguments are both covered, other parameters are kept."""
    log = logger.get_logger()
    output = io.StringIO()
    handler = logging.StreamHandler(output)
    log.addHandler(handler)
    try:
        log.warning("http://host/x?a=1&token=s3cret&b=2")
        log.warning("failed: %s", "http://host/overload?token=s3cret")
    finally:
        log.removeHandler(handler)

    assert "s3cret" not in output.getvalue()
    assert "/x?a=1&token=[redacted]&b=2" in output.getvalue()


@pytest.mark.parametrize("action", ["", "/activate", "/disable"])
def test_unencodable_current_token_is_refused(client: TestClient, action: str) -> None:
    """JSON can carry characters that UTF-8 cannot; that is just a wrong token."""
    _enable(client)
    r = client.post(
        BASE + action,
        content=r'{"currentToken": "\ud800", "token": "\ud800"}',
        headers={"Content-Type": "application/json"},
    )
    assert r.status_code == 403


def test_refreshed_tokens_survive_a_failed_save(
    main: ModuleType, monkeypatch: pytest.MonkeyPatch
) -> None:
    """A full disk must not strand the car on spent Tesla tokens."""
    config = main.app_config
    vehicle = config.add_vehicle(
        VehicleConfig(
            vin="5YJTEST0000000099", teslaAccessToken="a0", teslaRefreshToken="r0"
        )
    )

    def _full_disk(_vehicles: list) -> None:
        msg = "disk full"
        raise OSError(msg)

    monkeypatch.setattr(config, "_write_vehicles", _full_disk)

    with pytest.raises(OSError, match="disk full"):
        config.update_vehicle_tokens(vehicle, "a1", "r1")

    stored = config.get_vehicle(vehicle.id)
    assert (stored.teslaAccessToken, stored.teslaRefreshToken) == ("a1", "r1")

