"""
Vehicle command endpoints — /api/v1/vehicles/{id}/...

Commands that change something the dashboard shows invalidate the telemetry
cache, so it refetches instead of showing pre-command values for up to the
cache TTL.

Every route here has physical-world effects, so the whole router sits behind
``security.require_auth`` — which fails closed when Basic Auth has not been
configured.  See `tesla_smart_charger/security.py`.
"""

import math
from collections.abc import Callable

from fastapi import APIRouter, Depends, HTTPException
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field

from tesla_smart_charger import (
    constants,
    logger,
    meter_health,
    security,
    telemetry_cache,
)
from tesla_smart_charger.app_config import AppConfig
from tesla_smart_charger.handlers import overload_handler
from tesla_smart_charger.models import VehicleConfig
from tesla_smart_charger.tesla_api import TeslaAPI

tsc_logger = logger.get_logger()

router = APIRouter(
    prefix="/api/v1/vehicles",
    tags=["commands"],
    dependencies=[Depends(security.require_auth)],
)

_app_config: AppConfig | None = None
_monitor_active_fn: Callable[[], bool] | None = None


def init(
    app_config: AppConfig, monitor_active_fn: Callable[[], bool] | None = None
) -> None:
    """Inject the shared AppConfig and the energy monitor check."""
    global _app_config, _monitor_active_fn
    _app_config = app_config
    _monitor_active_fn = monitor_active_fn


def _overload_protection_active() -> bool:
    """Whether a home overload would be noticed and handled right now."""
    return meter_health.overload_protection_active(
        monitor_active=_monitor_active_fn is not None and _monitor_active_fn()
    )


class ChargeLimitBody(BaseModel):
    """Body for setting a vehicle's target state of charge."""

    percent: int = Field(
        ge=constants.TESLA_CHARGE_LIMIT_MIN,
        le=constants.TESLA_CHARGE_LIMIT_MAX,
    )


class ChargeAmpsBody(BaseModel):
    """Body for manually setting a vehicle's charging amps."""

    amps: int


class SentryModeBody(BaseModel):
    """Body for switching Sentry Mode."""

    on: bool


def _require_vehicle(vehicle_id: str) -> VehicleConfig:
    """Return the configured vehicle, or raise 503/404."""
    if _app_config is None:
        raise HTTPException(status_code=503, detail="Not initialised")
    for v in _app_config.vehicles:
        if v.id == vehicle_id:
            return v
    raise HTTPException(status_code=404, detail=f"Vehicle {vehicle_id} not found")


def _run_command(
    vehicle_id: str,
    send: Callable[[TeslaAPI], dict],
    message: str,
    *,
    changes_telemetry: bool,
) -> JSONResponse:
    """Send a command, dropping cached telemetry if it shows what changed."""
    vehicle = _require_vehicle(vehicle_id)
    send(TeslaAPI(vehicle))
    if changes_telemetry:
        telemetry_cache.invalidate(vehicle.id)
    return JSONResponse({"message": message}, status_code=200)


@router.post("/{vehicle_id}/wake")
def wake_vehicle(vehicle_id: str) -> JSONResponse:
    """
    Ask Tesla to wake a vehicle.

    Returns as soon as Tesla accepts the request — the car takes a few more
    seconds to actually come online.
    """
    vehicle = _require_vehicle(vehicle_id)
    data = TeslaAPI(vehicle).wake_up()
    telemetry_cache.invalidate(vehicle.id)
    return JSONResponse(
        {"message": "Wake requested", "state": data.get("state")},
        status_code=202,
    )


@router.post("/{vehicle_id}/charge-limit")
def set_charge_limit(vehicle_id: str, body: ChargeLimitBody) -> JSONResponse:
    """Set a vehicle's target state of charge."""
    vehicle = _require_vehicle(vehicle_id)
    TeslaAPI(vehicle).set_charge_limit(body.percent)
    telemetry_cache.invalidate(vehicle.id)
    return JSONResponse(
        {"message": f"Charge limit set to {body.percent}%", "percent": body.percent},
        status_code=200,
    )


@router.post("/{vehicle_id}/refresh")
def refresh_vehicle(vehicle_id: str) -> JSONResponse:
    """
    Force a telemetry refetch for a vehicle.

    Non-blocking: drops the cached entry and starts a background fetch, so
    fresh data arrives on a subsequent poll rather than in this response.
    """
    vehicle = _require_vehicle(vehicle_id)
    telemetry_cache.invalidate(vehicle.id)
    telemetry_cache.schedule_refresh(vehicle)
    return JSONResponse(
        {"message": "Refresh scheduled", "refreshing": True},
        status_code=202,
    )


@router.post("/{vehicle_id}/charge/start")
def start_charge(vehicle_id: str) -> JSONResponse:
    """Start charging the vehicle."""
    vehicle = _require_vehicle(vehicle_id)
    TeslaAPI(vehicle).start_charge()
    telemetry_cache.invalidate(vehicle.id)
    return JSONResponse(
        {"message": "Charge start requested"},
        status_code=200,
    )


@router.post("/{vehicle_id}/charge/stop")
def stop_charge(vehicle_id: str) -> JSONResponse:
    """Stop charging the vehicle."""
    vehicle = _require_vehicle(vehicle_id)
    TeslaAPI(vehicle).stop_charge()
    telemetry_cache.invalidate(vehicle.id)
    return JSONResponse(
        {"message": "Charge stop requested"},
        status_code=200,
    )


@router.post("/{vehicle_id}/charge-amps")
def set_charge_amps(vehicle_id: str, body: ChargeAmpsBody) -> JSONResponse:
    """
    Manually set a vehicle's charging amps.

    Limited to the vehicle's configured charger range.  Refused with 409 while
    an overload session owns the charging amps, and for disabled vehicles,
    which overload handling skips.  ``overloadProtection`` tells the caller
    whether anything will lower the value if the home exceeds its limit.
    """
    vehicle = _require_vehicle(vehicle_id)
    if not vehicle.enabled:
        raise HTTPException(
            status_code=409,
            detail=(
                "This vehicle is disabled, so overload protection does not cover "
                "it. Enable it before setting the charging amps."
            ),
        )
    lowest = math.ceil(vehicle.chargerMinAmps)
    highest = math.floor(vehicle.chargerMaxAmps)
    if not lowest <= body.amps <= highest:
        raise HTTPException(
            status_code=422,
            detail=f"Charging amps must be between {lowest} and {highest}",
        )
    try:
        kept = overload_handler.set_manual_amps(vehicle, body.amps)
    except overload_handler.ManualAmpsRefusedError as exc:
        raise HTTPException(status_code=409, detail=str(exc)) from exc
    telemetry_cache.invalidate(vehicle.id)
    if not kept:
        raise HTTPException(
            status_code=409,
            detail=(
                "An overload session took over while the amps were being set, "
                "so they may not have been kept"
            ),
        )
    return JSONResponse(
        {
            "message": f"Charging amps set to {body.amps} A",
            "amps": body.amps,
            "overloadProtection": _overload_protection_active(),
        },
        status_code=200,
    )


@router.post("/{vehicle_id}/charge-port/open")
def open_charge_port(vehicle_id: str) -> JSONResponse:
    """Open the charge port, releasing a plugged-in connector."""
    return _run_command(
        vehicle_id,
        TeslaAPI.open_charge_port,
        "Charge port open requested",
        changes_telemetry=True,
    )


@router.post("/{vehicle_id}/charge-port/close")
def close_charge_port(vehicle_id: str) -> JSONResponse:
    """Close the charge port."""
    return _run_command(
        vehicle_id,
        TeslaAPI.close_charge_port,
        "Charge port close requested",
        changes_telemetry=True,
    )


@router.post("/{vehicle_id}/climate/start")
def start_climate(vehicle_id: str) -> JSONResponse:
    """Start climate preconditioning."""
    return _run_command(
        vehicle_id,
        TeslaAPI.start_climate,
        "Climate start requested",
        changes_telemetry=True,
    )


@router.post("/{vehicle_id}/climate/stop")
def stop_climate(vehicle_id: str) -> JSONResponse:
    """Stop climate preconditioning."""
    return _run_command(
        vehicle_id,
        TeslaAPI.stop_climate,
        "Climate stop requested",
        changes_telemetry=True,
    )


@router.post("/{vehicle_id}/doors/lock")
def lock_doors(vehicle_id: str) -> JSONResponse:
    """Lock the vehicle."""
    return _run_command(
        vehicle_id, TeslaAPI.lock_doors, "Lock requested", changes_telemetry=False
    )


@router.post("/{vehicle_id}/doors/unlock")
def unlock_doors(vehicle_id: str) -> JSONResponse:
    """Unlock the vehicle."""
    return _run_command(
        vehicle_id, TeslaAPI.unlock_doors, "Unlock requested", changes_telemetry=False
    )


@router.post("/{vehicle_id}/flash-lights")
def flash_lights(vehicle_id: str) -> JSONResponse:
    """Flash the headlights."""
    return _run_command(
        vehicle_id,
        TeslaAPI.flash_lights,
        "Flash lights requested",
        changes_telemetry=False,
    )


@router.post("/{vehicle_id}/sentry-mode")
def set_sentry_mode(vehicle_id: str, body: SentryModeBody) -> JSONResponse:
    """Turn Sentry Mode on or off."""
    return _run_command(
        vehicle_id,
        lambda api: api.set_sentry_mode(on=body.on),
        f"Sentry Mode {'on' if body.on else 'off'} requested",
        changes_telemetry=False,
    )
