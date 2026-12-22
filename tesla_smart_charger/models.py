"""Pydantic models for Tesla Smart Charger configuration."""

from __future__ import annotations

import uuid
from enum import Enum

from pydantic import BaseModel, Field

from tesla_smart_charger import constants


class TeslaRegion(str, Enum):
    """Supported Tesla Fleet API regions."""

    EU = "eu"
    NA = "na"
    AP = "ap"


class OverloadStrategy(str, Enum):
    """Strategy for distributing load reduction across multiple vehicles."""

    PROPORTIONAL = "proportional"  # All vehicles reduced proportionally
    PRIORITY = (
        "priority"  # Vehicles reduced in priority order (1 = highest, reduce last)
    )


class EnergySourceType(str, Enum):
    """Supported meters for the optional solar and battery sources."""

    SHELLY_EM = "shelly_em"
    SHELLY_GEN2_EM1 = "shelly_gen2_em1"
    SHELLY_GEN2_EM = "shelly_gen2_em"


class EnergySourceConfig(BaseModel):
    """
    Meter assignment for one optional power source.

    After ``invert`` is applied, solar is positive when generating and the
    battery is positive when discharging, negative when charging.
    """

    enabled: bool = False
    type: EnergySourceType = EnergySourceType.SHELLY_EM
    ip: str = ""
    channels: list[int] = Field(default_factory=lambda: [0])
    invert: bool = False


class AuthConfig(BaseModel):
    """Optional HTTP Basic Auth configuration."""

    enabled: bool = False
    username: str = ""
    passwordHash: str = ""  # bcrypt hash, empty means no auth


class OverloadAuthConfig(BaseModel):
    """
    Optional token check for ``GET /overload``.

    Only the SHA-256 of the token is stored.  Enabled without a usable hash means
    every call is refused.
    """

    enabled: bool = False
    tokenHash: str = ""


class VehicleConfig(BaseModel):
    """Configuration and credentials for a single managed Tesla vehicle."""

    id: str = Field(default_factory=lambda: str(uuid.uuid4()))
    name: str = ""
    vin: str = ""
    teslaVehicleId: str = ""
    teslaAccessToken: str = ""
    teslaRefreshToken: str = ""
    teslaHttpProxy: str = ""
    teslaClientId: str = ""
    region: str = "eu"
    chargerMaxAmps: float = 25.0
    chargerMinAmps: float = 6.0
    priority: int = 1  # 1 = highest priority (reduced last in priority strategy)
    enabled: bool = True


class SystemConfig(BaseModel):
    """System-wide application configuration."""

    homeMaxAmps: float = 30.0
    voltage: float = 230.0
    region: TeslaRegion = TeslaRegion.EU
    energyMonitorIp: str = ""
    energyMonitorType: str = "shelly_em"
    energyMonitorChannels: list[int] = Field(
        default_factory=lambda: list(constants.EM_DEFAULT_CHANNELS)
    )
    solarSource: EnergySourceConfig = Field(default_factory=EnergySourceConfig)
    batterySource: EnergySourceConfig = Field(default_factory=EnergySourceConfig)
    sleepTimeSecs: int = 30
    downStepPercentage: float = 0.5
    upStepPercentage: float = 0.25
    overloadStrategy: OverloadStrategy = OverloadStrategy.PROPORTIONAL
    maxSessionDuration: int = (
        600  # Maximum supervised session duration in seconds (default 10 min)
    )
    hostIp: str = "localhost"
    apiPort: int = 8000
    corsOrigins: list[str] = Field(default_factory=lambda: ["*"])
    auth: AuthConfig = Field(default_factory=AuthConfig)
    overloadAuth: OverloadAuthConfig = Field(default_factory=OverloadAuthConfig)
    configured: bool = False  # Set to True after completing the onboarding wizard


# ─── API response models ───────────────────────────────────────────────────────


class VehicleStatus(BaseModel):
    """Live status for a vehicle, merged with its config."""

    id: str
    name: str
    vin: str
    teslaVehicleId: str
    teslaHttpProxy: str
    chargerMaxAmps: float
    chargerMinAmps: float
    priority: int
    enabled: bool
    # Live fields (None when vehicle is offline / not reachable)
    online: bool | None = None
    chargingState: str | None = None
    chargerActualCurrent: float | None = None
    batteryLevel: int | None = None
    chargeLimitSoc: int | None = None
    chargeCurrentRequest: int | None = None
    minutesToFullCharge: int | None = None
    chargePortOpen: bool | None = None
    climateOn: bool | None = None
    # True while telemetry has never been fetched yet and a background
    # refresh is in flight — lets clients distinguish "still fetching"
    # from "checked and it's offline".
    pending: bool = False
    # Seconds since this vehicle's telemetry was fetched from Tesla, computed
    # server-side (the cache stores a process-relative time.monotonic() value).
    # None when nothing has ever been fetched.
    telemetryAgeSecs: float | None = None
    # True whenever a background refresh is in flight, unlike `pending` which
    # only covers the very first fetch.
    refreshing: bool = False


class PowerReading(BaseModel):
    """One power value with its freshness; ``watts`` is None when unusable."""

    state: str
    watts: float | None = None
    ageSecs: float | None = None
    error: str | None = None


class EnergyStatus(BaseModel):
    """
    Power flows around the home, in watts.

    Grid is positive when importing, solar when generating, battery when
    discharging.  ``home`` is derived from the other three.
    """

    grid: PowerReading
    solar: PowerReading
    battery: PowerReading
    home: PowerReading


class SystemStatus(BaseModel):
    """Overall system status returned by GET /api/v1/status."""

    configured: bool
    monitorActive: bool
    overloadActive: bool
    # Whether Basic Auth is configured. Vehicle command endpoints fail closed
    # without it, so the dashboard uses this to lock its controls and explain why.
    authEnabled: bool = False
    # Whether the main meter is being read, so an overload would be noticed.
    overloadProtection: bool = False
    currentConsumptionAmps: float | None = None
    homeMaxAmps: float
    region: str
    voltage: float
    energy: EnergyStatus | None = None
    configWarnings: list[str] = Field(default_factory=list)
    vehicles: list[VehicleStatus] = Field(default_factory=list)
