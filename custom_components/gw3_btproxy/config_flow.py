"""Config flow: the gateway's IP address; telnet must be open (Xiaomi Gateway 3 integration)."""

from __future__ import annotations

from typing import Any

import voluptuous as vol

from homeassistant.config_entries import ConfigFlow, ConfigFlowResult, OptionsFlow
from homeassistant.const import CONF_HOST
from homeassistant.core import callback

from .const import (
    BACKEND_ZHA,
    BACKEND_Z2M,
    CONF_Z2M_BASE_TOPIC,
    CONF_ZIGBEE_BACKEND,
    CONF_ZIGBEE_JOIN_PERMIT,
    CONF_ZIGBEE_ROUTER,
    DEFAULT_Z2M_BASE_TOPIC,
    DOMAIN,
    SUPPORTED_FIRMWARES,
)
from .gateway import Gateway, GatewayError, UnsupportedFirmware, UnsupportedModel


class Gw3BtProxyConfigFlow(ConfigFlow, domain=DOMAIN):
    VERSION = 1

    @staticmethod
    @callback
    def async_get_options_flow(config_entry) -> OptionsFlow:
        return Gw3BtProxyOptionsFlow()

    async def async_step_user(self, user_input: dict[str, Any] | None = None) -> ConfigFlowResult:
        errors: dict[str, str] = {}
        placeholders = {"model": "", "version": "", "tested": ", ".join(SUPPORTED_FIRMWARES)}
        if user_input is not None:
            host = user_input[CONF_HOST].strip()
            try:
                gateway = Gateway(host)
                mac = await gateway.mac()
                if mac:
                    await gateway.check_model()
            except UnsupportedFirmware as err:
                errors["base"] = "unsupported_firmware"
                placeholders["version"] = str(err)
            except UnsupportedModel as err:
                errors["base"] = "unsupported_model"
                placeholders["model"] = str(err)
            except GatewayError:
                errors["base"] = "cannot_connect"
            else:
                if not mac:
                    errors["base"] = "not_gateway"
                else:
                    await self.async_set_unique_id(mac)
                    self._abort_if_unique_id_configured(updates={CONF_HOST: host})
                    return self.async_create_entry(title=f"Xiaomi Gateway 3 ({host})", data={CONF_HOST: host})
        return self.async_show_form(
            step_id="user",
            data_schema=vol.Schema({vol.Required(CONF_HOST, default=self._suggested_host()): str}),
            errors=errors,
            description_placeholders=placeholders,
        )

    def _suggested_host(self) -> str:
        """Offer the host of an existing Xiaomi Gateway 3 integration entry."""
        for entry in self.hass.config_entries.async_entries("xiaomi_gateway3"):
            host = entry.options.get("host") or entry.data.get("host")
            if host:
                return host
        return ""


class Gw3BtProxyOptionsFlow(OptionsFlow):
    """Choose the coordinator backend without changing existing ZHA entries."""

    async def async_step_init(self, user_input: dict[str, Any] | None = None) -> ConfigFlowResult:
        options = self.config_entry.options
        current = options.get(CONF_ZIGBEE_BACKEND, BACKEND_ZHA)
        errors: dict[str, str] = {}
        if user_input is not None:
            backend = user_input[CONF_ZIGBEE_BACKEND]
            base_topic = user_input[CONF_Z2M_BASE_TOPIC].strip().strip("/")
            if options.get(CONF_ZIGBEE_ROUTER) and backend != current:
                errors["base"] = "router_enabled"
            elif not base_topic or any(c in base_topic for c in ("+", "#", "\x00")):
                errors[CONF_Z2M_BASE_TOPIC] = "invalid_base_topic"
            else:
                permit = user_input.get(CONF_ZIGBEE_JOIN_PERMIT, True)
                return self.async_create_entry(
                    data={
                        **options,
                        CONF_ZIGBEE_BACKEND: backend,
                        CONF_Z2M_BASE_TOPIC: base_topic,
                        CONF_ZIGBEE_JOIN_PERMIT: permit,
                    }
                )
        return self.async_show_form(
            step_id="init",
            data_schema=vol.Schema(
                {
                    vol.Required(CONF_ZIGBEE_BACKEND, default=current): vol.In([BACKEND_ZHA, BACKEND_Z2M]),
                    vol.Required(
                        CONF_Z2M_BASE_TOPIC,
                        default=options.get(CONF_Z2M_BASE_TOPIC, DEFAULT_Z2M_BASE_TOPIC),
                    ): str,
                    vol.Required(
                        CONF_ZIGBEE_JOIN_PERMIT,
                        default=options.get(CONF_ZIGBEE_JOIN_PERMIT, True),
                    ): bool,
                }
            ),
            errors=errors,
        )
