"""Energy-monitor polling cron — triggers overload handling when needed."""

import threading
import time
from typing import NamedTuple

from retrying import retry

from tesla_smart_charger import constants, logger, meter_health
from tesla_smart_charger.app_config import AppConfig
from tesla_smart_charger.controllers import em_controller as _em_controller
from tesla_smart_charger.controllers.em_controller import EnergyMonitorController
from tesla_smart_charger.handlers import overload_handler
from tesla_smart_charger.models import SystemConfig

tsc_logger = logger.get_logger()

# Global overload flag (toggled by this module only)
OVERLOAD = False

# Latest consumption reading in amps — written by the cron on each poll,
# read by the status endpoint so the dashboard shows live home consumption.
# Initialised to None so the dashboard shows "—" until the first poll.
LAST_CONSUMPTION_AMPS: float | None = None

LAST_READING: tuple[float, float] | None = None

LAST_ERROR: str | None = None


class _Meter(NamedTuple):
    """A controller and the exact configuration it was built from."""

    key: tuple
    controller: EnergyMonitorController | None


def _toggle_overload(*, overload: bool) -> bool:
    """Set the OVERLOAD flag; returns True if the value changed."""
    global OVERLOAD
    if overload != OVERLOAD:
        OVERLOAD = overload
        tsc_logger.info("Overload flag → %s", OVERLOAD)
        return True
    return False


def _get_em_controller(cfg: SystemConfig) -> EnergyMonitorController | None:
    """Create and return an energy monitor controller, or None on failure."""
    if not cfg.energyMonitorType or not cfg.energyMonitorIp:
        tsc_logger.error(
            "Energy monitor not configured (type=%r, ip=%r).",
            cfg.energyMonitorType,
            cfg.energyMonitorIp,
        )
        return None
    try:
        return _em_controller.create_energy_monitor_controller(
            cfg.energyMonitorType, cfg.energyMonitorIp, cfg.energyMonitorChannels
        )
    except ValueError:
        tsc_logger.exception("Invalid EM controller type")
        return None


def _read_watts(em_ctrl: EnergyMonitorController) -> float | None:
    """Read the main meter and record whether that worked."""
    watts = None
    try:
        watts = em_ctrl.get_consumption()
    finally:
        meter_health.record(ok=watts is not None)
    return watts


@retry(
    wait_exponential_multiplier=constants.REQUEST_DELAY_MS,
    wait_exponential_max=10000,
    stop_max_attempt_number=3,
)
def _check_power_consumption(
    em_ctrl: EnergyMonitorController, app_config: AppConfig
) -> None:
    """Poll the energy monitor and trigger overload handling if needed."""
    cfg = app_config.system

    try:
        watts = _read_watts(em_ctrl)
        if watts is None:
            # Unify with the RequestException path below via one except block.
            msg = "EM returned None"
            raise ValueError(msg)  # noqa: TRY301
        em_amps = float(watts) / max(cfg.voltage, 1.0)
        tsc_logger.debug("Consumption: %.2f A (%.1f W)", em_amps, watts)
        global LAST_CONSUMPTION_AMPS, LAST_ERROR, LAST_READING
        LAST_CONSUMPTION_AMPS = em_amps
        LAST_READING = (float(watts), time.monotonic())
        LAST_ERROR = em_ctrl.fault
    except (ValueError, TypeError) as exc:
        LAST_ERROR = getattr(exc, "code", "bad_response")
        tsc_logger.exception(
            "Main meter could not be read (%s) — overload protection is not "
            "working until it can.",
            LAST_ERROR,
        )
        return

    if em_ctrl.fault:
        tsc_logger.warning(
            "Main meter reports a channel fault — consumption may read low."
        )

    if em_amps > cfg.homeMaxAmps and _toggle_overload(overload=True):
        tsc_logger.warning(
            "Overload detected! %.2f A > %.2f A", em_amps, cfg.homeMaxAmps
        )
        # Trigger directly — no HTTP round-trip needed
        started, msg = overload_handler.trigger_overload(app_config)
        if not started:
            tsc_logger.info("Overload trigger skipped: %s", msg)
            _toggle_overload(overload=False)  # Reset so next poll can retry
    else:
        _toggle_overload(overload=False)


def _build_meter(cfg: SystemConfig) -> _Meter:
    """Pair a controller with the config snapshot it was built from."""
    return _Meter(_em_controller.meter_key(cfg), _get_em_controller(cfg))


def _poll(meter: _Meter, app_config: AppConfig) -> _Meter:
    """
    Poll once, first replacing the controller if its configuration changed.

    Address and channels always come from one snapshot, so new channels are
    never applied to the previous device.
    """
    global LAST_CONSUMPTION_AMPS, LAST_ERROR, LAST_READING
    cfg = app_config.system
    if _em_controller.meter_key(cfg) != meter.key or meter.controller is None:
        meter = _build_meter(cfg)
        LAST_CONSUMPTION_AMPS = LAST_READING = LAST_ERROR = None
        tsc_logger.info("Main meter configuration changed — controller rebuilt.")
    if meter.controller is None:
        LAST_ERROR = "misconfigured"
        return meter
    _check_power_consumption(meter.controller, app_config)
    return meter


def start_cron_monitor(stop_event: threading.Event, app_config: AppConfig) -> None:
    """Cron thread: polls the energy monitor every 15 seconds."""
    tsc_logger.info("Energy monitor cron started.")

    meter = _build_meter(app_config.system)
    if meter.controller is None:
        tsc_logger.error("Could not initialise EM controller — monitor cron exiting.")
        return

    sleep_tick = 1
    check_interval = 15
    countdown = check_interval

    while not stop_event.is_set():
        if countdown <= 0:
            try:
                meter = _poll(meter, app_config)
            # Deliberately broad: this is the cron loop's top-level guard —
            # any unexpected error here must be logged, not crash the thread.
            except Exception:
                tsc_logger.exception("Unhandled error in energy monitor poll")
            countdown = check_interval
        stop_event.wait(sleep_tick)
        countdown -= sleep_tick

    tsc_logger.info("Energy monitor cron stopped.")
