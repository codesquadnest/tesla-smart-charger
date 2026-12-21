"""Validation rules for the main meter channels and the solar/battery sources."""

import ipaddress
from typing import Any

from pydantic import TypeAdapter, ValidationError

from tesla_smart_charger import constants, logger
from tesla_smart_charger.models import EnergySourceConfig, SystemConfig

tsc_logger = logger.get_logger()

SOURCE_FIELDS = {"solarSource": "Solar", "batterySource": "Battery"}
_RELEVANT_FIELDS = {"energyMonitorIp", "energyMonitorChannels", *SOURCE_FIELDS}


def validate_device_ip(value: str) -> str:
    """Return the normalised IP, or raise ValueError when it may not be polled."""
    try:
        ip = ipaddress.ip_address(value)
    except ValueError:
        msg = f"Invalid IP address: {value}"
        raise ValueError(msg) from None
    if (
        ip.is_loopback
        or ip.is_link_local
        or ip.is_multicast
        or ip.is_reserved
        or ip.is_unspecified
    ):
        msg = f"IP {value} is not allowed."
        raise ValueError(msg)
    return str(ip)


def validate_channels(channels: list[int], label: str) -> None:
    """Raise ValueError unless *channels* is a non-empty set of valid indexes."""
    if not channels:
        msg = f"{label}: select at least one channel."
        raise ValueError(msg)
    if len(set(channels)) != len(channels):
        msg = f"{label}: a channel is listed twice."
        raise ValueError(msg)
    if any(c < 0 or c >= constants.EM_MAX_CHANNELS for c in channels):
        msg = f"{label}: channels must be between 0 and {constants.EM_MAX_CHANNELS - 1}"
        raise ValueError(msg)


def _normalise_host(host: str) -> str:
    try:
        return str(ipaddress.ip_address(host.strip()))
    except ValueError:
        return host.strip().lower()


def validate_source(cfg: SystemConfig, field: str) -> None:
    """Raise ValueError when the source in *field* is unsafe or overlaps a meter."""
    source: EnergySourceConfig = getattr(cfg, field)
    label = SOURCE_FIELDS[field]
    if source.ip or source.enabled:
        validate_device_ip(source.ip)
    validate_channels(source.channels, label)
    if not source.enabled:
        return

    host = _normalise_host(source.ip)
    claims = [
        ("the main meter", cfg.energyMonitorIp, cfg.energyMonitorChannels),
        *(
            (name.lower(), other.ip, other.channels)
            for key, name in SOURCE_FIELDS.items()
            if key != field and (other := getattr(cfg, key)).enabled
        ),
    ]
    for name, other_ip, channels in claims:
        shared = sorted(set(source.channels) & set(channels))
        if shared and _normalise_host(other_ip) == host:
            listed = ", ".join(str(c + 1) for c in shared)
            msg = f"{label}: channel {listed} on {host} is already used by {name}."
            raise ValueError(msg)


def validate_update(cfg: SystemConfig, updates: dict[str, Any]) -> None:
    """Validate the merged config when *updates* touches any metering field."""
    if not _RELEVANT_FIELDS & updates.keys():
        return
    validate_channels(cfg.energyMonitorChannels, "Main meter")
    for field in SOURCE_FIELDS:
        validate_source(cfg, field)


def sanitise_loaded(data: dict[str, Any]) -> None:
    """
    Reset malformed metering fields in a hand-edited system.json, in place.

    Without this, a typo in a display-only source would fail validation of the
    whole file and drop the overload limits back to their defaults.
    """
    for field in SOURCE_FIELDS:
        if field not in data:
            continue
        try:
            EnergySourceConfig.model_validate(data[field])
        except ValidationError:
            tsc_logger.exception("Ignoring invalid %s in system.json", field)
            del data[field]
    if "energyMonitorChannels" in data:
        try:
            channels = TypeAdapter(list[int]).validate_python(
                data["energyMonitorChannels"]
            )
            validate_channels(channels, "Main meter")
        except ValueError:
            tsc_logger.exception(
                "Ignoring invalid energyMonitorChannels in system.json"
            )
            del data["energyMonitorChannels"]
