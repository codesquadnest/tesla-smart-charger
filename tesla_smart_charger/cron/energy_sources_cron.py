"""
Solar/battery polling cron — display only.

Runs on its own thread so a slow or dead source can never hold up the main
meter poll in ``em_cron`` that overload protection depends on.
"""

import threading

from tesla_smart_charger import energy_sources, logger
from tesla_smart_charger.app_config import AppConfig

tsc_logger = logger.get_logger()

POLL_INTERVAL_SECS = 15


def start_cron_energy_sources(
    stop_event: threading.Event, app_config: AppConfig
) -> None:
    """Cron thread: polls the enabled solar and battery sources."""
    tsc_logger.info("Energy sources cron started.")
    while not stop_event.is_set():
        try:
            energy_sources.poll(app_config.system)
        except Exception:
            tsc_logger.exception("Unhandled error in energy sources poll")
        stop_event.wait(POLL_INTERVAL_SECS)
    tsc_logger.info("Energy sources cron stopped.")
