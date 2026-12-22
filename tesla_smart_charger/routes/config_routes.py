"""GET /api/v1/config  and  POST /api/v1/config — system configuration."""

from typing import Any

from fastapi import APIRouter, HTTPException
from fastapi.responses import JSONResponse
from pydantic import BaseModel

from tesla_smart_charger import energy_config, logger, security
from tesla_smart_charger.app_config import AppConfig
from tesla_smart_charger.controllers import source_meter
from tesla_smart_charger.controllers.em_controller import MeterReadError
from tesla_smart_charger.controllers.shelly_em_controller import ShellyEMController
from tesla_smart_charger.models import (
    EnergySourceConfig,
    EnergySourceType,
    OverloadStrategy,
    SystemConfig,
    TeslaRegion,
)

tsc_logger = logger.get_logger()

router = APIRouter(prefix="/api/v1", tags=["config"])

_app_config: AppConfig | None = None


def init(app_config: AppConfig) -> None:
    """Inject the shared AppConfig instance used by this router."""
    global _app_config
    _app_config = app_config


def _public(cfg: SystemConfig) -> dict[str, Any]:
    """Dump *cfg* without the password and token hashes."""
    data = cfg.model_dump(exclude={"auth": {"passwordHash"}, "overloadAuth": True})
    data["overloadAuth"] = {
        "enabled": cfg.overloadAuth.enabled,
        "tokenSet": security.overload_token_set(),
    }
    return data


class TestEnergyMonitorBody(BaseModel):
    """Body for testing an energy monitor connection."""

    ip: str
    type: str = "shelly_em"


class SystemConfigUpdate(BaseModel):
    """Partial system config update body — all fields optional."""

    homeMaxAmps: float | None = None
    voltage: float | None = None
    region: TeslaRegion | None = None
    energyMonitorIp: str | None = None
    energyMonitorType: str | None = None
    energyMonitorChannels: list[int] | None = None
    solarSource: EnergySourceConfig | None = None
    batterySource: EnergySourceConfig | None = None
    sleepTimeSecs: int | None = None
    downStepPercentage: float | None = None
    upStepPercentage: float | None = None
    overloadStrategy: OverloadStrategy | None = None
    maxSessionDuration: int | None = None
    hostIp: str | None = None
    apiPort: int | None = None
    configured: bool | None = None


@router.post("/test-energy-monitor")
def test_energy_monitor(body: TestEnergyMonitorBody) -> JSONResponse:
    """
    Test connectivity to an energy monitor device.

    Makes a server-side request (no CORS restrictions) and returns whether the
    device responded, how many channels it has, and each channel's power.
    """
    try:
        energy_config.validate_device_ip(body.ip)
    except ValueError as exc:
        return JSONResponse({"ok": False, "error": str(exc)}, status_code=400)

    try:
        if body.type in (
            EnergySourceType.SHELLY_GEN2_EM1,
            EnergySourceType.SHELLY_GEN2_EM,
        ):
            readings = source_meter.probe(EnergySourceType(body.type), body.ip)
        else:
            readings = source_meter.gen1_readings(
                {"emeters": ShellyEMController(body.ip).read_emeters()}
            )
    except (MeterReadError, source_meter.MeterError) as exc:
        return JSONResponse({"ok": False, "error": exc.code}, status_code=400)
    return JSONResponse({"ok": True, "emeters": len(readings), "readings": readings})


@router.get("/config")
def get_config() -> JSONResponse:
    """Return the current system configuration (auth credentials are redacted)."""
    if _app_config is None:
        raise HTTPException(status_code=503, detail="Not initialised")
    return JSONResponse(_public(_app_config.system), status_code=200)


def _checked_updates(body: SystemConfigUpdate) -> dict[str, Any]:
    """Return the fields to change, or raise when the result would be invalid."""
    if _app_config is None:
        raise HTTPException(status_code=503, detail="Not initialised")
    updates: dict[str, Any] = {
        k: v for k, v in body.model_dump(exclude_unset=True).items() if v is not None
    }
    if not updates:
        raise HTTPException(status_code=400, detail="No fields provided to update.")
    if "energyMonitorIp" in updates:
        updates["energyMonitorIp"] = updates["energyMonitorIp"].strip()
    previous = _app_config.system
    current = previous.model_dump()
    for field in energy_config.SOURCE_FIELDS:
        if field in updates:
            updates[field] = {**current[field], **updates[field]}
    try:
        merged = SystemConfig(**{**current, **updates})
        energy_config.validate_update(merged, updates)
        energy_config.verify_main_meter(merged, previous)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return updates


@router.post("/config/validate")
def validate_config(body: SystemConfigUpdate) -> JSONResponse:
    """Run the checks of ``POST /config`` without saving anything."""
    _checked_updates(body)
    return JSONResponse({"valid": True}, status_code=200)


@router.post("/config")
def update_config(body: SystemConfigUpdate) -> JSONResponse:
    """Merge provided fields into the system configuration and persist."""
    updates = _checked_updates(body)
    try:
        new_cfg = _app_config.update_system(updates)
    except Exception as exc:
        raise HTTPException(status_code=500, detail=str(exc)) from exc
    return JSONResponse(_public(new_cfg), status_code=200)
