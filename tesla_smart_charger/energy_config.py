"""Validation rules for the main meter channels and the solar/battery sources."""

import ipaddress
import re
import socket
from typing import Any

from pydantic import TypeAdapter, ValidationError

from tesla_smart_charger import constants, logger
from tesla_smart_charger.controllers.em_controller import (
    MeterReadError,
    create_energy_monitor_controller,
)
from tesla_smart_charger.models import EnergySourceConfig, SystemConfig

tsc_logger = logger.get_logger()

SOURCE_FIELDS = {"solarSource": "Solar", "batterySource": "Battery"}
_RELEVANT_FIELDS = {"energyMonitorIp", "energyMonitorChannels", *SOURCE_FIELDS}
_HOSTNAME = re.compile(r"(?=.{1,253}\Z)[A-Za-z0-9-]{1,63}(\.[A-Za-z0-9-]{1,63})*")

LOAD_WARNINGS = {
    "energyMonitorChannels": (
        "The main meter channels in system.json are invalid, so channels 1 and 2 "
        "are being added together. If a solar or battery clamp is on either, "
        "overload protection is using a wrong reading. Choose the channels in "
        "Settings and save."
    ),
    "solarSource": "The solar source in system.json is invalid and is ignored.",
    "batterySource": "The battery source in system.json is invalid and is ignored.",
}


def validate_device_ip(value: str) -> str:
    """Return the normalised IP, or raise ValueError when it may not be polled."""
    try:
        ip = ipaddress.ip_address("" if "%" in value else value)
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


def validate_main_host(host: str) -> None:
    """Raise ValueError when *host* is not an address the main meter may use."""
    try:
        ipaddress.ip_address(host)
    except ValueError:
        pass
    else:
        validate_device_ip(host)
        return
    if not _HOSTNAME.fullmatch(host):
        msg = f"Invalid main meter address: {host}"
        raise ValueError(msg)
    try:
        resolved = {info[4][0] for info in socket.getaddrinfo(host, None)}
    except (OSError, UnicodeError):
        return
    for address in resolved:
        ip = ipaddress.ip_address(address.partition("%")[0])
        if ip.version == 6 and ip.is_link_local:
            continue
        validate_device_ip(str(ip))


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
    if source.ip or source.enabled:
        validate_device_ip(source.ip)
    validate_channels(source.channels, SOURCE_FIELDS[field])
    validate_overlap(cfg, field)


def validate_overlap(cfg: SystemConfig, field: str) -> None:
    """Raise ValueError when an enabled source shares a channel with a meter."""
    source: EnergySourceConfig = getattr(cfg, field)
    label = SOURCE_FIELDS[field]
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
    """
    Validate the merged config when *updates* touches any metering field.

    A source that is not being updated is only checked for overlaps, so one
    broken by hand cannot block changes to the main meter.
    """
    if not _RELEVANT_FIELDS & updates.keys():
        return
    validate_channels(cfg.energyMonitorChannels, "Main meter")
    for field in SOURCE_FIELDS:
        if field in updates:
            validate_source(cfg, field)
        else:
            validate_overlap(cfg, field)


def verify_main_meter(cfg: SystemConfig, previous: SystemConfig) -> None:
    """
    Check a changed main meter against the device itself before saving.

    A missing channel is always refused.  If the device cannot be checked, only
    the default channels are accepted, so setup still works with it offline.
    """
    changed = any(
        getattr(cfg, field) != getattr(previous, field)
        for field in ("energyMonitorType", "energyMonitorIp", "energyMonitorChannels")
    )
    if not changed or not cfg.energyMonitorIp:
        return
    if cfg.energyMonitorIp != previous.energyMonitorIp:
        validate_main_host(cfg.energyMonitorIp)
    controller = create_energy_monitor_controller(
        cfg.energyMonitorType, cfg.energyMonitorIp, cfg.energyMonitorChannels
    )
    try:
        controller.get_consumption()
    except MeterReadError as exc:
        if exc.code == "channel_missing":
            msg = (
                f"Main meter: {cfg.energyMonitorIp} does not have every selected "
                "channel. Overload protection would stop working."
            )
            raise ValueError(msg) from exc
        if cfg.energyMonitorChannels != constants.EM_DEFAULT_CHANNELS:
            msg = (
                f"Main meter: could not read {cfg.energyMonitorIp} to check the "
                "selected channels, so nothing was saved."
            )
            raise ValueError(msg) from exc
        tsc_logger.warning("Main meter saved without being checked: %s", exc)


def sanitise_loaded(data: dict[str, Any]) -> dict[str, Any]:
    """
    Reset malformed metering fields in a hand-edited system.json, in place.

    Without this, a typo in a display-only source would fail validation of the
    whole file and drop the overload limits back to their defaults.
    Returns the rejected values by field name.
    """
    rejected: dict[str, Any] = {}
    for field in SOURCE_FIELDS:
        if field not in data:
            continue
        try:
            EnergySourceConfig.model_validate(data[field])
        except ValidationError:
            tsc_logger.exception("Ignoring invalid %s in system.json", field)
            rejected[field] = data.pop(field)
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
            rejected["energyMonitorChannels"] = data.pop("energyMonitorChannels")
    return rejected
