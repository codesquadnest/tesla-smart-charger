"""Application configuration manager for Tesla Smart Charger."""

import errno
import json
import os
import threading
import uuid
from contextlib import suppress
from pathlib import Path
from typing import Any

from pydantic import ValidationError

from tesla_smart_charger import energy_config, logger
from tesla_smart_charger.models import (
    AuthConfig,
    OverloadAuthConfig,
    SystemConfig,
    TeslaRegion,
    VehicleConfig,
)

tsc_logger = logger.get_logger()


_TESLA_SIGN_IN_FIELDS = (
    "teslaAccessToken",
    "teslaRefreshToken",
    "teslaClientId",
    "teslaHttpProxy",
    "region",
)
_IN_PLACE_ERRORS = {errno.EACCES, errno.EPERM, errno.EBUSY, errno.EXDEV}


def _replace_file(path: Path, content: str) -> None:
    """Write *content* to a new file next to *path*, then swap it in."""
    target = path.resolve()
    tmp = target.with_name(f".{target.name}.tmp")
    tmp.unlink(missing_ok=True)
    existing = target.stat() if target.exists() else None
    mode = 0o600 if existing else 0o666
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, mode)
    try:
        with os.fdopen(fd, "w") as f:
            f.write(content)
            f.flush()
            if existing:
                created = tmp.stat()
                owner = (existing.st_uid, existing.st_gid)
                if (created.st_uid, created.st_gid) != owner:
                    os.chown(tmp, *owner)
                tmp.chmod(existing.st_mode & 0o7777)
            os.fsync(f.fileno())
        tmp.replace(target)
    except BaseException:
        with suppress(OSError):
            tmp.unlink(missing_ok=True)
        raise
    with suppress(OSError):
        directory = os.open(target.parent, os.O_RDONLY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)


def write_atomically(path: Path, data: object) -> None:
    """
    Save *data* as JSON so that a crash leaves either the old or the new file.

    A truncated system.json would load as defaults, which turns off Basic Auth
    and the overload token.  Falls back to writing in place where the file cannot
    be swapped, such as when it is a bind mount of its own.
    """
    content = json.dumps(data, indent=2)
    try:
        _replace_file(path, content)
    except OSError as exc:
        if exc.errno not in _IN_PLACE_ERRORS:
            raise
        tsc_logger.warning("Cannot replace %s (%s) — writing in place.", path, exc)
        path.write_text(content)


class DuplicateVinError(ValueError):
    """Raised when a vehicle to be added has the VIN of an existing one."""


class AppConfig:
    """
    Application configuration manager.

    Handles loading, saving, and migrating configuration.
    Stores system-wide settings in ``config/system.json`` and
    per-vehicle credentials & settings in ``config/vehicles.json``.

    On first run it automatically migrates an existing ``config.json``
    (legacy flat format) to the new structured layout.
    """

    def __init__(self, config_dir: str = "config") -> None:
        """Bind this manager to *config_dir* (not loaded until `load()` is called)."""
        self._config_dir = Path(config_dir)
        self._system_file = self._config_dir / "system.json"
        self._vehicles_file = self._config_dir / "vehicles.json"
        self._legacy_file = Path("config.json")
        self._system: SystemConfig | None = None
        self._vehicles: list[VehicleConfig] = []
        self._rejected: dict[str, Any] = {}
        self._lock = threading.RLock()

    # ─── Properties ───────────────────────────────────────────────────────────

    @property
    def system(self) -> SystemConfig:
        """Return the loaded system configuration."""
        if self._system is None:
            msg = "Configuration not loaded. Call load() first."
            raise RuntimeError(msg)
        return self._system

    @property
    def vehicles(self) -> list[VehicleConfig]:
        """Return the loaded list of vehicle configurations."""
        return self._vehicles

    @property
    def warnings(self) -> list[str]:
        """Return a message for each system.json field that had to be ignored."""
        return [energy_config.LOAD_WARNINGS[field] for field in self._rejected]

    @property
    def is_configured(self) -> bool:
        """Return whether the onboarding wizard has been completed."""
        return self._system is not None and self._system.configured

    # ─── Load ─────────────────────────────────────────────────────────────────

    def load(self) -> None:
        """Load configuration; auto-migrates legacy config.json when needed."""
        self._config_dir.mkdir(parents=True, exist_ok=True)
        if self._legacy_file.exists() and not self._system_file.exists():
            tsc_logger.info("Legacy config.json detected — migrating to new format.")
            self._migrate_from_legacy()
        else:
            self._load_system()
            self._load_vehicles()

    @staticmethod
    def _load_overload_auth(raw: object) -> OverloadAuthConfig:
        """Parse the token settings; invalid ones refuse every call, not allow it."""
        try:
            return OverloadAuthConfig.model_validate(raw)
        except ValidationError:
            tsc_logger.error(  # noqa: TRY400 - the traceback would print the hash
                "Invalid overloadAuth in system.json — /overload refuses all calls."
            )
            return OverloadAuthConfig(enabled=True)

    def _load_system(self) -> None:
        overload_auth = OverloadAuthConfig()
        try:
            with self._system_file.open("r") as f:
                data = json.load(f)
            if "overloadAuth" in data:
                overload_auth = self._load_overload_auth(data["overloadAuth"])
                data["overloadAuth"] = overload_auth
            # Handle nested auth dict
            if "auth" in data and isinstance(data["auth"], dict):
                data["auth"] = AuthConfig(**data["auth"])
            self._rejected = energy_config.sanitise_loaded(data)
            self._system = SystemConfig(**data)
        except FileNotFoundError:
            tsc_logger.info("system.json not found — using defaults.")
            self._system = SystemConfig()
        # Deliberately broad: any load/parse failure must fall back to
        # defaults rather than prevent the app from starting.
        except Exception:
            tsc_logger.exception("Failed to load system.json")
            self._system = SystemConfig(overloadAuth=overload_auth)

    def _load_vehicles(self) -> None:
        try:
            with self._vehicles_file.open("r") as f:
                raw = json.load(f)
            self._vehicles = [VehicleConfig(**v) for v in raw]
        except FileNotFoundError:
            tsc_logger.info(
                "vehicles.json not found — starting with empty vehicle list."
            )
            self._vehicles = []
        # Deliberately broad: any load/parse failure must fall back to
        # an empty vehicle list rather than prevent the app from starting.
        except Exception:
            tsc_logger.exception("Failed to load vehicles.json")
            self._vehicles = []

    def _migrate_from_legacy(self) -> None:
        """Migrate the old flat config.json → system.json + vehicles.json."""
        try:
            with self._legacy_file.open("r") as f:
                old: dict[str, Any] = json.load(f)
        # Deliberately broad: a corrupt/unreadable legacy file must fall back
        # to defaults rather than prevent the app from starting.
        except Exception:
            tsc_logger.exception("Migration failed — could not read config.json")
            self._system = SystemConfig()
            return

        def _f(key: str, default: float) -> float:
            try:
                return float(old.get(key, default))
            except (TypeError, ValueError):
                return default

        def _i(key: str, default: int) -> int:
            try:
                return int(float(old.get(key, default)))
            except (TypeError, ValueError):
                return default

        self._system = SystemConfig(
            homeMaxAmps=_f("homeMaxAmps", 30.0),
            voltage=230.0,  # EU default; user can change after migration
            region=TeslaRegion.EU,
            energyMonitorIp=old.get("energyMonitorIp", ""),
            energyMonitorType=old.get("energyMonitorType", "shelly_em"),
            sleepTimeSecs=_i("sleepTimeSecs", 30),
            downStepPercentage=_f("downStepPercentage", 0.5),
            upStepPercentage=_f("upStepPercentage", 0.25),
            hostIp=old.get("hostIp", "localhost"),
            apiPort=_i("apiPort", 8000),
            configured=True,  # existing config.json means onboarding was already done
        )

        vehicle = VehicleConfig(
            id=str(uuid.uuid4()),
            name="My Tesla",
            teslaVehicleId=str(old.get("teslaVehicleId", "")),
            teslaAccessToken=old.get("teslaAccessToken", ""),
            teslaRefreshToken=old.get("teslaRefreshToken", ""),
            teslaHttpProxy=old.get("teslaHttpProxy", ""),
            teslaClientId=old.get("teslaClientId", ""),
            chargerMaxAmps=_f("chargerMaxAmps", 25.0),
            chargerMinAmps=_f("chargerMinAmps", 6.0),
            priority=1,
        )
        self._vehicles = [vehicle]

        self.save_system()
        self.save_vehicles()
        tsc_logger.info(
            "Migration complete. New config files written to %s/", self._config_dir
        )

    # ─── Save ─────────────────────────────────────────────────────────────────

    def save_system(self) -> None:
        """
        Persist system configuration to system.json.

        Rejected fields keep their original value until they are set again, so
        an unrelated save cannot turn a fallback into the configured value.
        """
        with self._lock:
            self._write_system(self._system, self._rejected)

    def _write_system(self, system: SystemConfig, rejected: dict[str, Any]) -> None:
        self._config_dir.mkdir(parents=True, exist_ok=True)
        write_atomically(self._system_file, {**system.model_dump(), **rejected})

    def save_vehicles(self) -> None:
        """Persist vehicle list to vehicles.json."""
        with self._lock:
            self._write_vehicles(self._vehicles)

    def _write_vehicles(self, vehicles: list[VehicleConfig]) -> None:
        self._config_dir.mkdir(parents=True, exist_ok=True)
        write_atomically(self._vehicles_file, [v.model_dump() for v in vehicles])

    def _commit_vehicles(self, vehicles: list[VehicleConfig]) -> None:
        """Save *vehicles*, and only use them once they are on disk."""
        self._write_vehicles(vehicles)
        self._vehicles = vehicles

    # ─── Vehicle CRUD ──────────────────────────────────────────────────────────

    def get_vehicle(self, vehicle_id: str) -> VehicleConfig | None:
        """Return the vehicle with *vehicle_id*, or None if not found."""
        for v in self._vehicles:
            if v.id == vehicle_id:
                return v
        return None

    def add_vehicle(self, vehicle: VehicleConfig) -> VehicleConfig:
        """Append *vehicle* to the vehicle list and persist it."""
        with self._lock:
            self._commit_vehicles([*self._vehicles, vehicle])
        return vehicle

    def add_or_update_vehicle(
        self, vehicle: VehicleConfig, *, update_existing: bool = False
    ) -> tuple[VehicleConfig, bool]:
        """
        Add *vehicle*; its VIN must be new unless *update_existing* is set.

        With *update_existing*, repeating a request is safe.  Only fields set
        on *vehicle* are changed.  The Tesla tokens only work with the client ID,
        proxy and region they were issued for, so without both new tokens all of
        these keep their stored values.
        Returns the stored vehicle and whether it was newly added.
        """
        vin = vehicle.vin.strip().upper()
        vehicle = vehicle.model_copy(update={"vin": vin})
        with self._lock:
            existing = next(
                (v for v in self._vehicles if vin and v.vin.strip().upper() == vin),
                None,
            )
            if existing is None:
                return self.add_vehicle(vehicle), True
            if not update_existing:
                msg = (
                    "A vehicle with this VIN already exists. Edit that one, or "
                    "remove it first."
                )
                raise DuplicateVinError(msg)
            updates = vehicle.model_dump(exclude_unset=True, exclude={"id"})
            if not (vehicle.teslaAccessToken and vehicle.teslaRefreshToken):
                for field in _TESLA_SIGN_IN_FIELDS:
                    updates.pop(field, None)
            return self.update_vehicle(existing.id, updates), False

    def update_vehicle(
        self, vehicle_id: str, updates: dict[str, Any]
    ) -> VehicleConfig | None:
        """Apply *updates* to the vehicle with *vehicle_id* and persist it."""
        with self._lock:
            current = self.get_vehicle(vehicle_id)
            if current is None:
                return None
            updated = current.model_copy(update=updates)
            self._commit_vehicles(
                [updated if v is current else v for v in self._vehicles]
            )
            return updated

    def remove_vehicle(self, vehicle_id: str) -> bool:
        """Remove the vehicle with *vehicle_id*; return whether it was found."""
        with self._lock:
            remaining = [v for v in self._vehicles if v.id != vehicle_id]
            if len(remaining) == len(self._vehicles):
                return False
            self._commit_vehicles(remaining)
            return True

    def update_vehicle_tokens(
        self, refreshed: VehicleConfig, access_token: str, refresh_token: str
    ) -> bool:
        """
        Store the tokens obtained by refreshing *refreshed*.

        Returns False, changing nothing, if the vehicle was removed or signed in
        again meanwhile: these tokens belong to the earlier sign-in.

        If the save fails the tokens are still used from memory, because the old
        ones may already be spent, and the error is raised.
        """
        with self._lock:
            current = self.get_vehicle(refreshed.id)
            if current is None or (
                current.teslaRefreshToken,
                current.teslaClientId,
            ) != (refreshed.teslaRefreshToken, refreshed.teslaClientId):
                return False
            updated = current.model_copy(
                update={
                    "teslaAccessToken": access_token,
                    "teslaRefreshToken": refresh_token,
                }
            )
            vehicles = [updated if v is current else v for v in self._vehicles]
            try:
                self._commit_vehicles(vehicles)
            except OSError:
                self._vehicles = vehicles
                raise
            return True

    # ─── System helpers ────────────────────────────────────────────────────────

    def update_system(self, updates: dict[str, Any]) -> SystemConfig:
        """
        Merge *updates* into the system config and persist.

        Readers see the new config only once it is on disk, so a failed save
        never takes effect, not even briefly.
        """
        with self._lock:
            current = self._system.model_dump()
            # Handle nested auth updates
            if "auth" in updates and isinstance(updates["auth"], dict):
                current["auth"].update(updates.pop("auth"))
            current.update(updates)
            system = SystemConfig(**current)
            rejected = {k: v for k, v in self._rejected.items() if k not in updates}
            self._write_system(system, rejected)
            self._system = system
            self._rejected = rejected
            return system

    def mark_configured(self) -> None:
        """Mark the setup as completed (called after onboarding wizard finishes)."""
        self.update_system({"configured": True})
