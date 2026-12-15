"""The gateway's buzzer as a siren, independent from the Zigbee backend."""

from __future__ import annotations

import time
from typing import Any

from homeassistant.components.siren import ATTR_DURATION, ATTR_VOLUME_LEVEL, SirenEntity, SirenEntityFeature
from homeassistant.core import HomeAssistant, callback
from homeassistant.exceptions import HomeAssistantError
from homeassistant.helpers.entity_platform import AddEntitiesCallback
from homeassistant.helpers.event import async_call_later

from . import GatewayConfigEntry, buzzer
from .entity import GatewayEntity


async def async_setup_entry(hass: HomeAssistant, entry: GatewayConfigEntry, async_add_entities: AddEntitiesCallback) -> None:
    async_add_entities([GatewayBuzzer(entry.runtime_data, "buzzer")])


class GatewayBuzzer(GatewayEntity, SirenEntity):
    _attr_icon = "mdi:alarm-bell"
    _attr_supported_features = (
        SirenEntityFeature.TURN_ON
        | SirenEntityFeature.TURN_OFF
        | SirenEntityFeature.DURATION
        | SirenEntityFeature.VOLUME_SET
    )

    def __init__(self, coordinator, key: str) -> None:
        super().__init__(coordinator, key)
        self._on_until: float | None = None
        self._cancel_expiry = None

    @property
    def is_on(self) -> bool:
        return self._on_until is not None and time.monotonic() < self._on_until

    def _clear_timer(self) -> None:
        if self._cancel_expiry is not None:
            self._cancel_expiry()
            self._cancel_expiry = None
        self._on_until = None

    @callback
    def _expired(self, _now) -> None:
        self._cancel_expiry = None
        self._on_until = None
        self.async_write_ha_state()

    async def async_turn_on(self, **kwargs: Any) -> None:
        duration = max(1, min(86400, int(kwargs.get(ATTR_DURATION, buzzer.DEFAULT_DURATION))))
        volume = buzzer.volume_level(kwargs.get(ATTR_VOLUME_LEVEL))
        try:
            await buzzer.start(self.coordinator.gateway.host, duration, volume)
        except buzzer.BuzzerError as err:
            raise HomeAssistantError(str(err)) from err
        if self._cancel_expiry is not None:
            self._cancel_expiry()
        self._on_until = time.monotonic() + duration
        self._cancel_expiry = async_call_later(self.hass, duration, self._expired)
        self.async_write_ha_state()

    async def async_turn_off(self, **kwargs: Any) -> None:
        try:
            await buzzer.stop(self.coordinator.gateway.host)
        except buzzer.BuzzerError as err:
            raise HomeAssistantError(str(err)) from err
        self._clear_timer()
        self.async_write_ha_state()

    async def async_will_remove_from_hass(self) -> None:
        self._clear_timer()
