"""
Read-only power meters for the optional solar and battery sources.

Kept apart from the main meter controller so nothing here can affect overload
protection.  Redirects are refused: a validated address must not be able to
bounce the request to one that would have been rejected.
"""

import math
from typing import Any

import requests

from tesla_smart_charger import constants
from tesla_smart_charger.models import EnergySourceConfig, EnergySourceType

_TIMEOUT_SECS = 5
_RPC_NOT_FOUND = -105
_HARMLESS_EM_ERRORS = {"phase_sequence"}
_PHASES = ("a", "b", "c")


class MeterError(Exception):
    """A meter could not be read; ``code`` is safe to show to API clients."""

    def __init__(self, code: str) -> None:
        """Store the short, client-safe error code."""
        super().__init__(code)
        self.code = code


def _rpc_error_code(data: dict[str, Any]) -> object:
    error = data.get("error")
    return error.get("code") if isinstance(error, dict) else data.get("code")


def _get_json(ip: str, path: str) -> dict[str, Any]:
    host = f"[{ip}]" if ":" in ip else ip
    try:
        response = requests.get(
            f"http://{host}{path}", timeout=_TIMEOUT_SECS, allow_redirects=False
        )
    except requests.RequestException as exc:
        code = "unreachable"
        raise MeterError(code) from exc
    if response.status_code == 401:
        code = "auth_required"
        raise MeterError(code)
    if response.status_code == 404:
        code = "channel_missing"
        raise MeterError(code)
    try:
        data = response.json()
    except ValueError as exc:
        code = "bad_response"
        raise MeterError(code) from exc
    if isinstance(data, dict) and _rpc_error_code(data) == _RPC_NOT_FOUND:
        code = "channel_missing"
        raise MeterError(code)
    if response.status_code != 200 or not isinstance(data, dict):
        code = "bad_response"
        raise MeterError(code)
    return data


def to_watts(value: object) -> float | None:
    """Return *value* as finite watts, or None when it is not a usable number."""
    if isinstance(value, bool) or not isinstance(value, int | float):
        return None
    return float(value) if math.isfinite(value) else None


def gen1_readings(data: dict[str, Any]) -> list[float | None]:
    """Return each Gen1 channel's watts, None where the meter reports a fault."""
    emeters = data.get("emeters")
    if not isinstance(emeters, list) or not emeters:
        code = "bad_response"
        raise MeterError(code)
    return [
        to_watts(e.get("power"))
        if isinstance(e, dict) and e.get("is_valid", True)
        else None
        for e in emeters
    ]


def _em1_reading(ip: str, channel: int) -> float | None:
    data = _get_json(ip, f"/rpc/EM1.GetStatus?id={channel}")
    if data.get("errors"):
        return None
    if "act_power" not in data:
        code = "bad_response"
        raise MeterError(code)
    return to_watts(data.get("act_power"))


def _em_readings(ip: str) -> list[float | None]:
    data = _get_json(ip, "/rpc/EM.GetStatus?id=0")
    errors = data.get("errors") or []
    if not isinstance(errors, list) or set(map(str, errors)) - _HARMLESS_EM_ERRORS:
        return [None] * len(_PHASES)
    if not any(f"{phase}_act_power" in data for phase in _PHASES):
        code = "bad_response"
        raise MeterError(code)
    return [
        None
        if data.get(f"{phase}_errors")
        else to_watts(data.get(f"{phase}_act_power"))
        for phase in _PHASES
    ]


def probe(meter_type: EnergySourceType, ip: str) -> list[float | None]:
    """Return the watts of every channel the device has."""
    if meter_type == EnergySourceType.SHELLY_GEN2_EM:
        return _em_readings(ip)
    if meter_type == EnergySourceType.SHELLY_EM:
        return gen1_readings(_get_json(ip, "/status"))
    readings = [_em1_reading(ip, 0)]
    try:
        readings.extend(
            _em1_reading(ip, channel) for channel in range(1, constants.EM_MAX_CHANNELS)
        )
    except MeterError as exc:
        if exc.code != "channel_missing":
            raise
    return readings


def read_watts(source: EnergySourceConfig) -> float:
    """Return the source's summed power in watts, with ``invert`` applied."""
    if source.type == EnergySourceType.SHELLY_GEN2_EM1:
        values = [_em1_reading(source.ip, channel) for channel in source.channels]
    else:
        readings = probe(source.type, source.ip)
        if max(source.channels) >= len(readings):
            code = "channel_missing"
            raise MeterError(code)
        values = [readings[channel] for channel in source.channels]
    watts = 0.0
    for value in values:
        if value is None:
            code = "channel_invalid"
            raise MeterError(code)
        watts += value
    return -watts if source.invert else watts
