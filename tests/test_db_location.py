"""The overload history must live where it survives a container rebuild."""

import importlib
from pathlib import Path

import pytest

from tesla_smart_charger import constants
from tesla_smart_charger.controllers.sqlite_db_controller import (
    SqliteDatabaseController,
)


def test_database_follows_the_data_dir(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    """TESLA_DATA_DIR moves the database; without it nothing changes."""
    try:
        monkeypatch.setenv("TESLA_DATA_DIR", str(tmp_path))
        importlib.reload(constants)
        assert str(tmp_path / "tesla_smart_charger.db") == constants.DB_FILE_PATH

        monkeypatch.delenv("TESLA_DATA_DIR")
        importlib.reload(constants)
        assert constants.DB_FILE_PATH == "tesla_smart_charger.db"
    finally:
        monkeypatch.undo()
        importlib.reload(constants)


def test_missing_data_dir_is_created(tmp_path: Path) -> None:
    """A fresh install has no data directory yet."""
    path = tmp_path / "data" / "history.db"
    db = SqliteDatabaseController(str(path), "history")
    db.initialize_db()
    db.close_connection()
    assert path.is_file()
