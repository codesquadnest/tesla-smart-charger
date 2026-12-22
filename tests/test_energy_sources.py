"""Tests for main meter channels, solar/battery sources and the energy snapshot."""

import json
import threading
import time
from collections.abc import Iterator
from pathlib import Path
from unittest.mock import MagicMock, patch

import pytest
import requests
from fastapi import FastAPI
from fastapi.testclient import TestClient

from tesla_smart_charger import energy_config, energy_sources, security
from tesla_smart_charger.app_config import AppConfig
from tesla_smart_charger.controllers import source_meter
from tesla_smart_charger.controllers.em_controller import (
    create_energy_monitor_controller,
)
from tesla_smart_charger.cron import em_cron, energy_sources_cron
from tesla_smart_charger.handlers import overload_handler
from tesla_smart_charger.models import (
    EnergySourceConfig,
    EnergySourceType,
    SystemConfig,
    VehicleConfig,
)
from tesla_smart_charger.routes import config_routes, status_routes

MAIN_IP = "192.168.1.10"
OTHER_IP = "192.168.1.20"
METER_GET = "tesla_smart_charger.controllers.source_meter.requests.get"
MAIN_GET = "tesla_smart_charger.controllers.shelly_em_controller.requests.get"
READ_WATTS = "tesla_smart_charger.energy_sources.source_meter.read_watts"

BLOCKED_IPS = [
    "127.0.0.1",
    "169.254.169.254",
    "224.0.0.1",
    "240.0.0.1",
    "0.0.0.0",
    "::1",
    "::ffff:127.0.0.1",
    "localhost",
    "192.168.1.5/admin",
    "fe80::1%eth0",
    "fd00::1%eth0",
    "fd00::1%@127.0.0.1:8080#",
    "fd00::1%]@127.0.0.1:8080#",
    "fd00::1%25]@127.0.0.1:8080#",
    "192.168.1.5:8080",
    "",
]


@pytest.fixture(autouse=True)
def _clean_state(monkeypatch: pytest.MonkeyPatch) -> Iterator[None]:
    energy_sources.reset()
    monkeypatch.setattr(em_cron, "LAST_READING", None)
    monkeypatch.setattr(em_cron, "LAST_CONSUMPTION_AMPS", None)
    monkeypatch.setattr(em_cron, "LAST_ERROR", None)
    monkeypatch.setattr(em_cron, "OVERLOAD", False)
    yield
    energy_sources.reset()


@pytest.fixture
def app_cfg(tmp_path: Path) -> AppConfig:
    """Return an AppConfig with a main meter, stored in a temporary directory."""
    cfg = AppConfig(str(tmp_path / "config"))
    cfg._legacy_file = tmp_path / "no_legacy.json"
    cfg.load()
    cfg.update_system({"energyMonitorIp": MAIN_IP})
    return cfg


@pytest.fixture
def client(app_cfg: AppConfig) -> TestClient:
    """Return a client for the config and status routes, monitor active."""
    app = FastAPI()
    security.init(app_cfg)
    config_routes.init(app_cfg)
    status_routes.init(app_cfg, lambda: True, lambda: False)
    app.include_router(config_routes.router)
    app.include_router(status_routes.router)
    return TestClient(app)


def _source(**kwargs: object) -> dict:
    return {"enabled": True, "ip": OTHER_IP, "channels": [0], **kwargs}


def _response(payload: object, status: int = 200) -> MagicMock:
    response = MagicMock(status_code=status)
    response.json.return_value = payload
    return response


def _emeters(*watts: float) -> dict:
    return {"emeters": [{"power": w, "is_valid": True} for w in watts]}


# ─── Main meter channels ──────────────────────────────────────────────────────


@pytest.fixture
def trigger() -> Iterator[MagicMock]:
    """Replace the overload trigger so no session is ever started."""
    with patch.object(
        overload_handler, "trigger_overload", return_value=(True, "x")
    ) as mock:
        yield mock


def _channels(ctrl_payload: object, channels: list[int] | None = None) -> float:
    ctrl = create_energy_monitor_controller("shelly_em", MAIN_IP, channels)
    with patch(MAIN_GET, return_value=_response(ctrl_payload)):
        return ctrl.get_consumption()


def test_main_meter_sums_first_two_channels_by_default() -> None:
    """Existing installs keep summing channels 1 and 2, even on a 3EM."""
    assert _channels(_emeters(1000, 500, 7)) == 1500
    assert _channels(_emeters(1000, 500, 7), [0, 2]) == 1007


@pytest.mark.parametrize(
    ("payload", "code"),
    [
        ({}, "bad_response"),
        ([], "bad_response"),
        ({"emeters": []}, "bad_response"),
        ({"emeters": None}, "bad_response"),
        ({"emeters": ["x"]}, "bad_response"),
        ({"emeters": [{"is_valid": True}]}, "bad_response"),
        ({"emeters": [{"power": None}]}, "bad_response"),
    ],
)
def test_malformed_main_meter_reply_is_a_failed_read(
    app_cfg: AppConfig, trigger: MagicMock, payload: object, code: str
) -> None:
    """A reply without usable power is reported as a failure, never as 0 W."""
    app_cfg.update_system({"energyMonitorChannels": [0]})
    with patch(MAIN_GET, return_value=_response(payload)):
        em_cron._poll(em_cron._build_meter(app_cfg.system), app_cfg)
    assert em_cron.LAST_READING is None
    assert code == em_cron.LAST_ERROR
    trigger.assert_not_called()


def test_invalid_channel_is_flagged_but_still_counts(
    app_cfg: AppConfig, client: TestClient, trigger: MagicMock
) -> None:
    """A faulty channel must not hide an overload seen on the healthy one."""
    payload = _emeters(9200, 0)
    payload["emeters"][1]["is_valid"] = False
    with patch(MAIN_GET, return_value=_response(payload)):
        em_cron._poll(em_cron._build_meter(app_cfg.system), app_cfg)
    trigger.assert_called_once()
    body = client.get("/api/v1/status").json()
    grid = body["energy"]["grid"]
    assert (grid["state"], grid["watts"]) == ("degraded", 9200)
    assert grid["error"] == "channel_invalid"
    assert body["energy"]["home"]["state"] == "unavailable"
    assert body["currentConsumptionAmps"] == 40


def test_missing_channel_is_loud_and_never_zero(
    app_cfg: AppConfig,
    client: TestClient,
    trigger: MagicMock,
) -> None:
    """A selected channel the device lacks surfaces in the log and the status."""
    app_cfg.update_system({"energyMonitorChannels": [0, 1, 2]})
    with (
        patch(MAIN_GET, return_value=_response(_emeters(9000, 100))),
        patch.object(em_cron.tsc_logger, "exception") as log,
    ):
        em_cron._poll(em_cron._build_meter(app_cfg.system), app_cfg)
    log.assert_called_once()
    trigger.assert_not_called()
    body = client.get("/api/v1/status").json()
    assert body["currentConsumptionAmps"] is None
    assert body["energy"]["grid"] == {
        "state": "unavailable",
        "watts": None,
        "ageSecs": None,
        "error": "channel_missing",
    }


def test_failed_poll_after_a_good_one_is_not_ok(
    app_cfg: AppConfig, client: TestClient
) -> None:
    """The last good value is shown as stale as soon as a poll fails."""
    meter = em_cron._build_meter(app_cfg.system)
    with patch(MAIN_GET, return_value=_response(_emeters(100, 200))):
        em_cron._poll(meter, app_cfg)
    assert client.get("/api/v1/status").json()["energy"]["grid"]["state"] == "ok"
    with patch(MAIN_GET, side_effect=requests.ConnectionError):
        em_cron._poll(meter, app_cfg)
    grid = client.get("/api/v1/status").json()["energy"]["grid"]
    assert (grid["state"], grid["error"]) == ("stale", "unreachable")


def test_cron_switches_address_and_channels_together(app_cfg: AppConfig) -> None:
    """New channels are only ever read from the meter they were chosen for."""
    devices = {MAIN_IP: _emeters(2300, 4600), OTHER_IP: _emeters(460, 1, 230)}
    seen = []

    def _get(url: str, **_kwargs: object) -> MagicMock:
        seen.append(url)
        return _response(devices[url.split("/")[2]])

    with patch(MAIN_GET, side_effect=_get):
        meter = em_cron._poll(em_cron._build_meter(app_cfg.system), app_cfg)
        assert em_cron.LAST_READING[0] == 6900
        app_cfg.update_system(
            {"energyMonitorIp": OTHER_IP, "energyMonitorChannels": [0, 2]}
        )
        meter = em_cron._poll(meter, app_cfg)
        assert em_cron.LAST_READING[0] == 690
        app_cfg.update_system({"energyMonitorChannels": [0]})
        em_cron._poll(meter, app_cfg)
        assert em_cron.LAST_READING[0] == 460
    assert [MAIN_IP in url for url in seen] == [True, False, False]


def test_cron_forgets_the_old_meter_when_unconfigured(app_cfg: AppConfig) -> None:
    """Clearing the address reports a problem instead of the last value."""
    meter = em_cron._build_meter(app_cfg.system)
    with patch(MAIN_GET, return_value=_response(_emeters(1, 2))):
        meter = em_cron._poll(meter, app_cfg)
        app_cfg.update_system({"energyMonitorIp": ""})
        meter = em_cron._poll(meter, app_cfg)
        assert em_cron.LAST_READING is None
        assert em_cron.LAST_ERROR == "misconfigured"
        app_cfg.update_system({"energyMonitorIp": MAIN_IP})
        em_cron._poll(meter, app_cfg)
    assert em_cron.LAST_READING[0] == 3


def _run_session(
    app_cfg: AppConfig, devices: dict[str, dict], updates: dict, start_amps: int
) -> tuple[list[int], list[str]]:
    """Run a session, applying *updates* after two reads; return commands and URLs."""
    app_cfg.add_vehicle(VehicleConfig(id="a", chargerMinAmps=6, chargerMaxAmps=16))
    charge = {"charging_state": "Charging", "charger_actual_current": start_amps}
    api = MagicMock()
    api.get_vehicle_data.return_value = {"state": "online", "charge_state": charge}
    commands: list[int] = []
    urls: list[str] = []
    sleeps = []

    def _set_amps(amps: int) -> None:
        commands.append(amps)
        charge["charger_actual_current"] = amps

    def _sleep(_secs: float) -> None:
        sleeps.append(1)
        if len(sleeps) == 3:
            app_cfg.update_system(updates)
        assert len(sleeps) < 60

    def _get(url: str, **_kwargs: object) -> MagicMock:
        urls.append(url)
        return _response(devices[url.split("/")[2]])

    api.set_charge_amp_limit.side_effect = _set_amps
    with (
        patch.object(overload_handler, "TeslaAPI", return_value=api),
        patch.object(overload_handler.time, "sleep", side_effect=_sleep),
        patch.object(overload_handler, "_save_event"),
        patch(MAIN_GET, side_effect=_get),
    ):
        overload_handler.handle_overload(
            app_cfg, {overload_handler._target(app_cfg.vehicles[0]): 16}
        )
    return commands, urls


def test_overload_session_follows_corrected_channels(app_cfg: AppConfig) -> None:
    """Correcting channels mid-session must cut the car, not ramp it up."""
    app_cfg.update_system({"energyMonitorChannels": [0]})
    commands, _ = _run_session(
        app_cfg,
        {MAIN_IP: _emeters(2300, 4600, 4600)},
        {"energyMonitorChannels": [0, 1, 2]},
        start_amps=8,
    )
    assert commands == [6]


def test_overload_session_switches_address_and_channels_together(
    app_cfg: AppConfig,
) -> None:
    """The session never reads new channels from the previous meter."""
    app_cfg.update_system({"energyMonitorChannels": [0]})
    commands, urls = _run_session(
        app_cfg,
        {MAIN_IP: _emeters(2300, 0), OTHER_IP: _emeters(0, 0, 9200)},
        {"energyMonitorIp": OTHER_IP, "energyMonitorChannels": [2]},
        start_amps=8,
    )
    assert commands == [6]
    assert [MAIN_IP in url for url in urls[:3]] == [True, True, False]
    assert not any(MAIN_IP in url for url in urls[2:])


# ─── Config loading ───────────────────────────────────────────────────────────


def test_old_config_file_loads_with_defaults(tmp_path: Path) -> None:
    """A system.json from before this feature keeps its behaviour."""
    (tmp_path / "system.json").write_text(json.dumps({"homeMaxAmps": 42}))
    cfg = AppConfig(str(tmp_path))
    cfg._legacy_file = tmp_path / "no_legacy.json"
    cfg.load()
    assert cfg.system.homeMaxAmps == 42
    assert cfg.system.energyMonitorChannels == [0, 1]
    assert cfg.system.solarSource.enabled is False
    assert cfg.system.batterySource.enabled is False


@pytest.mark.parametrize("channels", [[], [0, 0], [9], [1.5], "x", None])
def test_bad_hand_edits_do_not_reset_overload_limits(
    tmp_path: Path, channels: object
) -> None:
    """A typo in the new fields must not discard the rest of system.json."""
    (tmp_path / "system.json").write_text(
        json.dumps(
            {
                "homeMaxAmps": 42,
                "energyMonitorChannels": channels,
                "solarSource": {"channels": "nope"},
                "batterySource": _source(),
            }
        )
    )
    cfg = AppConfig(str(tmp_path))
    cfg._legacy_file = tmp_path / "no_legacy.json"
    cfg.load()
    assert cfg.system.homeMaxAmps == 42
    assert cfg.system.energyMonitorChannels == [0, 1]
    assert cfg.system.solarSource.enabled is False
    assert cfg.system.batterySource.enabled is True


# ─── Config endpoint validation ───────────────────────────────────────────────


@pytest.mark.parametrize("ip", BLOCKED_IPS)
@pytest.mark.parametrize("field", ["solarSource", "batterySource"])
def test_config_rejects_unsafe_source_ip(
    client: TestClient, app_cfg: AppConfig, field: str, ip: str
) -> None:
    """A source address gets the same check as test-energy-monitor when saved."""
    r = client.post("/api/v1/config", json={field: _source(ip=ip)})
    assert r.status_code == 400
    assert getattr(app_cfg.system, field).enabled is False


@pytest.mark.parametrize("ip", BLOCKED_IPS)
def test_probe_rejects_unsafe_ip(client: TestClient, ip: str) -> None:
    """No request leaves the server for a rejected address, whatever the type."""
    with (
        patch(METER_GET) as meter_get,
        patch(MAIN_GET) as main_get,
    ):
        for meter_type in ("shelly_em", "shelly_gen2_em1", "shelly_gen2_em"):
            r = client.post(
                "/api/v1/test-energy-monitor", json={"ip": ip, "type": meter_type}
            )
            assert r.status_code == 400
    meter_get.assert_not_called()
    main_get.assert_not_called()


def test_config_rejects_unsafe_ip_on_disabled_source(client: TestClient) -> None:
    """A bad address cannot be parked in a disabled source."""
    r = client.post(
        "/api/v1/config", json={"solarSource": _source(enabled=False, ip="127.0.0.1")}
    )
    assert r.status_code == 400


def test_config_rejects_overlap_with_main_meter(client: TestClient) -> None:
    """Channel 2 is part of the main meter by default, so solar cannot take it."""
    body = {"solarSource": _source(ip=MAIN_IP, channels=[1])}
    r = client.post("/api/v1/config", json=body)
    assert r.status_code == 400
    assert "already used by the main meter" in r.json()["detail"]

    with patch(MAIN_GET, return_value=_response(_emeters(1, 2))):
        r = client.post("/api/v1/config", json={**body, "energyMonitorChannels": [0]})
    assert r.status_code == 200

    r = client.post("/api/v1/config", json={"energyMonitorChannels": [0, 1]})
    assert r.status_code == 400


def test_config_rejects_overlap_between_sources(client: TestClient) -> None:
    """Solar and battery cannot share a channel on one device."""
    r = client.post(
        "/api/v1/config",
        json={"solarSource": _source(), "batterySource": _source(channels=[0, 1])},
    )
    assert r.status_code == 400
    r = client.post(
        "/api/v1/config",
        json={"solarSource": _source(), "batterySource": _source(channels=[1])},
    )
    assert r.status_code == 200


@pytest.mark.parametrize("channels", [[], [0, 0], [3], [-1]])
def test_config_rejects_bad_channels(client: TestClient, channels: list[int]) -> None:
    """Channel lists must be non-empty, unique and in range."""
    for body in (
        {"energyMonitorChannels": channels},
        {"solarSource": _source(channels=channels)},
    ):
        assert client.post("/api/v1/config", json=body).status_code == 400


def test_unrelated_config_update_ignores_a_bad_source(
    client: TestClient, app_cfg: AppConfig
) -> None:
    """A hand-edited bad source must not block changing the home limit."""
    app_cfg.update_system({"solarSource": _source(ip="127.0.0.1")})
    assert client.post("/api/v1/config", json={"homeMaxAmps": 20}).status_code == 200


@pytest.mark.parametrize("extra", [{}, {"energyMonitorIp": OTHER_IP}])
def test_config_rejects_channels_the_meter_lacks(
    client: TestClient, app_cfg: AppConfig, extra: dict
) -> None:
    """Saving a channel that would break overload protection is refused."""
    with patch(MAIN_GET, return_value=_response(_emeters(1, 2))) as get:
        r = client.post(
            "/api/v1/config", json={"energyMonitorChannels": [0, 1, 2], **extra}
        )
    assert r.status_code == 400
    assert "every selected channel" in r.json()["detail"]
    assert app_cfg.system.energyMonitorChannels == [0, 1]
    assert app_cfg.system.energyMonitorIp == MAIN_IP
    assert extra.get("energyMonitorIp", MAIN_IP) in get.call_args.args[0]


def test_config_with_unreachable_meter(client: TestClient) -> None:
    """Unverifiable channels are refused; the defaults still allow setup."""
    with patch(MAIN_GET, side_effect=requests.ConnectionError):
        r = client.post("/api/v1/config", json={"energyMonitorChannels": [0]})
        assert r.status_code == 400
        r = client.post("/api/v1/config", json={"energyMonitorIp": OTHER_IP})
        assert r.status_code == 200


def test_main_meter_address_is_trimmed(client: TestClient, app_cfg: AppConfig) -> None:
    """Pasted whitespace is removed; a port is refused."""
    with patch(MAIN_GET, return_value=_response(_emeters(1, 2))) as get:
        r = client.post("/api/v1/config", json={"energyMonitorIp": f" {OTHER_IP}\n"})
        assert r.status_code == 200
        assert app_cfg.system.energyMonitorIp == OTHER_IP
        assert get.call_args.args[0] == f"http://{OTHER_IP}/status/"
        r = client.post("/api/v1/config", json={"energyMonitorIp": f"{MAIN_IP}:80"})
        assert r.status_code == 400


def test_unchanged_main_meter_is_not_probed(client: TestClient) -> None:
    """Saving the same values makes no request."""
    body = {"energyMonitorIp": MAIN_IP, "energyMonitorChannels": [0, 1]}
    with patch(MAIN_GET) as get:
        assert client.post("/api/v1/config", json=body).status_code == 200
    get.assert_not_called()


@pytest.mark.parametrize(
    "host",
    [
        "127.0.0.1",
        "169.254.169.254",
        "fd00::1%@127.0.0.1:8080#",
        "10.0.0.1:80",
        "meter/x",
        "evil@10.0.0.1",
        "localhost",
    ],
)
def test_config_rejects_unsafe_new_main_meter(client: TestClient, host: str) -> None:
    """A changed main meter address is checked before anything is sent to it."""
    with (
        patch(MAIN_GET) as get,
        patch(
            "tesla_smart_charger.energy_config.socket.getaddrinfo",
            return_value=[(0, 0, 0, "", ("127.0.0.1", 0))],
        ),
    ):
        r = client.post("/api/v1/config", json={"energyMonitorIp": host})
    assert r.status_code == 400
    get.assert_not_called()


def test_config_accepts_lan_hostname_for_main_meter(client: TestClient) -> None:
    """Hostnames keep working, including mDNS names with link-local IPv6."""
    addresses = [("192.168.1.30", 0), ("fe80::1%en0", 0)]
    with (
        patch(MAIN_GET, return_value=_response(_emeters(1, 2))),
        patch(
            "tesla_smart_charger.energy_config.socket.getaddrinfo",
            return_value=[(0, 0, 0, "", a) for a in addresses],
        ),
    ):
        r = client.post("/api/v1/config", json={"energyMonitorIp": "shelly.local"})
    assert r.status_code == 200


def test_partial_source_update_keeps_other_fields(client: TestClient) -> None:
    """Changing one field of a source leaves the rest as saved."""
    solar = _source(channels=[1], type="shelly_gen2_em1")
    assert client.post("/api/v1/config", json={"solarSource": solar}).is_success
    r = client.post("/api/v1/config", json={"solarSource": {"invert": True}})
    assert r.json()["solarSource"] == {**solar, "invert": True}


def test_bad_saved_source_does_not_block_main_meter(
    client: TestClient, app_cfg: AppConfig
) -> None:
    """A source broken by hand only blocks saving that source."""
    app_cfg.update_system({"solarSource": _source(ip="shelly.local")})
    with patch(MAIN_GET, return_value=_response(_emeters(1, 2))):
        r = client.post("/api/v1/config", json={"energyMonitorIp": OTHER_IP})
    assert r.status_code == 200
    r = client.post("/api/v1/config", json={"solarSource": {"invert": True}})
    assert r.status_code == 400


def test_rejected_channels_warn_until_chosen_again(
    client: TestClient, app_cfg: AppConfig
) -> None:
    """The fallback to channels 1 and 2 stays visible across unrelated saves."""
    app_cfg._system_file.write_text(
        json.dumps({"energyMonitorIp": MAIN_IP, "energyMonitorChannels": [7]})
    )
    for _ in range(2):
        app_cfg.load()
        warnings = client.get("/api/v1/status").json()["configWarnings"]
        assert len(warnings) == 1
        assert "channels 1 and 2" in warnings[0]
        client.post("/api/v1/config", json={"homeMaxAmps": 20})

    client.post("/api/v1/config", json={"energyMonitorChannels": [0, 1]})
    assert client.get("/api/v1/status").json()["configWarnings"] == []
    app_cfg.load()
    assert app_cfg.warnings == []


# ─── Meter readers ────────────────────────────────────────────────────────────


def _cfg(meter_type: EnergySourceType, **kwargs: object) -> EnergySourceConfig:
    return EnergySourceConfig(**_source(type=meter_type, **kwargs))


def test_gen1_reading_sums_and_inverts() -> None:
    """Channels are summed first, then the sign is flipped."""
    source = _cfg(EnergySourceType.SHELLY_EM, channels=[0, 2], invert=True)
    with patch(METER_GET, return_value=_response(_emeters(-100, 9, -50))) as get:
        assert source_meter.read_watts(source) == 150
    assert get.call_args.args[0] == f"http://{OTHER_IP}/status"
    assert get.call_args.kwargs["allow_redirects"] is False


def test_gen2_em1_reading() -> None:
    """Pro EM channels are separate EM1 components."""
    source = _cfg(EnergySourceType.SHELLY_GEN2_EM1, channels=[1])
    with patch(METER_GET, return_value=_response({"id": 1, "act_power": 951.2})) as get:
        assert source_meter.read_watts(source) == 951.2
    assert get.call_args.args[0].endswith("/rpc/EM1.GetStatus?id=1")


def test_gen2_em_reading_sums_phases() -> None:
    """Pro 3EM triphase channels map to phases a, b and c."""
    source = _cfg(EnergySourceType.SHELLY_GEN2_EM, channels=[0, 1, 2])
    payload = {"a_act_power": 100, "b_act_power": -20.5, "c_act_power": 5}
    with patch(METER_GET, return_value=_response(payload)):
        assert source_meter.read_watts(source) == 84.5


@pytest.mark.parametrize(
    ("meter_type", "payload", "status", "code"),
    [
        ("shelly_em", {"emeters": [{"power": 5, "is_valid": False}]}, 200, "invalid"),
        ("shelly_em", {"emeters": [{"power": None}]}, 200, "invalid"),
        ("shelly_em", {"emeters": [{"power": True}]}, 200, "invalid"),
        ("shelly_em", {"emeters": [{"power": float("nan")}]}, 200, "invalid"),
        ("shelly_em", {"emeters": []}, 200, "bad_response"),
        ("shelly_em", {}, 200, "bad_response"),
        ("shelly_em", [], 200, "bad_response"),
        ("shelly_em", {}, 401, "auth_required"),
        ("shelly_em", {}, 302, "bad_response"),
        ("shelly_em", {}, 404, "missing"),
        ("shelly_gen2_em1", {"code": -105, "message": "x"}, 500, "missing"),
        ("shelly_gen2_em1", {"error": {"code": -105}}, 200, "missing"),
        ("shelly_gen2_em1", {"errors": ["power_meter_failure"]}, 200, "invalid"),
        ("shelly_gen2_em", {"errors": ["power_meter_failure"]}, 200, "invalid"),
        ("shelly_gen2_em", {"a_act_power": None}, 200, "invalid"),
        ("shelly_gen2_em", {}, 200, "bad_response"),
        ("shelly_gen2_em1", {}, 200, "bad_response"),
        (
            "shelly_gen2_em1",
            {"act_power": 0, "errors": ["ct_type_not_set"]},
            200,
            "invalid",
        ),
        (
            "shelly_gen2_em1",
            {"act_power": 9, "errors": ["out_of_range:current"]},
            200,
            "invalid",
        ),
        (
            "shelly_gen2_em",
            {"a_act_power": 0, "errors": ["ct_type_not_set"]},
            200,
            "invalid",
        ),
        (
            "shelly_gen2_em",
            {"a_act_power": 9, "a_errors": ["out_of_range:active_power"]},
            200,
            "invalid",
        ),
    ],
)
def test_reader_never_turns_a_fault_into_a_number(
    meter_type: str, payload: object, status: int, code: str
) -> None:
    """Every malformed or faulty reply is an error, not zero watts."""
    source = _cfg(EnergySourceType(meter_type))
    with (
        patch(METER_GET, return_value=_response(payload, status)),
        pytest.raises(source_meter.MeterError) as err,
    ):
        source_meter.read_watts(source)
    assert code in err.value.code


def test_em_errors_elsewhere_do_not_hide_a_good_phase() -> None:
    """Another phase's fault, or the phase order, leaves this phase usable."""
    payload = {
        "a_act_power": 100,
        "b_act_power": 5,
        "b_errors": ["out_of_range:current"],
        "errors": ["phase_sequence"],
    }
    with patch(METER_GET, return_value=_response(payload)):
        assert source_meter.read_watts(_cfg(EnergySourceType.SHELLY_GEN2_EM)) == 100


def test_reader_reports_unreachable_and_non_json() -> None:
    """Network and decoding failures map to client-safe codes."""
    source = _cfg(EnergySourceType.SHELLY_EM)
    with (
        patch(METER_GET, side_effect=requests.ConnectionError("secret detail")),
        pytest.raises(source_meter.MeterError, match=r"^unreachable$"),
    ):
        source_meter.read_watts(source)
    response = _response(None)
    response.json.side_effect = ValueError
    with (
        patch(METER_GET, return_value=response),
        pytest.raises(source_meter.MeterError, match=r"^bad_response$"),
    ):
        source_meter.read_watts(source)


def test_probe_returns_every_channel(client: TestClient) -> None:
    """The probe lists channel readings so clamps can be identified."""
    replies = [
        _response({"act_power": 10}),
        _response({"act_power": -20}),
        _response({"code": -105}, 500),
    ]
    body = {"ip": OTHER_IP, "type": "shelly_gen2_em1"}
    with patch(METER_GET, side_effect=replies):
        r = client.post("/api/v1/test-energy-monitor", json=body)
    assert r.json() == {"ok": True, "emeters": 2, "readings": [10.0, -20.0]}

    with patch(METER_GET, return_value=_response({}, 401)):
        r = client.post("/api/v1/test-energy-monitor", json=body)
    assert (r.status_code, r.json()["error"]) == (400, "auth_required")

    for payload, status, expected in (
        (_emeters(1, 2), 200, {"ok": True, "emeters": 2, "readings": [1.0, 2.0]}),
        ({"meters": []}, 200, {"ok": False, "error": "bad_response"}),
        ({}, 401, {"ok": False, "error": "auth_required"}),
    ):
        with patch(MAIN_GET, return_value=_response(payload, status)):
            r = client.post("/api/v1/test-energy-monitor", json={"ip": MAIN_IP})
        assert r.json() == expected


# ─── Polling and snapshot ─────────────────────────────────────────────────────


def _system(**kwargs: object) -> SystemConfig:
    return SystemConfig(energyMonitorIp=MAIN_IP, **kwargs)


def _snapshot(cfg: SystemConfig, grid: float | None, *, active: bool = True) -> dict:
    reading = None if grid is None else (grid, time.monotonic())
    return energy_sources.snapshot(cfg, reading, monitor_active=active).model_dump()


def test_snapshot_without_sources() -> None:
    """Home equals the grid reading when nothing else is configured."""
    energy = _snapshot(_system(), 1200)
    assert energy["solar"]["state"] == energy["battery"]["state"] == "not_configured"
    assert energy["home"]["watts"] == energy["grid"]["watts"] == 1200


def test_snapshot_derives_home_from_signed_readings() -> None:
    """Home = grid import + solar generation + battery discharge."""
    cfg = _system(solarSource=_source(), batterySource=_source(channels=[1]))
    with patch(READ_WATTS, side_effect=[5000.0, -1500.0]):
        energy_sources.poll(cfg)
    assert _snapshot(cfg, -2000)["home"]["watts"] == 1500


@pytest.mark.parametrize(
    ("grid", "state", "watts"), [(-30, "ok", 0), (-500, "unavailable", None)]
)
def test_snapshot_negative_home(grid: float, state: str, watts: float | None) -> None:
    """Meter noise is clamped; a real contradiction is reported, not hidden."""
    home = _snapshot(_system(), grid)["home"]
    assert (home["state"], home["watts"]) == (state, watts)


def test_failing_source_leaves_the_other_and_grid_intact() -> None:
    """Solar failing hides only solar and the home figure that depends on it."""
    cfg = _system(solarSource=_source(), batterySource=_source(channels=[1]))
    with patch(READ_WATTS, side_effect=[source_meter.MeterError("unreachable"), 300.0]):
        energy_sources.poll(cfg)
    energy = _snapshot(cfg, 900)
    assert energy["solar"]["state"] == "unavailable"
    assert energy["solar"]["error"] == "unreachable"
    assert energy["battery"]["watts"] == 300
    assert energy["grid"]["watts"] == 900
    assert energy["home"]["error"] == "missing_source"


def test_reading_ages_through_stale_to_unavailable() -> None:
    """The last value survives a failure briefly, then is withdrawn."""
    cfg = _system(solarSource=_source())
    with patch(READ_WATTS, return_value=700.0):
        energy_sources.poll(cfg)
    with patch(READ_WATTS, side_effect=source_meter.MeterError("unreachable")):
        energy_sources.poll(cfg)
    solar = _snapshot(cfg, 0)["solar"]
    assert (solar["state"], solar["watts"]) == ("stale", 700)

    now = time.monotonic()
    for offset, state, watts in ((60, "stale", 700), (200, "unavailable", None)):
        with patch(
            "tesla_smart_charger.energy_sources.time.monotonic",
            return_value=now + offset,
        ):
            energy = energy_sources.snapshot(cfg, (0.0, now), monitor_active=True)
        assert (energy.solar.state, energy.solar.watts) == (state, watts)
        assert energy.grid.state == state
        assert energy.home.watts is None


def test_reconfigured_source_drops_old_reading() -> None:
    """A reading taken under another meter or sign is never shown as current."""
    cfg = _system(solarSource=_source())
    with patch(READ_WATTS, return_value=700.0):
        energy_sources.poll(cfg)
    changed = _system(solarSource=_source(invert=True))
    assert _snapshot(changed, 0)["solar"]["state"] == "pending"


def test_unexpected_source_error_does_not_stop_the_other() -> None:
    """Even an unforeseen exception is confined to its own source."""
    cfg = _system(solarSource=_source(), batterySource=_source(channels=[1]))
    with patch(READ_WATTS, side_effect=[RuntimeError, 300.0]):
        energy_sources.poll(cfg)
    energy = _snapshot(cfg, 0)
    assert energy["solar"]["error"] == "bad_response"
    assert energy["battery"]["watts"] == 300


def test_hand_edited_unsafe_source_is_never_polled() -> None:
    """The address is checked again at poll time, not only when saved."""
    cfg = _system(solarSource=_source(ip="169.254.169.254"))
    with patch(METER_GET) as get:
        energy_sources.poll(cfg)
    get.assert_not_called()
    assert _snapshot(cfg, 0)["solar"]["error"] == "misconfigured"


def test_snapshot_when_monitor_is_off_or_unconfigured() -> None:
    """Nothing is claimed as measured when nothing is polling."""
    cfg = _system(solarSource=_source())
    energy = _snapshot(cfg, 500, active=False)
    assert energy["grid"]["error"] == energy["solar"]["error"] == "monitor_inactive"
    energy = _snapshot(SystemConfig(), None)
    assert energy["grid"]["state"] == "not_configured"
    assert energy["home"]["state"] == "unavailable"


def test_status_exposes_energy(client: TestClient) -> None:
    """GET /status carries the snapshot built from the main meter's last poll."""
    assert client.get("/api/v1/status").json()["energy"]["grid"]["state"] == "pending"
    em_cron.LAST_READING = (460.0, time.monotonic())
    em_cron.LAST_CONSUMPTION_AMPS = 2.0
    energy = client.get("/api/v1/status").json()["energy"]
    assert energy["grid"]["watts"] == 460
    assert energy["home"]["watts"] == 460


def test_hung_source_does_not_delay_the_main_meter(app_cfg: AppConfig) -> None:
    """While a source read is blocked, the main meter poll still completes."""
    app_cfg.update_system({"solarSource": _source()})
    entered, release, stop = threading.Event(), threading.Event(), threading.Event()

    def _hang(_source: EnergySourceConfig) -> float:
        entered.set()
        release.wait(10)
        return 0.0

    with (
        patch(READ_WATTS, side_effect=_hang),
        patch(MAIN_GET, return_value=_response(_emeters(100, 200))),
    ):
        thread = threading.Thread(
            target=energy_sources_cron.start_cron_energy_sources, args=(stop, app_cfg)
        )
        thread.start()
        try:
            assert entered.wait(5)
            em_cron._poll(em_cron._build_meter(app_cfg.system), app_cfg)
            assert em_cron.LAST_READING[0] == 300
        finally:
            stop.set()
            release.set()
            thread.join(5)
    assert not thread.is_alive()


def test_sources_cron_survives_unexpected_errors(app_cfg: AppConfig) -> None:
    """An unforeseen exception is logged and the loop carries on."""
    stop = MagicMock()
    stop.is_set.side_effect = [False, False, True]
    with patch.object(energy_sources, "poll", side_effect=RuntimeError) as poll:
        energy_sources_cron.start_cron_energy_sources(stop, app_cfg)
    assert poll.call_count == 2


def test_validate_device_ip_normalises() -> None:
    """Private LAN addresses are the expected case."""
    assert energy_config.validate_device_ip("10.0.0.7") == "10.0.0.7"
