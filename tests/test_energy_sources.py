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
    "192.168.1.5:8080",
    "",
]


@pytest.fixture(autouse=True)
def _clean_state(monkeypatch: pytest.MonkeyPatch) -> Iterator[None]:
    energy_sources.reset()
    monkeypatch.setattr(em_cron, "LAST_READING", None)
    monkeypatch.setattr(em_cron, "LAST_CONSUMPTION_AMPS", None)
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


def test_main_meter_sums_first_two_channels_by_default() -> None:
    """Existing installs keep summing channels 1 and 2, even on a 3EM."""
    ctrl = create_energy_monitor_controller("shelly_em", MAIN_IP)
    with patch(MAIN_GET, return_value=_response(_emeters(1000, 500, 7))):
        assert ctrl.get_consumption() == 1500


def test_main_meter_missing_default_channel_still_raises_index_error() -> None:
    """A one-channel reply fails exactly as it did before channels existed."""
    ctrl = create_energy_monitor_controller("shelly_em", MAIN_IP)
    with (
        patch(MAIN_GET, return_value=_response(_emeters(1000))),
        pytest.raises(IndexError),
    ):
        ctrl.get_consumption()


def test_cron_applies_channel_change_without_restart(app_cfg: AppConfig) -> None:
    """Moving channel 2 to solar must stop it counting on the very next poll."""
    ctrl = create_energy_monitor_controller("shelly_em", MAIN_IP)
    with patch(MAIN_GET, return_value=_response(_emeters(2300, 4600))):
        em_cron._check_power_consumption(ctrl, app_cfg)
        assert pytest.approx(30.0) == em_cron.LAST_CONSUMPTION_AMPS
        app_cfg.update_system({"energyMonitorChannels": [0]})
        em_cron._check_power_consumption(ctrl, app_cfg)
        assert pytest.approx(10.0) == em_cron.LAST_CONSUMPTION_AMPS
    assert em_cron.LAST_READING[0] == 2300


def test_overload_session_uses_assigned_channels(app_cfg: AppConfig) -> None:
    """The overload handler's own controller honours the assignment too."""
    app_cfg.update_system({"energyMonitorChannels": [0]})
    ctrl = create_energy_monitor_controller("shelly_em", MAIN_IP)
    with patch(MAIN_GET, return_value=_response(_emeters(2300, 4600))):
        assert overload_handler._get_consumption(ctrl, app_cfg) == pytest.approx(10.0)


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
        patch("tesla_smart_charger.routes.config_routes.requests.get") as main_get,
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
        ("shelly_em", {"emeters": []}, 200, "missing"),
        ("shelly_em", {}, 200, "missing"),
        ("shelly_em", [], 200, "bad_response"),
        ("shelly_em", {}, 401, "auth_required"),
        ("shelly_em", {}, 302, "bad_response"),
        ("shelly_em", {}, 404, "missing"),
        ("shelly_gen2_em1", {"code": -105, "message": "x"}, 500, "missing"),
        ("shelly_gen2_em1", {"error": {"code": -105}}, 200, "missing"),
        ("shelly_gen2_em1", {"errors": ["power_meter_failure"]}, 200, "invalid"),
        ("shelly_gen2_em", {"errors": ["power_meter_failure"]}, 200, "invalid"),
        ("shelly_gen2_em", {"a_act_power": None}, 200, "invalid"),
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

    with patch(
        "tesla_smart_charger.routes.config_routes.requests.get",
        return_value=_response(_emeters(1, 2)),
    ):
        r = client.post("/api/v1/test-energy-monitor", json={"ip": MAIN_IP})
    assert r.json() == {"ok": True, "emeters": 2, "readings": [1.0, 2.0]}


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
    assert _snapshot(cfg, 0)["solar"]["state"] == "ok"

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
            ctrl = create_energy_monitor_controller("shelly_em", MAIN_IP)
            em_cron._check_power_consumption(ctrl, app_cfg)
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
