"""Handles overload events — supports single or multiple charging vehicles."""

import math
import sqlite3
import threading
import time
from dataclasses import dataclass, field

from fastapi import HTTPException

from tesla_smart_charger import constants, logger, telemetry_cache
from tesla_smart_charger.app_config import AppConfig
from tesla_smart_charger.controllers import db_controller
from tesla_smart_charger.controllers import em_controller as _em_controller
from tesla_smart_charger.controllers.em_controller import EnergyMonitorController
from tesla_smart_charger.models import OverloadStrategy, SystemConfig, VehicleConfig
from tesla_smart_charger.tesla_api import TeslaAPI

tsc_logger = logger.get_logger()

# Lock that guards the overload session flag
_session_lock = threading.Lock()
_session_active = False

_trigger_running = False
_intended_amps: dict[str, float] = {}
_applied_amps: dict[str, int] = {}
_manual_in_flight: set[str] = set()


class ManualAmpsRefusedError(Exception):
    """Raised when a manual amp change would interfere with overload handling."""


def _target(vehicle: VehicleConfig) -> str:
    """
    Identify the car behind a vehicle entry for the session's amp records.

    An entry can be pointed at another car during a session, which must then not
    inherit the first car's amps.
    """
    return f"{vehicle.id}|{vehicle.vin.strip().upper() or vehicle.teslaVehicleId}"


def is_session_active() -> bool:
    """Return whether an overload handling session is currently active."""
    with _session_lock:
        return _session_active


def _set_session(*, active: bool) -> None:
    global _session_active
    with _session_lock:
        _session_active = active


def _begin_trigger() -> bool:
    """Reserve the right to start a session; False when one runs or is starting."""
    global _trigger_running, _intended_amps, _applied_amps
    with _session_lock:
        if _session_active or _trigger_running:
            return False
        _trigger_running = True
        _intended_amps = {}
        _applied_amps = {}
        return True


def _end_trigger(*, started: bool) -> None:
    """Close the trigger, releasing the session if it did not start."""
    global _trigger_running, _session_active
    with _session_lock:
        _trigger_running = False
        if not started:
            _session_active = False


def _take_control(target: str, intended: float, applied: int) -> int:
    """
    Mark the session active and record what it is about to do to a vehicle.

    Called before the throttle command is sent.  A manual change that finishes
    earlier is overridden by that command; one that finishes later finds
    *applied* here and lowers the amps again itself.

    Returns the amps to apply: *applied*, or less when a manual change that just
    finished asked for less.
    """
    global _session_active
    with _session_lock:
        _session_active = True
        if target in _intended_amps:
            applied = min(applied, int(_intended_amps[target]))
        _intended_amps.setdefault(target, intended)
        _applied_amps[target] = applied
        return applied


def set_manual_amps(vehicle: VehicleConfig, amps: int) -> bool:
    """
    Set a vehicle's amps on behalf of a user, giving way to overload sessions.

    Refused while a session is active.  A session never waits for a manual
    change in flight, so when one took control meanwhile the amps are lowered
    again here.  Returns False if a session's own value may have replaced
    *amps*, in either direction.
    """
    with _session_lock:
        if _session_active:
            msg = (
                "An overload session is controlling the charging amps; "
                "try again once it ends"
            )
            raise ManualAmpsRefusedError(msg)
        if vehicle.id in _manual_in_flight:
            msg = "Another charging amps change is in progress for this vehicle"
            raise ManualAmpsRefusedError(msg)
        _manual_in_flight.add(vehicle.id)
        # Whatever is found here afterwards was applied while this was in flight.
        _applied_amps.pop(_target(vehicle), None)
    try:
        api = TeslaAPI(vehicle)
        api.set_charging_amps(amps)
        with _session_lock:
            if _session_active or _trigger_running:
                _intended_amps[_target(vehicle)] = float(amps)
            applied = _applied_amps.get(_target(vehicle))
            if applied is not None and amps < applied:
                _applied_amps[_target(vehicle)] = amps
        if applied is None or amps == applied:
            return True
        if amps < applied:
            return False
        try:
            api.set_charge_amp_limit(applied)
        except HTTPException:
            tsc_logger.exception("Failed to lower amps again for %s", vehicle.id)
        return False
    finally:
        with _session_lock:
            _manual_in_flight.discard(vehicle.id)


# ─── Database helpers ──────────────────────────────────────────────────────────


def _init_db() -> object | None:
    try:
        ctrl = db_controller.create_database_controller(
            constants.DB_TYPE, constants.DB_NAME, constants.DB_FILE_PATH
        )
        ctrl.initialize_db()
    # Deliberately broad: any DB init failure must degrade to "no event
    # logging" rather than break overload handling itself.
    except Exception:
        tsc_logger.exception("Failed to initialise DB controller")
        return None
    else:
        return ctrl


def _save_event(start_time: str, vehicle_id: str | None = None) -> None:
    ctrl = _init_db()
    if ctrl is None:
        return
    end_time = time.strftime("%Y-%m-%d %H:%M:%S")
    try:
        s = time.mktime(time.strptime(start_time, "%Y-%m-%d %H:%M:%S"))
        e = time.mktime(time.strptime(end_time, "%Y-%m-%d %H:%M:%S"))
        duration = str(e - s)
    except ValueError:
        duration = "0"
    try:
        ctrl.insert_data(
            {
                "start": start_time,
                "end": end_time,
                "duration": duration,
                "vehicle_id": vehicle_id or "",
            }
        )
        tsc_logger.info("Overload event saved to database.")
    # Deliberately broad: failing to save the event must not crash the
    # overload handler's cleanup path.
    except Exception:
        tsc_logger.exception("Error saving overload event")
    finally:
        try:
            ctrl.close_connection()
        except sqlite3.Error as exc:
            tsc_logger.debug("Error closing DB connection: %s", exc)


# ─── Calculation helpers ───────────────────────────────────────────────────────


def _calculate_new_charge_limit(
    current_charge_limit: float,
    current_em_consumption: float,
    max_charge_limit: float,
    min_charge_limit: float,
    home_max_amps: float,
) -> int:
    """
    Compute the adjusted charge limit for a vehicle.

    Reduces by the difference between current consumption and the home limit,
    clamped to [min_charge_limit, max_charge_limit].
    """
    excess = current_em_consumption - home_max_amps
    new_limit = current_charge_limit - excess

    new_limit = max(min_charge_limit, min(new_limit, max_charge_limit))

    tsc_logger.debug(
        "Charge limit: %.1f → %.1f  (em=%.2f, max=%.1f, excess=%.2f)",
        current_charge_limit,
        new_limit,
        current_em_consumption,
        home_max_amps,
        excess,
    )
    return math.floor(new_limit)


def _intended_amp_limit(data: dict, vehicle: VehicleConfig) -> float:
    """
    Return the user-requested charge amp limit, else the configured max.

    ``charge_current_request`` is what the driver asked for in the vehicle app;
    the smart charger must never ramp back above it after clearing an overload.
    ``charge_amps`` reports the measured line current, not the setpoint, so it
    is only kept as a compatibility fallback.
    """
    for key in ("charge_current_request", "charge_amps"):
        value = data.get("charge_state", {}).get(key)
        if value is None:
            continue
        try:
            return float(value)
        except (TypeError, ValueError):
            continue
    return float(vehicle.chargerMaxAmps)


def _ramp_up_ceiling(
    vehicle: VehicleConfig, intended_amperage: dict[str, float]
) -> float:
    """
    Return the highest amp limit ramp-up may apply for a vehicle.

    Never exceeds the user's requested limit from the vehicle app, nor the
    configured safety maximum.
    """
    configured_max = float(vehicle.chargerMaxAmps)
    intended = intended_amperage.get(_target(vehicle), configured_max)
    return min(intended, configured_max)


def _get_consumption(em_ctrl: EnergyMonitorController, app_config: AppConfig) -> float:
    """Return current consumption in amps, 0.0 on error."""
    voltage = app_config.system.voltage
    try:
        watts = em_ctrl.get_consumption()
        amps = float(watts) / voltage
        tsc_logger.debug(
            "Current consumption: %.2f A (%.1f W / %.0f V)", amps, watts, voltage
        )
    except (ValueError, TypeError, ZeroDivisionError):
        tsc_logger.exception("Error reading consumption")
        return 0.0
    else:
        return amps


# ─── Multi-vehicle overload strategies ────────────────────────────────────────


def _get_charging_vehicles(
    apis: list[tuple[VehicleConfig, TeslaAPI]],
) -> list[tuple[VehicleConfig, TeslaAPI, dict]]:
    """Return (vehicle, api, vehicle_data) tuples for all actively charging vehicles."""
    charging = []
    for vehicle, api in apis:
        if not vehicle.enabled:
            continue
        try:
            data = api.get_vehicle_data()
        except HTTPException:
            tsc_logger.warning(
                "Could not fetch data for vehicle %s — skipping.", vehicle.id
            )
            continue
        if (
            data.get("state") == "online"
            and data.get("charge_state", {}).get("charging_state") == "Charging"
        ):
            charging.append((vehicle, api, data))
    return charging


def _apply_proportional(
    charging: list[tuple[VehicleConfig, TeslaAPI, dict]],
    em_amps: float,
    home_max_amps: float,
) -> bool:
    """
    Reduce each charging vehicle proportionally to clear the overload.

    The total excess (``em_amps - home_max_amps``) is distributed across the
    charging vehicles in proportion to how much each is currently drawing, then
    clamped to each vehicle's [min, max] range.

    Returns True if at least one vehicle's limit was changed.
    """
    if not charging:
        return False

    excess = em_amps - home_max_amps
    if excess <= 0:
        return False

    total_current = sum(
        float(d["charge_state"]["charger_actual_current"]) for _, _, d in charging
    )
    if total_current <= 0:
        return False

    changed = False
    for vehicle, api, data in charging:
        current = float(data["charge_state"]["charger_actual_current"])
        # This vehicle absorbs a share of the excess proportional to its draw
        reduction = excess * (current / total_current)
        new_limit = math.floor(current - reduction)
        new_limit = max(
            int(vehicle.chargerMinAmps), min(new_limit, int(vehicle.chargerMaxAmps))
        )
        if new_limit != math.floor(current):
            try:
                api.set_charge_amp_limit(new_limit)
                telemetry_cache.invalidate(vehicle.id)
                changed = True
            except HTTPException:
                tsc_logger.exception("Failed to set charge limit for %s", vehicle.id)
    return changed


def _apply_priority(
    charging: list[tuple[VehicleConfig, TeslaAPI, dict]],
    em_amps: float,
    home_max_amps: float,
) -> bool:
    """
    Reduce vehicles one at a time in reverse priority order.

    Order is lowest priority to highest priority, until overload is resolved.

    Returns True if at least one vehicle's limit was changed.
    """
    # Sort ascending priority number: higher number = lower priority = reduce first
    sorted_charging = sorted(charging, key=lambda x: -x[0].priority)
    remaining_excess = em_amps - home_max_amps
    changed = False

    for vehicle, api, data in sorted_charging:
        if remaining_excess <= 0:
            break
        current = float(data["charge_state"]["charger_actual_current"])
        # How much can we reduce this vehicle?
        reducible = current - vehicle.chargerMinAmps
        if reducible <= 0:
            # Already at or below its minimum — nothing to give here
            continue
        reduction = min(reducible, remaining_excess)
        new_limit = math.floor(current - reduction)
        new_limit = max(int(vehicle.chargerMinAmps), new_limit)

        if new_limit != math.floor(current):
            try:
                api.set_charge_amp_limit(new_limit)
                telemetry_cache.invalidate(vehicle.id)
                remaining_excess -= reduction
                changed = True
            except HTTPException:
                tsc_logger.exception("Failed to set charge limit for %s", vehicle.id)
    return changed


# ─── Public trigger (called by em_cron and the /overload HTTP endpoint) ────────


def trigger_overload(app_config: AppConfig) -> tuple[bool, str]:
    """
    Attempt to start an overload handling session.

    Applies an initial downstep to all charging vehicles then spawns the
    supervised ``handle_overload`` thread.

    Returns ``(True, message)`` if a session was started,
    ``(False, reason)`` if it was not.
    """
    if not app_config.vehicles:
        return False, "no vehicles configured"

    if not _begin_trigger():
        return False, "overload handling session already active"

    started = False
    try:
        started = _start_session(app_config)
    finally:
        _end_trigger(started=started)

    if not started:
        return False, "no charging vehicle could be throttled"
    return True, "overload handler session started"


def _start_session(app_config: AppConfig) -> bool:
    """Apply the initial downstep and spawn the handler; False if none was throttled."""
    cfg = app_config.system
    initial_applied = False

    for vehicle in app_config.vehicles:
        if not vehicle.enabled:
            continue
        try:
            api = TeslaAPI(vehicle)
            data = api.get_vehicle_data()
        except HTTPException:
            continue

        if (
            data.get("state") == "online"
            and data.get("charge_state", {}).get("charging_state") == "Charging"
        ):
            # Capture the driver's requested limit while it's still visible in
            # the vehicle data — the downstep below overwrites it immediately.
            intended = _intended_amp_limit(data, vehicle)
            current = float(data["charge_state"]["charger_actual_current"])
            new_limit = round(current * cfg.downStepPercentage)
            new_limit = max(int(vehicle.chargerMinAmps), new_limit)
            new_limit = _take_control(_target(vehicle), intended, new_limit)
            try:
                api.set_charge_amp_limit(new_limit)
                telemetry_cache.invalidate(vehicle.id)
                initial_applied = True
            except HTTPException:
                tsc_logger.exception("Initial downstep failed for %s", vehicle.id)

    if not initial_applied:
        return False

    t = threading.Thread(
        target=handle_overload,
        args=(app_config, _intended_amps),
        name="tsc_handle_overload_thread",
        daemon=True,
    )
    t.start()
    return True


# ─── Main overload handler ────────────────────────────────────────────────────

# Consecutive ramp-up iterations at max amp needed before ending the session.
_CONSECUTIVE_MAX_NEEDED = 3

# Consecutive in-limit readings needed during stabilisation before treating
# the overload as resolved — guards against a single transient dip.
_STABLE_READINGS_NEEDED = 3

# Base stabilisation wait window, in iterations. A bad reading on the very
# last base iteration would otherwise leave no room to confirm a streak, so
# the loop runs for this many iterations plus a little slack (see below).
_STABILISATION_BASE_ITERATIONS = 10


@dataclass
class _AdjustmentState:
    """Mutable state carried across iterations of the supervised adjustment loop."""

    no_change_count: int = 0
    ramp_up: bool = False
    ramp_up_start: float = 0.0
    at_max_count: int = 0
    # _target(vehicle) → user's requested amp limit, captured before any reduction so
    # ramp-up can restore it without overshooting a manual app setting.
    intended_amperage: dict[str, float] = field(default_factory=dict)


def _rethrottle(app_config: AppConfig) -> None:
    """Lower any vehicle whose requested amps rose above what was applied."""
    for vehicle in app_config.vehicles:
        applied = _applied_amps.get(_target(vehicle))
        if applied is None or not vehicle.enabled:
            continue
        api = TeslaAPI(vehicle)
        try:
            charge = api.get_vehicle_data().get("charge_state") or {}
            requested = charge.get("charge_current_request")
            if requested is None:
                requested = charge.get("charger_actual_current")
            if requested is None or float(requested) <= applied:
                continue
            tsc_logger.warning(
                "Vehicle %s is back at %sA during an overload; lowering to %sA.",
                vehicle.id,
                requested,
                applied,
            )
            api.set_charge_amp_limit(applied)
            telemetry_cache.invalidate(vehicle.id)
        except HTTPException:
            tsc_logger.exception("Failed to throttle %s again", vehicle.id)


def _run_stabilisation_phase(
    em_ctrl: EnergyMonitorController, app_config: AppConfig
) -> None:
    """
    Wait for consumption to stabilise after the first downstep.

    Requires _STABLE_READINGS_NEEDED consecutive in-limit readings before
    returning early — a single low reading could be a transient dip rather
    than genuine resolution, so any reading back above the limit resets the
    streak and lowers any vehicle that rose above its throttled amps. Runs for
    up to _STABILISATION_BASE_ITERATIONS x sleep_time, plus a little slack so a
    bad reading near the end still leaves room to confirm a streak. If the
    window elapses without one, falls through so the main adjustment loop (which
    handles ramp-up) can take over.
    """
    cfg = app_config.system
    consecutive_ok = 0
    max_iterations = _STABILISATION_BASE_ITERATIONS + _STABLE_READINGS_NEEDED - 1
    for _ in range(max_iterations):
        time.sleep(cfg.sleepTimeSecs)
        cfg = app_config.system  # refresh
        em_amps = _get_consumption(em_ctrl, app_config)
        if em_amps <= cfg.homeMaxAmps:
            consecutive_ok += 1
            if consecutive_ok >= _STABLE_READINGS_NEEDED:
                tsc_logger.info(
                    "Consumption within limits for %d consecutive reads — "
                    "entering adjustment loop.",
                    consecutive_ok,
                )
                return
        else:
            consecutive_ok = 0
            _rethrottle(app_config)
    tsc_logger.info("Overload still present after stabilisation wait.")


def _apply_overload_reduction(
    charging: list[tuple[VehicleConfig, TeslaAPI, dict]],
    em_amps: float,
    cfg: SystemConfig,
    state: _AdjustmentState,
) -> bool:
    """Apply one overload-reduction iteration. Returns True to end the session."""
    state.ramp_up = False
    state.at_max_count = 0

    if state.no_change_count >= constants.MAX_QUERIES:
        tsc_logger.info(
            "No change for %d consecutive iterations — ending session.",
            state.no_change_count,
        )
        return True

    # Check whether all vehicles are already at minimum before applying
    all_at_min = all(
        float(d["charge_state"]["charger_actual_current"]) <= v.chargerMinAmps
        for v, _, d in charging
    )
    if all_at_min:
        tsc_logger.info("All vehicles at minimum charge limit — ending session.")
        return True

    strategy = cfg.overloadStrategy
    tsc_logger.info(
        "Applying %s strategy | em=%.2fA | home_max=%.2fA | vehicles=%d",
        strategy,
        em_amps,
        cfg.homeMaxAmps,
        len(charging),
    )

    if strategy == OverloadStrategy.PRIORITY:
        changed = _apply_priority(charging, em_amps, cfg.homeMaxAmps)
    else:
        changed = _apply_proportional(charging, em_amps, cfg.homeMaxAmps)

    # Only count iterations where no adjustment could be made
    if not changed:
        state.no_change_count += 1
    else:
        state.no_change_count = 0  # reset on successful adjustment
    return False


def _apply_ramp_up(
    charging: list[tuple[VehicleConfig, TeslaAPI, dict]],
    em_amps: float,
    cfg: SystemConfig,
    state: _AdjustmentState,
) -> bool:
    """Apply one ramp-up iteration. Returns True to end the session."""
    if not state.ramp_up:
        state.ramp_up = True
        state.ramp_up_start = time.time()
        state.at_max_count = 0
        tsc_logger.info(
            "Consumption within limits (%.2fA ≤ %.2fA) — ramping up.",
            em_amps,
            cfg.homeMaxAmps,
        )

    # Ramp-up phase duration guard (cannot exceed maxSessionDuration)
    if time.time() - state.ramp_up_start > cfg.maxSessionDuration:
        tsc_logger.info("Ramp-up phase max duration reached — ending session.")
        return True

    # Try to increase charge limit for each vehicle, never past its intended
    # ceiling so a manual app limit (e.g. 20A) is restored, not overridden.
    for vehicle, api, data in charging:
        current = float(data["charge_state"]["charger_actual_current"])
        ceiling = _ramp_up_ceiling(vehicle, state.intended_amperage)
        if current >= ceiling:
            continue
        step = cfg.upStepPercentage * (vehicle.chargerMaxAmps - vehicle.chargerMinAmps)
        new_limit = min(current + step, ceiling)
        new_limit = max(int(vehicle.chargerMinAmps), math.floor(new_limit))
        if new_limit > math.floor(current):
            try:
                api.set_charge_amp_limit(new_limit)
                telemetry_cache.invalidate(vehicle.id)
                tsc_logger.info(
                    "Ramping up %s: %.0fA → %.0fA",
                    vehicle.name or vehicle.id,
                    current,
                    new_limit,
                )
            except HTTPException:
                tsc_logger.exception("Failed to ramp up %s", vehicle.id)

    # Check if all vehicles are at their intended ceiling
    all_at_max = all(
        float(d["charge_state"]["charger_actual_current"])
        >= _ramp_up_ceiling(v, state.intended_amperage) - 1.0
        for v, _, d in charging
    )
    if all_at_max:
        state.at_max_count += 1
        tsc_logger.info(
            "All vehicles at max amp — count %d/%d",
            state.at_max_count,
            _CONSECUTIVE_MAX_NEEDED,
        )
        if state.at_max_count >= _CONSECUTIVE_MAX_NEEDED:
            tsc_logger.info("Overload resolved — ending session.")
            return True
    else:
        state.at_max_count = 0
    return False


def handle_overload(
    app_config: AppConfig, intended_limits: dict[str, float] | None = None
) -> None:
    """
    Top-level overload handler — runs in a dedicated thread.

    Reads the current overload strategy from AppConfig and applies it
    to all actively-charging vehicles.  Logs the event to the database.
    The session flag is always cleared in a finally block, even on error.
    """
    _set_session(active=True)
    start_time = time.strftime("%Y-%m-%d %H:%M:%S")
    tsc_logger.info("Overload handler started. Supervised session begun.")

    # Keep a reference to the last known charging set so _save_event can use it
    charging: list[tuple[VehicleConfig, TeslaAPI, dict]] = []

    try:
        cfg = app_config.system

        # Instantiate energy monitor
        try:
            em_ctrl = _em_controller.LiveEnergyMonitorController(
                lambda: app_config.system
            )
        except ValueError:
            tsc_logger.exception(
                "Invalid energy monitor type '%s'.", cfg.energyMonitorType
            )
            return

        _run_stabilisation_phase(em_ctrl, app_config)

        # ── Supervised adjustment loop ───────────────────────────────────────
        state = _AdjustmentState(
            intended_amperage={} if intended_limits is None else intended_limits
        )
        session_start_ts = time.time()

        while True:
            cfg = app_config.system  # always act on fresh config

            # Max total session duration guard
            elapsed = time.time() - session_start_ts
            if elapsed > cfg.maxSessionDuration:
                tsc_logger.info(
                    "Session max duration reached (%.0fs) — ending session.",
                    elapsed,
                )
                break

            # Refresh vehicle API references in case tokens were updated
            apis = [(v, TeslaAPI(v)) for v in app_config.vehicles if v.enabled]

            charging = _get_charging_vehicles(apis)
            if not charging:
                tsc_logger.info("No vehicles actively charging — ending session.")
                break

            # A car that started charging after the trigger keeps its own request.
            for vehicle, _, data in charging:
                state.intended_amperage.setdefault(
                    _target(vehicle), _intended_amp_limit(data, vehicle)
                )

            em_amps = _get_consumption(em_ctrl, app_config)
            if em_amps == 0.0:
                tsc_logger.warning("Consumption read returned 0 — ending session.")
                break

            if em_amps > cfg.homeMaxAmps:
                session_ended = _apply_overload_reduction(charging, em_amps, cfg, state)
            else:
                session_ended = _apply_ramp_up(charging, em_amps, cfg, state)
            if session_ended:
                break

            time.sleep(cfg.sleepTimeSecs)

    # Deliberately broad: this is the thread's top-level guard — any
    # unexpected error must be logged, not crash the thread silently.
    except Exception:
        tsc_logger.exception("Unhandled error in overload handler")
    finally:
        # Always persist the event and release the session lock
        first_vid = charging[0][0].id if charging else None
        _save_event(start_time, first_vid)
        _set_session(active=False)
        tsc_logger.info("Overload handler finished. Supervised session ended.")
