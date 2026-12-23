"""Unit tests for the Zigbee2MQTT bridge client, without a Home Assistant install."""

from __future__ import annotations

import asyncio
import importlib.util
import json
import sys
import unittest
from pathlib import Path
from types import ModuleType, SimpleNamespace
from unittest.mock import AsyncMock, patch

ROOT = Path(__file__).resolve().parents[1]
PACKAGE_DIR = ROOT / "custom_components" / "gw3_btproxy"


def _module(name: str, path: Path) -> ModuleType:
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


def _load_integration():
    # Import zigbee.py/z2m.py without executing the integration's __init__.py.
    ha = ModuleType("homeassistant")
    ha.__path__ = []
    core = ModuleType("homeassistant.core")
    core.HomeAssistant = object
    core.callback = lambda fn: fn
    components = ModuleType("homeassistant.components")
    components.__path__ = []
    mqtt = ModuleType("homeassistant.components.mqtt")
    client = ModuleType("homeassistant.components.mqtt.client")
    client.async_on_subscribe_done = lambda hass, topic, qos, ready: (ready(), lambda: None)[1]
    components.mqtt = mqtt
    sys.modules.update(
        {
            "homeassistant": ha,
            "homeassistant.core": core,
            "homeassistant.components": components,
            "homeassistant.components.mqtt": mqtt,
            "homeassistant.components.mqtt.client": client,
        }
    )
    package = ModuleType("gw3_btproxy")
    package.__path__ = [str(PACKAGE_DIR)]
    sys.modules["gw3_btproxy"] = package
    _module("gw3_btproxy.const", PACKAGE_DIR / "const.py")
    zigbee = _module("gw3_btproxy.zigbee", PACKAGE_DIR / "zigbee.py")
    z2m = _module("gw3_btproxy.z2m", PACKAGE_DIR / "z2m.py")
    return zigbee, z2m, mqtt


zigbee, z2m, mqtt_module = _load_integration()


class FakeHass:
    async def async_add_executor_job(self, fn, *args):
        return fn(*args)


class NetworkTests(unittest.TestCase):
    def test_network_from_retained_bridge_info(self):
        info = {"network": {"channel": 20, "pan_id": 0x1A62, "extended_pan_id": [0, 1, 2, 3, 4, 5, 254, 255]}}
        self.assertEqual(
            z2m.network_from_info(info),
            zigbee.Network(channel=20, pan_id=0x1A62, extended_pan_id="00:01:02:03:04:05:fe:ff"),
        )

    def test_network_from_current_ieee_string_extended_pan_id(self):
        info = {"network": {"channel": 21, "pan_id": 123, "extended_pan_id": "0x00124b0009d69f77"}}
        self.assertEqual(
            z2m.network_from_info(info),
            zigbee.Network(channel=21, pan_id=123, extended_pan_id="00:12:4b:00:09:d6:9f:77"),
        )

    def test_network_rejects_a_short_extended_pan_id(self):
        with self.assertRaisesRegex(zigbee.ZigbeeError, "invalid network information"):
            z2m.network_from_info({"network": {"channel": 11, "pan_id": 1, "extended_pan_id": [1, 2]}})

    def test_uses_chip_recognises_a_tcp_coordinator(self):
        info = {"config": {"serial": {"port": "tcp://gateway.local:8888", "adapter": "ember"}}}
        with patch.object(z2m, "bridge_info", return_value=info):
            self.assertTrue(asyncio.run(z2m.uses_chip(FakeHass(), "gateway.local")))

    def test_uses_chip_ignores_a_usb_coordinator(self):
        info = {"config": {"serial": {"port": "/dev/serial/by-id/usb-sonoff"}}}
        with patch.object(z2m, "bridge_info", return_value=info):
            self.assertFalse(asyncio.run(z2m.uses_chip(FakeHass(), "gateway.local")))


class RequestTests(unittest.IsolatedAsyncioTestCase):
    async def test_reinterview_uses_z2m_ieee_format(self):
        hass = FakeHass()
        with patch.object(z2m, "_request", new=AsyncMock(return_value={})) as request:
            await z2m.reinterview(hass, "b4:e3:f9:ff:fe:9a:ca:50")
        request.assert_awaited_once_with(hass, "zigbee2mqtt", "device/interview", {"id": "0xb4e3f9fffe9aca50"})

    async def test_permit_join_waits_for_the_matching_response(self):
        callbacks = {}
        published = {}
        unsubscribed = []

        async def subscribe(hass, topic, received, encoding=None):
            callbacks[topic] = received
            return lambda: unsubscribed.append(topic)

        async def publish(hass, topic, payload):
            published.update(topic=topic, payload=json.loads(payload))
            response = {
                "transaction": published["payload"]["transaction"],
                "status": "ok",
                "data": {"time": published["payload"]["time"]},
            }
            callbacks["zigbee2mqtt/bridge/response/permit_join"](SimpleNamespace(payload=json.dumps(response)))

        with (
            patch.object(mqtt_module, "async_subscribe", subscribe, create=True),
            patch.object(mqtt_module, "async_publish", publish, create=True),
        ):
            await z2m.permit_join(FakeHass(), 120)

        self.assertEqual(published["topic"], "zigbee2mqtt/bridge/request/permit_join")
        self.assertEqual(published["payload"]["time"], 120)
        self.assertTrue(published["payload"]["transaction"].startswith("gw3-btproxy-"))
        self.assertEqual(unsubscribed, ["zigbee2mqtt/bridge/response/permit_join"])

    async def test_request_waits_for_broker_subscription_confirmation(self):
        callbacks = {}
        ready = {}
        subscription_made = asyncio.Event()

        def on_subscribe_done(hass, topic, qos, callback):
            ready["callback"] = callback
            return lambda: None

        async def subscribe(hass, topic, received, encoding=None):
            callbacks[topic] = received
            subscription_made.set()
            return lambda: None

        async def publish(hass, topic, payload):
            # Regression: Z2M answers immediately; publishing before SUBACK loses the response.
            assert ready.get("called"), "request published before the response subscription was active"
            response = {"transaction": json.loads(payload)["transaction"], "status": "ok", "data": {}}
            callbacks["zigbee2mqtt/bridge/response/permit_join"](SimpleNamespace(payload=json.dumps(response)))

        with (
            patch.object(z2m, "async_on_subscribe_done", on_subscribe_done),
            patch.object(mqtt_module, "async_subscribe", subscribe, create=True),
            patch.object(mqtt_module, "async_publish", publish, create=True),
        ):
            task = asyncio.create_task(z2m.permit_join(FakeHass(), 120))
            await asyncio.wait_for(subscription_made.wait(), 1)
            self.assertFalse(task.done())
            ready["called"] = True
            ready["callback"]()
            await asyncio.wait_for(task, 1)

    async def test_bridge_error_is_not_treated_as_success(self):
        callbacks = {}

        async def subscribe(hass, topic, received, encoding=None):
            callbacks[topic] = received
            return lambda: None

        async def publish(hass, topic, payload):
            response = {
                "transaction": json.loads(payload)["transaction"],
                "status": "error",
                "error": "external JS disabled",
            }
            callbacks["zigbee2mqtt/bridge/response/permit_join"](SimpleNamespace(payload=json.dumps(response)))

        with (
            patch.object(mqtt_module, "async_subscribe", subscribe, create=True),
            patch.object(mqtt_module, "async_publish", publish, create=True),
        ):
            with self.assertRaisesRegex(zigbee.ZigbeeError, "external JS disabled"):
                await z2m.permit_join(FakeHass(), 0)

    async def test_publish_failure_still_unsubscribes(self):
        unsubscribed = []

        async def subscribe(hass, topic, received, encoding=None):
            return lambda: unsubscribed.append(topic)

        async def publish(hass, topic, payload):
            raise RuntimeError("broker unavailable")

        with (
            patch.object(mqtt_module, "async_subscribe", subscribe, create=True),
            patch.object(mqtt_module, "async_publish", publish, create=True),
        ):
            with self.assertRaisesRegex(zigbee.ZigbeeError, "Could not send"):
                await z2m.permit_join(FakeHass(), 120)
        self.assertEqual(unsubscribed, ["zigbee2mqtt/bridge/response/permit_join"])



def _load_config_flow():
    # config_flow imports gateway.py for its exception classes; gateway.py needs aiohttp only
    # at runtime (its local HTTP server), so a bare stub is enough to import it.
    aiohttp = ModuleType("aiohttp")
    aiohttp.web = ModuleType("aiohttp.web")
    sys.modules.setdefault("aiohttp", aiohttp)
    sys.modules.setdefault("aiohttp.web", aiohttp.web)
    entries = ModuleType("homeassistant.config_entries")

    class ConfigFlow:
        def __init_subclass__(cls, **kwargs):
            super().__init_subclass__()

    class OptionsFlow:
        def async_show_form(self, **kwargs):
            return {"type": "form", **kwargs}

        def async_create_entry(self, **kwargs):
            return {"type": "create_entry", **kwargs}

    entries.ConfigFlow = ConfigFlow
    entries.ConfigFlowResult = dict
    entries.OptionsFlow = OptionsFlow
    const = ModuleType("homeassistant.const")
    const.CONF_HOST = "host"
    vol = ModuleType("voluptuous")
    class Required(str):
        def __new__(cls, key, default=None):
            marker = super().__new__(cls, key)
            marker.default = default
            return marker

    vol.Required = Required
    vol.Schema = lambda schema: schema
    vol.In = lambda choices: choices
    sys.modules.update(
        {
            "homeassistant.config_entries": entries,
            "homeassistant.const": const,
            "voluptuous": vol,
        }
    )
    return _module("gw3_btproxy.config_flow", PACKAGE_DIR / "config_flow.py")


config_flow = _load_config_flow()


class OptionsFlowTests(unittest.IsolatedAsyncioTestCase):
    def make_flow(self, options):
        flow = config_flow.Gw3BtProxyOptionsFlow()
        flow.config_entry = SimpleNamespace(options=options)
        return flow

    async def test_options_preserve_the_router_switch_state(self):
        flow = self.make_flow({"zigbee_router": True, "other": "kept"})
        result = await flow.async_step_init({"zigbee_backend": "zha", "z2m_base_topic": "/zigbee2mqtt/", "zigbee_join_permit": False})
        self.assertEqual(
            result["data"],
            {
                "zigbee_router": True,
                "other": "kept",
                "zigbee_backend": "zha",
                "z2m_base_topic": "zigbee2mqtt",
                "zigbee_join_permit": False,
            },
        )

    async def test_join_permit_defaults_to_on(self):
        flow = self.make_flow({})
        result = await flow.async_step_init({"zigbee_backend": "zha", "z2m_base_topic": "zigbee2mqtt"})
        self.assertEqual(result["data"]["zigbee_join_permit"], True)

    async def test_backend_cannot_change_while_the_router_is_on(self):
        flow = self.make_flow({"zigbee_router": True, "zigbee_backend": "zha"})
        result = await flow.async_step_init({"zigbee_backend": "z2m", "z2m_base_topic": "zigbee2mqtt"})
        self.assertEqual(result["errors"], {"base": "router_enabled"})

    async def test_existing_entries_default_to_zha(self):
        flow = self.make_flow({"zigbee_router": False})
        result = await flow.async_step_init()
        schema = result["data_schema"]
        self.assertEqual(schema["zigbee_backend"], ["zha", "z2m"])
        self.assertEqual(next(key for key in schema if key == "z2m_base_topic").default, "zigbee2mqtt")


if __name__ == "__main__":
    unittest.main()
