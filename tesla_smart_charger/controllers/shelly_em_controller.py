"""
Shelly EM Controller Implementation.

This controller monitors and manages the power consumption of the Shelly EM device.
"""

import requests
from retrying import retry

from tesla_smart_charger import constants
from tesla_smart_charger.controllers.em_controller import (
    EnergyMonitorController,
    MeterReadError,
)
from tesla_smart_charger.controllers.source_meter import to_watts


class ShellyEMController(EnergyMonitorController):
    """Implementation of the Shelly EM energy monitor controller."""

    def __init__(self, host: str, channels: list[int] | None = None) -> None:
        """
        Initialize the Shelly EM controller.

        Args:
            host (str): The IP address or hostname of the Shelly EM device.
            channels (list[int] | None): Channels summed as the home's consumption.

        """
        self.type = "shelly_em"
        self.state = constants.EM_CONTROLLER_STATE_IDLE
        self.consumption = 0.0
        self.last_consumption = 0.0
        self.channels = list(channels or constants.EM_DEFAULT_CHANNELS)
        self.url = f"http://{host}/status/"

    def get_state(self) -> str:
        """
        Get the current state of the controller.

        Returns:
            str: The current state of the controller.

        """
        return self.state

    def set_state(self, state: str) -> None:
        """
        Set the current state of the controller.

        Args:
            state (str): The new state of the controller.

        """
        self.state = state

    def read_emeters(self) -> list[dict]:
        """
        Return the device's meter channels.

        Raises:
            MeterReadError: If the device cannot be read or reports no channels.

        """
        try:
            response = requests.get(self.url, timeout=10)
            if response.status_code == 401:
                code = "auth_required"
                raise MeterReadError(code)
            response.raise_for_status()  # Raises an HTTPError for bad responses
            data = response.json()
        except requests.JSONDecodeError as e:
            code = "bad_response"
            raise MeterReadError(code, e) from e
        except requests.RequestException as e:
            code = "unreachable"
            raise MeterReadError(code, e) from e

        emeters = data.get("emeters") if isinstance(data, dict) else None
        if (
            not isinstance(emeters, list)
            or not emeters
            or not all(isinstance(e, dict) for e in emeters)
        ):
            code = "bad_response"
            raise MeterReadError(code, "reply has no emeters")
        return emeters

    @retry(
        wait_exponential_multiplier=constants.REQUEST_DELAY_MS,
        wait_exponential_max=10000,
        stop_max_attempt_number=1,
    )
    def get_consumption(self) -> float:
        """
        Get the current power consumption of the house.

        A channel the device flags as invalid is still summed, so an overload
        visible on the other channels is acted on, but ``fault`` is set.

        Returns:
            float: The current power consumption in watts.

        Raises:
            MeterReadError: If there is an error retrieving the consumption data.

        """
        emeters = self.read_emeters()
        fault = None
        total = 0.0
        for channel in self.channels:
            if channel >= len(emeters):
                code = "channel_missing"
                raise MeterReadError(code, f"channel {channel + 1}")
            watts = to_watts(emeters[channel].get("power"))
            if watts is None:
                code = "bad_response"
                raise MeterReadError(code, f"channel {channel + 1} has no power")
            if not emeters[channel].get("is_valid", True):
                fault = "channel_invalid"
            total += watts

        self.fault = fault
        self.last_consumption = self.consumption
        self.consumption = total
        return self.consumption
