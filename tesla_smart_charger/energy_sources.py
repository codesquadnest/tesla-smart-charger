"""Latest solar/battery readings, and the energy snapshot served by the status API."""

import threading
import time
from dataclasses import dataclass

from tesla_smart_charger import energy_config, logger
from tesla_smart_charger.controllers import source_meter
from tesla_smart_charger.models import (
    EnergySourceConfig,
    EnergyStatus,
    PowerReading,
    SystemConfig,
)

tsc_logger = logger.get_logger()

STALE_AFTER_SECS = 45
UNAVAILABLE_AFTER_SECS = 120

_HOME_TOLERANCE_W = 50.0


@dataclass(frozen=True)
class _Sample:
    """Last known outcome for one source under one exact configuration."""

    source: EnergySourceConfig
    watts: float | None = None
    read_at: float | None = None
    error: str | None = None


_samples: dict[str, _Sample] = {}
_lock = threading.Lock()


def reset() -> None:
    """Forget every reading."""
    with _lock:
        _samples.clear()


def _previous(field: str, source: EnergySourceConfig) -> _Sample:
    """Return the stored sample, or a blank one if the config has changed since."""
    with _lock:
        sample = _samples.get(field)
    if sample is None or sample.source != source:
        return _Sample(source=source)
    return sample


def poll(cfg: SystemConfig) -> None:
    """Read each enabled source once; one failing never affects the other."""
    for field in energy_config.SOURCE_FIELDS:
        source: EnergySourceConfig = getattr(cfg, field)
        if not source.enabled:
            continue
        previous = _previous(field, source)
        try:
            energy_config.validate_source(cfg, field)
            watts = source_meter.read_watts(source)
            sample = _Sample(source=source, watts=watts, read_at=time.monotonic())
        except ValueError as exc:
            sample = _Sample(source=source, error="misconfigured")
            if previous.error != sample.error:
                tsc_logger.warning("%s is misconfigured: %s", field, exc)
        except source_meter.MeterError as exc:
            sample = _Sample(
                source=source,
                watts=previous.watts,
                read_at=previous.read_at,
                error=exc.code,
            )
            if previous.error != exc.code:
                tsc_logger.warning("%s could not be read: %s", field, exc.code)
        except Exception:
            tsc_logger.exception("Unexpected error reading %s", field)
            sample = _Sample(source=source, error="bad_response")
        with _lock:
            _samples[field] = sample


def _reading(
    watts: float | None, read_at: float | None, error: str | None
) -> PowerReading:
    if watts is None or read_at is None:
        return PowerReading(state="unavailable" if error else "pending", error=error)
    age = time.monotonic() - read_at
    if age > UNAVAILABLE_AFTER_SECS:
        return PowerReading(
            state="unavailable", ageSecs=age, error=error or "no_recent_reading"
        )
    state = "stale" if error or age > STALE_AFTER_SECS else "ok"
    return PowerReading(state=state, watts=watts, ageSecs=age, error=error)


def _source_reading(
    cfg: SystemConfig, field: str, *, monitor_active: bool
) -> PowerReading:
    source: EnergySourceConfig = getattr(cfg, field)
    if not source.enabled:
        return PowerReading(state="not_configured")
    if not monitor_active:
        return PowerReading(state="unavailable", error="monitor_inactive")
    sample = _previous(field, source)
    return _reading(sample.watts, sample.read_at, sample.error)


def _home_reading(readings: list[PowerReading]) -> PowerReading:
    configured = [r for r in readings if r.state != "not_configured"]
    if any(r.state != "ok" or r.watts is None for r in configured):
        return PowerReading(state="unavailable", error="missing_source")
    total = sum(r.watts for r in configured)
    if total < -_HOME_TOLERANCE_W:
        return PowerReading(state="unavailable", error="inconsistent")
    return PowerReading(
        state="ok",
        watts=max(total, 0.0),
        ageSecs=max(r.ageSecs or 0.0 for r in configured),
    )


def snapshot(
    cfg: SystemConfig,
    grid_reading: tuple[float, float] | None,
    grid_error: str | None = None,
    *,
    monitor_active: bool,
) -> EnergyStatus:
    """Combine the main meter's last poll with the stored source readings."""
    if not cfg.energyMonitorIp:
        grid = PowerReading(state="not_configured")
    elif not monitor_active:
        grid = PowerReading(state="unavailable", error="monitor_inactive")
    else:
        watts, read_at = grid_reading or (None, None)
        faulty_channel = grid_error == "channel_invalid"
        grid = _reading(watts, read_at, None if faulty_channel else grid_error)
        if faulty_channel:
            grid.error = grid_error
            if grid.state == "ok":
                grid.state = "degraded"
    solar = _source_reading(cfg, "solarSource", monitor_active=monitor_active)
    battery = _source_reading(cfg, "batterySource", monitor_active=monitor_active)
    if grid.state == "not_configured":
        home = PowerReading(state="unavailable", error="missing_source")
    else:
        home = _home_reading([grid, solar, battery])
    return EnergyStatus(grid=grid, solar=solar, battery=battery, home=home)
