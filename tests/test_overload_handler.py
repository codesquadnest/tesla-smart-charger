"""Tests for the overload handler — updated for v2 multi-vehicle architecture."""

import threading
from collections.abc import Iterator
from unittest.mock import MagicMock, patch

import pytest
from fastapi import HTTPException

from tesla_smart_charger.app_config import AppConfig
from tesla_smart_charger.handlers import overload_handler
from tesla_smart_charger.models import SystemConfig, VehicleConfig

# ─── Helpers ──────────────────────────────────────────────────────────────────


def _make_app_config(voltage: float = 230.0, home_max_amps: float = 32.0) -> AppConfig:
    """Return a minimal AppConfig with the given system settings."""
    cfg = AppConfig.__new__(AppConfig)
    cfg._system = SystemConfig(homeMaxAmps=home_max_amps, voltage=voltage)
    cfg._vehicles = []
    return cfg


def _make_vehicle(**overrides: object) -> VehicleConfig:
    """Return a minimal VehicleConfig with sensible charger limits."""
    defaults: dict[str, object] = {
        "id": "vehicle-1",
        "teslaVehicleId": "12345",
        "chargerMaxAmps": 25.0,
        "chargerMinAmps": 6.0,
    }
    defaults.update(overrides)
    return VehicleConfig(**defaults)


TARGET = overload_handler._target(_make_vehicle())


# ─── _calculate_new_charge_limit ──────────────────────────────────────────────


@pytest.mark.parametrize(
    (
        "current_charge_limit",
        "current_em_consumption",
        "max_charge_limit",
        "min_charge_limit",
        "house_max_power",
        "expected",
    ),
    [
        (16, 16, 16, 6, 16, 16),
        (15, 17, 16, 6, 16, 14),
        (15, 18, 16, 6, 16, 13),
        (12, 15, 16, 6, 16, 13),
        (20, 27, 25, 6, 32, 25),
        (25, 35, 25, 6, 32, 22),
    ],
)
def test_calculate_new_charge_limit(  # noqa: PLR0913, PLR0917
    current_charge_limit: float,
    current_em_consumption: float,
    max_charge_limit: float,
    min_charge_limit: float,
    house_max_power: float,
    expected: int,
) -> None:
    """Core algorithm: reduce by excess, clamp to [min, max]."""
    result = overload_handler._calculate_new_charge_limit(
        current_charge_limit,
        current_em_consumption,
        max_charge_limit,
        min_charge_limit,
        house_max_power,
    )
    assert result == expected


# ─── _get_consumption ─────────────────────────────────────────────────────────


def test_get_consumption_returns_amps() -> None:
    """230 W / 230 V = 1.0 A."""
    app_config = _make_app_config(voltage=230.0)
    mock_em = MagicMock()
    mock_em.get_consumption.return_value = 230.0

    result = overload_handler._get_consumption(mock_em, app_config)
    assert result == pytest.approx(1.0)


def test_get_consumption_returns_zero_on_error() -> None:
    """ValueError from em controller → return 0.0."""
    app_config = _make_app_config(voltage=230.0)
    mock_em = MagicMock()
    mock_em.get_consumption.side_effect = ValueError("EM offline")

    result = overload_handler._get_consumption(mock_em, app_config)
    assert result == 0.0


# ─── _save_event ──────────────────────────────────────────────────────────────


def test_save_event_calls_insert_data() -> None:
    """_save_event should call insert_data on the DB controller."""
    with patch(
        "tesla_smart_charger.handlers.overload_handler.db_controller.create_database_controller"
    ) as mock_factory:
        mock_ctrl = MagicMock()
        mock_factory.return_value = mock_ctrl

        with patch("time.strftime") as mock_strftime:
            mock_strftime.return_value = "2024-01-01 12:01:30"
            overload_handler._save_event("2024-01-01 12:00:00", "vehicle-uuid-123")

        mock_ctrl.insert_data.assert_called_once()
        call_kwargs = mock_ctrl.insert_data.call_args[0][0]
        assert call_kwargs["start"] == "2024-01-01 12:00:00"
        assert call_kwargs["end"] == "2024-01-01 12:01:30"
        assert call_kwargs["vehicle_id"] == "vehicle-uuid-123"
        mock_ctrl.close_connection.assert_called_once()


# ─── Session state ────────────────────────────────────────────────────────────


def test_session_flag_toggle() -> None:
    """is_session_active reflects _set_session calls."""
    overload_handler._set_session(active=False)
    assert overload_handler.is_session_active() is False

    overload_handler._set_session(active=True)
    assert overload_handler.is_session_active() is True

    overload_handler._set_session(active=False)
    assert overload_handler.is_session_active() is False


# ─── _intended_amp_limit ──────────────────────────────────────────────────────


def test_intended_amp_limit_prefers_current_request() -> None:
    """User's requested limit is read from charge_current_request first."""
    vehicle = _make_vehicle()
    data = {"charge_state": {"charge_amps": 20, "charge_current_request": 22}}

    assert overload_handler._intended_amp_limit(data, vehicle) == 22


def test_intended_amp_limit_falls_back_to_charge_amps() -> None:
    """charge_amps is used as a compatibility fallback when the setpoint is absent."""
    vehicle = _make_vehicle()
    data = {"charge_state": {"charge_amps": 20}}

    assert overload_handler._intended_amp_limit(data, vehicle) == 20


def test_intended_amp_limit_falls_back_to_current_request() -> None:
    """charge_current_request is used when charge_amps is missing."""
    vehicle = _make_vehicle()
    data = {"charge_state": {"charge_current_request": 22}}

    assert overload_handler._intended_amp_limit(data, vehicle) == 22


def test_intended_amp_limit_falls_back_to_configured_max() -> None:
    """Configured max is used when the car reports no requested limit."""
    vehicle = _make_vehicle(chargerMaxAmps=32.0)
    data = {"charge_state": {}}

    assert overload_handler._intended_amp_limit(data, vehicle) == 32


# ─── _ramp_up_ceiling ─────────────────────────────────────────────────────────


def test_ramp_up_ceiling_capped_by_intended_limit() -> None:
    """Ramp-up ceiling never exceeds the user's requested limit."""
    vehicle = _make_vehicle(chargerMaxAmps=25.0)

    assert overload_handler._ramp_up_ceiling(vehicle, {TARGET: 20}) == 20


def test_ramp_up_ceiling_capped_by_configured_max() -> None:
    """Configured max wins even if the user requested more than it."""
    vehicle = _make_vehicle(chargerMaxAmps=25.0)

    assert overload_handler._ramp_up_ceiling(vehicle, {TARGET: 32}) == 25


def test_ramp_up_ceiling_defaults_to_configured_max() -> None:
    """Configured max is the default when nothing was captured for a vehicle."""
    vehicle = _make_vehicle(chargerMaxAmps=25.0)

    assert overload_handler._ramp_up_ceiling(vehicle, {}) == 25


# ─── _apply_ramp_up ───────────────────────────────────────────────────────────


def test_ramp_up_caps_set_limit_at_intended() -> None:
    """Ramp-up sets the user's intended limit, not the configured max."""
    vehicle = _make_vehicle()

    api = MagicMock()
    charging = [(vehicle, api, {"charge_state": {"charger_actual_current": 18.0}})]
    state = overload_handler._AdjustmentState(intended_amperage={TARGET: 20.0})

    with patch(
        "tesla_smart_charger.handlers.overload_handler.time.time", return_value=1000.0
    ):
        result = overload_handler._apply_ramp_up(
            charging, em_amps=25.0, cfg=SystemConfig(), state=state
        )

    # step = 0.25 * (25-6) = 4.75 → 18 + 4.75 caps at 20, not 22+
    api.set_charge_amp_limit.assert_called_once_with(20)
    assert result is False


def test_ramp_up_invalidates_telemetry_cache() -> None:
    """A successful ramp-up drops cached telemetry so the UI refreshes."""
    vehicle = _make_vehicle()
    api = MagicMock()
    charging = [(vehicle, api, {"charge_state": {"charger_actual_current": 18.0}})]
    state = overload_handler._AdjustmentState(intended_amperage={TARGET: 20.0})

    with patch(
        "tesla_smart_charger.handlers.overload_handler.time.time", return_value=1000.0
    ), patch(
        "tesla_smart_charger.handlers.overload_handler.telemetry_cache.invalidate"
    ) as mock_invalidate:
        overload_handler._apply_ramp_up(
            charging, em_amps=25.0, cfg=SystemConfig(), state=state
        )

    mock_invalidate.assert_called_once_with(vehicle.id)


# ─── Manual amps vs. overload sessions ────────────────────────────────────────


@pytest.fixture
def _idle_session() -> Iterator[None]:
    """Leave the session flag cleared whatever the test does."""
    overload_handler._set_session(active=False)
    yield
    overload_handler._set_session(active=False)


def _charging_data(request_amps: int) -> dict:
    return {
        "state": "online",
        "charge_state": {
            "charging_state": "Charging",
            "charger_actual_current": request_amps,
            "charge_current_request": request_amps,
        },
    }


def _overload_config() -> AppConfig:
    app_config = _make_app_config(home_max_amps=30.0)
    app_config._vehicles = [_make_vehicle()]
    return app_config


@pytest.mark.usefixtures("_idle_session")
def test_session_starts_with_the_requested_amps() -> None:
    """The trigger throttles, marks the session active and keeps the request."""
    with patch.object(overload_handler, "TeslaAPI") as api_cls, patch.object(
        overload_handler.threading, "Thread"
    ) as thread_cls:
        api_cls.return_value.get_vehicle_data.return_value = _charging_data(20)
        started, _ = overload_handler.trigger_overload(_overload_config())

    assert started is True
    assert overload_handler.is_session_active() is True
    api_cls.return_value.set_charge_amp_limit.assert_called_once_with(10)
    assert thread_cls.call_args.kwargs["args"][1] == {TARGET: 20.0}


@pytest.mark.usefixtures("_idle_session")
def test_manual_amps_refused_during_a_session() -> None:
    """Nothing is sent to the vehicle while a session is active."""
    overload_handler._set_session(active=True)

    with patch.object(overload_handler, "TeslaAPI") as api_cls, pytest.raises(
        overload_handler.ManualAmpsRefusedError
    ):
        overload_handler.set_manual_amps(_make_vehicle(), 25)

    api_cls.return_value.set_charging_amps.assert_not_called()


@pytest.mark.usefixtures("_idle_session")
def test_throttle_does_not_wait_for_a_manual_change() -> None:
    """
    A manual change that hangs must not hold back the throttle.

    When it does land, the amps are lowered again and the user's value becomes
    the one to ramp back up to.
    """
    release = threading.Event()
    manual_sent = threading.Event()
    throttled = threading.Event()
    limits: list[int] = []
    results: list[bool] = []

    def _hang(_amps: int) -> None:
        manual_sent.set()
        release.wait(30)

    def _throttle(amps: int) -> None:
        limits.append(amps)
        throttled.set()

    app_config = _overload_config()
    real_thread = threading.Thread
    with patch.object(overload_handler, "TeslaAPI") as api_cls, patch.object(
        overload_handler.threading, "Thread"
    ) as thread_cls:
        api = api_cls.return_value
        api.get_vehicle_data.return_value = _charging_data(20)
        api.set_charging_amps.side_effect = _hang
        api.set_charge_amp_limit.side_effect = _throttle
        manual = real_thread(
            target=lambda: results.append(
                overload_handler.set_manual_amps(app_config.vehicles[0], 24)
            ),
            daemon=True,
        )
        manual.start()
        assert manual_sent.wait(5)
        trigger = real_thread(
            target=overload_handler.trigger_overload, args=(app_config,), daemon=True
        )
        trigger.start()
        throttled_in_time = throttled.wait(2)
        release.set()
        trigger.join(5)
        manual.join(5)

    assert throttled_in_time
    assert limits == [10, 10]
    assert results == [False]
    assert thread_cls.call_args.kwargs["args"][1] == {TARGET: 24.0}


@pytest.mark.usefixtures("_idle_session")
def test_manual_change_outlasting_a_whole_session_is_lowered() -> None:
    """A session that came and went during the command still counts."""
    app_config = _overload_config()

    def _session_meanwhile(_amps: int) -> None:
        overload_handler.trigger_overload(app_config)
        overload_handler._set_session(active=False)

    with patch.object(overload_handler, "TeslaAPI") as api_cls, patch.object(
        overload_handler.threading, "Thread"
    ):
        api = api_cls.return_value
        api.get_vehicle_data.return_value = _charging_data(20)
        api.set_charging_amps.side_effect = _session_meanwhile
        assert overload_handler.set_manual_amps(app_config.vehicles[0], 24) is False
        assert [c.args for c in api.set_charge_amp_limit.call_args_list] == [(10,)] * 2

        api.set_charging_amps.side_effect = None
        assert overload_handler.set_manual_amps(app_config.vehicles[0], 24) is True
        assert api.set_charge_amp_limit.call_count == 2


@pytest.mark.usefixtures("_idle_session")
@pytest.mark.parametrize("finishes", ["before takeover", "during throttle"])
def test_manual_lowering_is_not_raised_unnoticed(finishes: str) -> None:
    """A lower manual value is kept, or the caller hears it may not have been."""
    app_config = _overload_config()
    vehicle = app_config.vehicles[0]
    kept: list[bool] = []
    limits: list[int] = []

    with patch.object(overload_handler, "TeslaAPI") as api_cls, patch.object(
        overload_handler.threading, "Thread"
    ):
        api = api_cls.return_value

        def _read() -> dict:
            if finishes == "before takeover":
                kept.append(overload_handler.set_manual_amps(vehicle, 8))
            return _charging_data(20)

        def _in_flight(_amps: int) -> None:
            if finishes == "during throttle":
                overload_handler.trigger_overload(app_config)

        api.get_vehicle_data.side_effect = _read
        api.set_charging_amps.side_effect = _in_flight
        api.set_charge_amp_limit.side_effect = limits.append
        if finishes == "before takeover":
            overload_handler.trigger_overload(app_config)
        else:
            kept.append(overload_handler.set_manual_amps(vehicle, 8))

    expected = {
        "before takeover": ([True], [8]),
        "during throttle": ([False], [10]),
    }
    assert (kept, limits) == expected[finishes]
    assert overload_handler._intended_amps == {TARGET: 8.0}
    assert overload_handler._applied_amps == {TARGET: 8}


@pytest.mark.usefixtures("_idle_session")
def test_sleeping_vehicles_do_not_block_manual_amps() -> None:
    """Checking cars that turn out to be asleep is not reported as a session."""
    app_config = _overload_config()
    seen: list[tuple[bool, bool]] = []

    def _asleep() -> dict:
        kept = overload_handler.set_manual_amps(app_config.vehicles[0], 12)
        seen.append((overload_handler.is_session_active(), kept))
        raise HTTPException(status_code=408, detail="asleep")

    with patch.object(overload_handler, "TeslaAPI") as api_cls:
        api_cls.return_value.get_vehicle_data.side_effect = _asleep
        started, _ = overload_handler.trigger_overload(app_config)

    assert started is False
    assert seen == [(False, True)]


@pytest.mark.usefixtures("_idle_session")
def test_session_released_when_the_trigger_crashes() -> None:
    """An unexpected error while starting must not leave a session behind."""
    app_config = _overload_config()

    with patch.object(overload_handler, "TeslaAPI") as api_cls:
        api_cls.return_value.get_vehicle_data.return_value = _charging_data(20)
        api_cls.return_value.set_charge_amp_limit.side_effect = RuntimeError("boom")
        for _ in range(2):
            with pytest.raises(RuntimeError):
                overload_handler.trigger_overload(app_config)

    assert overload_handler.is_session_active() is False


@pytest.mark.usefixtures("_idle_session")
def test_second_trigger_is_refused_while_active() -> None:
    """Only one session can run at a time."""
    overload_handler._set_session(active=True)

    started, reason = overload_handler.trigger_overload(_overload_config())

    assert started is False
    assert "already active" in reason
    assert overload_handler.is_session_active() is True


@pytest.mark.usefixtures("_idle_session")
def test_concurrent_manual_changes_are_refused_per_vehicle() -> None:
    """A second change for the same car is refused; other cars are unaffected."""
    vehicle = _make_vehicle()
    outcomes: list[object] = []

    def _nested(_amps: int) -> None:
        if outcomes:
            return
        outcomes.append("outer")
        with pytest.raises(overload_handler.ManualAmpsRefusedError):
            overload_handler.set_manual_amps(vehicle, 10)
        outcomes.append(
            overload_handler.set_manual_amps(_make_vehicle(id="vehicle-2"), 10)
        )

    with patch.object(overload_handler, "TeslaAPI") as api_cls:
        api_cls.return_value.set_charging_amps.side_effect = _nested
        assert overload_handler.set_manual_amps(vehicle, 12) is True
        assert overload_handler.set_manual_amps(vehicle, 12) is True

    assert outcomes == ["outer", True]


def _run_stabilisation(requested: int, monkeypatch: pytest.MonkeyPatch) -> MagicMock:
    """Run the stabilisation phase over the limit, with 6 A already applied."""
    app_config = _overload_config()
    monkeypatch.setattr(overload_handler, "_applied_amps", {TARGET: 6})
    monkeypatch.setattr(overload_handler.time, "sleep", lambda _secs: None)
    readings = iter([57.0, 25.0, 25.0, 25.0])
    monkeypatch.setattr(
        overload_handler, "_get_consumption", lambda _em, _cfg: next(readings)
    )
    with patch.object(overload_handler, "TeslaAPI") as api_cls:
        api_cls.return_value.get_vehicle_data.return_value = _charging_data(requested)
        overload_handler._run_stabilisation_phase(MagicMock(), app_config)
    return api_cls.return_value


def test_stabilisation_lowers_amps_that_rose_again(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """A value landing after the throttle is lowered on the next reading."""
    api = _run_stabilisation(25, monkeypatch)

    api.set_charge_amp_limit.assert_called_once_with(6)


def test_stabilisation_leaves_throttled_amps_alone(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """No repeated commands while the car stays at the applied amps."""
    api = _run_stabilisation(6, monkeypatch)

    api.set_charge_amp_limit.assert_not_called()


@pytest.mark.usefixtures("_idle_session")
def test_car_joining_mid_session_keeps_its_own_request(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """Ramp-up never raises a late joiner above the amps it asked for."""
    app_config = _overload_config()
    monkeypatch.setattr(overload_handler.time, "sleep", lambda _secs: None)
    monkeypatch.setattr(
        overload_handler, "_run_stabilisation_phase", lambda _em, _cfg: None
    )
    monkeypatch.setattr(overload_handler, "_save_event", lambda *_args: None)
    monkeypatch.setattr(overload_handler, "_get_consumption", lambda _em, _cfg: 10.0)
    monkeypatch.setattr(
        overload_handler._em_controller,
        "create_energy_monitor_controller",
        lambda *_args: MagicMock(),
    )
    with patch.object(overload_handler, "TeslaAPI") as api_cls:
        api_cls.return_value.get_vehicle_data.return_value = _charging_data(12)
        overload_handler.handle_overload(app_config, {"another-car": 20.0})

    api_cls.return_value.set_charge_amp_limit.assert_not_called()
    assert overload_handler.is_session_active() is False


# ─── Vehicles that refuse the throttle ────────────────────────────────────────


def _refusing_api(refusing_id: str) -> tuple[MagicMock, dict[str, MagicMock]]:
    """Return a TeslaAPI stand-in where one vehicle refuses every amps command."""
    apis: dict[str, MagicMock] = {}

    def _build(vehicle: VehicleConfig) -> MagicMock:
        api = apis.setdefault(vehicle.id, MagicMock())
        api.get_vehicle_data.return_value = _charging_data(20)
        if vehicle.id == refusing_id:
            api.set_charge_amp_limit.side_effect = HTTPException(
                status_code=409, detail="refused"
            )
        return api

    return MagicMock(side_effect=_build), apis


@pytest.mark.usefixtures("_idle_session")
def test_refused_downstep_does_not_start_a_session() -> None:
    """A session that lowered nothing is not reported; the next poll retries."""
    api_cls, _ = _refusing_api("vehicle-1")

    with patch.object(overload_handler, "TeslaAPI", api_cls), patch.object(
        overload_handler.threading, "Thread"
    ) as thread_cls:
        started, _ = overload_handler.trigger_overload(_overload_config())

    assert started is False
    assert overload_handler.is_session_active() is False
    thread_cls.assert_not_called()


@pytest.mark.usefixtures("_idle_session")
def test_refusal_does_not_block_other_vehicles() -> None:
    """The next car is still throttled when the first one refuses."""
    app_config = _overload_config()
    app_config._vehicles.append(_make_vehicle(id="vehicle-2"))
    api_cls, apis = _refusing_api("vehicle-1")

    with patch.object(overload_handler, "TeslaAPI", api_cls), patch.object(
        overload_handler.threading, "Thread"
    ):
        started, _ = overload_handler.trigger_overload(app_config)

    assert started is True
    apis["vehicle-2"].set_charge_amp_limit.assert_called_once_with(10)


@pytest.mark.parametrize("strategy", ["_apply_proportional", "_apply_priority"])
def test_strategies_survive_a_refusal(strategy: str) -> None:
    """A refused reduction is not counted, and the other car still gets one."""
    api_cls, apis = _refusing_api("vehicle-1")
    cars = [_make_vehicle(), _make_vehicle(id="vehicle-2")]
    charging = [(v, api_cls(v), _charging_data(20)) for v in cars]

    assert getattr(overload_handler, strategy)(charging, 40.0, 30.0) is True
    apis["vehicle-2"].set_charge_amp_limit.assert_called_once()
    assert getattr(overload_handler, strategy)(charging[:1], 40.0, 30.0) is False


@pytest.mark.usefixtures("_idle_session")
def test_session_ends_cleanly_when_every_command_is_refused(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """Persistent refusals stop the session after the no-change limit."""
    api_cls, apis = _refusing_api("vehicle-1")
    monkeypatch.setattr(overload_handler, "TeslaAPI", api_cls)
    monkeypatch.setattr(overload_handler.time, "sleep", lambda _secs: None)
    monkeypatch.setattr(overload_handler, "_save_event", lambda *_args: None)
    monkeypatch.setattr(overload_handler, "_get_consumption", lambda _em, _cfg: 40.0)
    monkeypatch.setattr(
        overload_handler, "_run_stabilisation_phase", lambda _em, _cfg: None
    )
    monkeypatch.setattr(
        overload_handler._em_controller,
        "create_energy_monitor_controller",
        lambda *_args: MagicMock(),
    )

    overload_handler.handle_overload(_overload_config(), {TARGET: 20.0})

    refused = apis["vehicle-1"].set_charge_amp_limit.call_count
    assert refused == overload_handler.constants.MAX_QUERIES
    assert overload_handler.is_session_active() is False


@pytest.mark.usefixtures("_idle_session")
def test_replacement_car_does_not_inherit_the_session_amps(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """A vehicle entry pointed at another car mid-session starts from its request."""
    app_config = _overload_config()
    app_config._vehicles = [_make_vehicle(vin="5YJTEST0000000002")]
    monkeypatch.setattr(overload_handler, "_applied_amps", {TARGET: 6})
    intended = {TARGET: 24.0}
    monkeypatch.setattr(overload_handler.time, "sleep", lambda _secs: None)
    monkeypatch.setattr(overload_handler, "_save_event", lambda *_args: None)
    monkeypatch.setattr(
        overload_handler, "_run_stabilisation_phase", lambda *_args: None
    )
    monkeypatch.setattr(overload_handler, "_get_consumption", lambda *_args: 10.0)

    with patch.object(overload_handler, "TeslaAPI") as api_cls:
        api_cls.return_value.get_vehicle_data.return_value = _charging_data(12)
        overload_handler._rethrottle(app_config)
        overload_handler.handle_overload(app_config, intended)

    api_cls.return_value.set_charge_amp_limit.assert_not_called()
    assert intended[overload_handler._target(app_config.vehicles[0])] == 12.0
