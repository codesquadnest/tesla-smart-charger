"""Tests for the overload handler — updated for v2 multi-vehicle architecture."""

import threading
import time
from collections.abc import Iterator
from unittest.mock import MagicMock, patch

import pytest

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

    assert overload_handler._ramp_up_ceiling(vehicle, {vehicle.id: 20}) == 20


def test_ramp_up_ceiling_capped_by_configured_max() -> None:
    """Configured max wins even if the user requested more than it."""
    vehicle = _make_vehicle(chargerMaxAmps=25.0)

    assert overload_handler._ramp_up_ceiling(vehicle, {vehicle.id: 32}) == 25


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
    state = overload_handler._AdjustmentState(intended_amperage={vehicle.id: 20.0})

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
    state = overload_handler._AdjustmentState(intended_amperage={vehicle.id: 20.0})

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


def _attempt_manual_change() -> bool:
    """Return whether a manual amps change is currently allowed."""
    try:
        with overload_handler.manual_amps_change():
            return True
    except overload_handler.ManualAmpsRefusedError:
        return False


@pytest.mark.usefixtures("_idle_session")
def test_manual_amps_refused_before_the_initial_downstep() -> None:
    """The session is claimed before vehicle data is read, not once it spawns."""
    app_config = _make_app_config()
    app_config._vehicles = [_make_vehicle()]
    allowed: list[bool] = []

    def _read_data() -> dict:
        allowed.append(_attempt_manual_change())
        return _charging_data(20)

    with patch.object(overload_handler, "TeslaAPI") as api_cls, patch.object(
        overload_handler.threading, "Thread"
    ) as thread_cls:
        api_cls.return_value.get_vehicle_data.side_effect = _read_data
        started, _ = overload_handler.trigger_overload(app_config)

    assert started is True
    assert allowed == [False]
    assert overload_handler.is_session_active() is True
    api_cls.return_value.set_charge_amp_limit.assert_called_once_with(10)
    assert thread_cls.call_args.kwargs["args"][1] == {"vehicle-1": 20.0}


@pytest.mark.usefixtures("_idle_session")
def test_session_waits_for_an_in_flight_manual_change() -> None:
    """A manual value sent just before a session is the one it restores."""
    app_config = _make_app_config()
    app_config._vehicles = [_make_vehicle()]
    requested = {"amps": 24}
    real_thread = threading.Thread

    with patch.object(overload_handler, "TeslaAPI") as api_cls, patch.object(
        overload_handler.threading, "Thread"
    ) as thread_cls:
        api_cls.return_value.get_vehicle_data.side_effect = lambda: _charging_data(
            requested["amps"]
        )
        trigger = real_thread(
            target=overload_handler.trigger_overload, args=(app_config,)
        )
        with overload_handler.manual_amps_change():
            trigger.start()
            deadline = time.monotonic() + 5
            while (
                not overload_handler.is_session_active()
                and time.monotonic() < deadline
            ):
                time.sleep(0.01)
            api_cls.return_value.get_vehicle_data.assert_not_called()
            requested["amps"] = 12
        trigger.join(timeout=5)

    assert thread_cls.call_args.kwargs["args"][1] == {"vehicle-1": 12.0}


@pytest.mark.usefixtures("_idle_session")
def test_session_released_when_nothing_is_charging() -> None:
    """A trigger that starts nothing must not keep manual control locked out."""
    app_config = _make_app_config()
    app_config._vehicles = [_make_vehicle()]

    with patch.object(overload_handler, "TeslaAPI") as api_cls:
        api_cls.return_value.get_vehicle_data.return_value = {"state": "asleep"}
        started, _ = overload_handler.trigger_overload(app_config)

    assert started is False
    assert _attempt_manual_change() is True


@pytest.mark.usefixtures("_idle_session")
def test_session_released_when_the_trigger_crashes() -> None:
    """An unexpected error during the downstep must release the session."""
    app_config = _make_app_config()
    app_config._vehicles = [_make_vehicle()]

    with patch.object(overload_handler, "TeslaAPI") as api_cls:
        api_cls.return_value.get_vehicle_data.side_effect = RuntimeError("boom")
        with pytest.raises(RuntimeError):
            overload_handler.trigger_overload(app_config)

    assert overload_handler.is_session_active() is False


@pytest.mark.usefixtures("_idle_session")
def test_second_trigger_is_refused_while_active() -> None:
    """Only one session can be claimed at a time."""
    app_config = _make_app_config()
    app_config._vehicles = [_make_vehicle()]
    overload_handler._set_session(active=True)

    started, reason = overload_handler.trigger_overload(app_config)

    assert started is False
    assert "already active" in reason
    assert overload_handler.is_session_active() is True


@pytest.mark.usefixtures("_idle_session")
def test_concurrent_manual_changes_are_refused() -> None:
    """Two manual changes never overlap, and the lock is released afterwards."""
    with overload_handler.manual_amps_change():
        assert _attempt_manual_change() is False
    assert _attempt_manual_change() is True
