"""Unit tests for GatewayCoordinator router startup state transitions."""

from __future__ import annotations

import asyncio
import importlib.util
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


def _load_coordinator():
    aiohttp = ModuleType("aiohttp")
    aiohttp.web = ModuleType("aiohttp.web")
    sys.modules.setdefault("aiohttp", aiohttp)
    sys.modules.setdefault("aiohttp.web", aiohttp.web)

    ha = ModuleType("homeassistant")
    ha.__path__ = []
    components = ModuleType("homeassistant.components")
    components.__path__ = []
    components.persistent_notification = ModuleType("homeassistant.components.persistent_notification")
    mqtt = ModuleType("homeassistant.components.mqtt")
    mqtt_client = ModuleType("homeassistant.components.mqtt.client")
    mqtt_client.async_on_subscribe_done = lambda hass, topic, qos, ready: (ready(), lambda: None)[1]
    components.mqtt = mqtt
    config_entries = ModuleType("homeassistant.config_entries")
    config_entries.ConfigEntry = object
    core = ModuleType("homeassistant.core")
    core.HomeAssistant = object
    core.callback = lambda fn: fn
    exceptions = ModuleType("homeassistant.exceptions")
    exceptions.HomeAssistantError = type("HomeAssistantError", (Exception,), {})
    helpers = ModuleType("homeassistant.helpers")
    helpers.__path__ = []
    helpers.device_registry = ModuleType("homeassistant.helpers.device_registry")
    update_coordinator = ModuleType("homeassistant.helpers.update_coordinator")

    class DataUpdateCoordinator:
        def __class_getitem__(cls, item):
            return cls

        def __init__(self, hass, logger, **kwargs):
            self.hass = hass
            self.data = None

        def async_set_updated_data(self, data):
            self.data = data

    update_coordinator.DataUpdateCoordinator = DataUpdateCoordinator
    update_coordinator.UpdateFailed = type("UpdateFailed", (Exception,), {})

    sys.modules.update(
        {
            "homeassistant": ha,
            "homeassistant.components": components,
            "homeassistant.components.persistent_notification": components.persistent_notification,
            "homeassistant.components.mqtt": mqtt,
            "homeassistant.components.mqtt.client": mqtt_client,
            "homeassistant.config_entries": config_entries,
            "homeassistant.core": core,
            "homeassistant.exceptions": exceptions,
            "homeassistant.helpers": helpers,
            "homeassistant.helpers.device_registry": helpers.device_registry,
            "homeassistant.helpers.update_coordinator": update_coordinator,
        }
    )

    package = ModuleType("gw3_btproxy")
    package.__path__ = [str(PACKAGE_DIR)]
    sys.modules["gw3_btproxy"] = package
    _module("gw3_btproxy.const", PACKAGE_DIR / "const.py")
    gateway = _module("gw3_btproxy.gateway", PACKAGE_DIR / "gateway.py")
    zigbee = _module("gw3_btproxy.zigbee", PACKAGE_DIR / "zigbee.py")
    _module("gw3_btproxy.z2m", PACKAGE_DIR / "z2m.py")
    coordinator = _module("gw3_btproxy.coordinator", PACKAGE_DIR / "coordinator.py")
    return coordinator, gateway, zigbee


coordinator_mod, gateway_mod, zigbee_mod = _load_coordinator()


class CoordinatorRouterOnTests(unittest.IsolatedAsyncioTestCase):
    async def test_router_on_does_not_flash_error_during_startup(self):
        states_seen: list[str] = []
        net = zigbee_mod.Network(channel=11, pan_id=0xCBD3, extended_pan_id="82:9f:85:1c:be:66:8d:87")
        chip = zigbee_mod.Chip(ieee="b4:e3:f9:ff:fe:9a:ca:50", node_type="ROUTER", network=net)
        entry = SimpleNamespace(options={"zigbee_router": False, "zigbee_backend": "z2m"}, data={})

        def update_entry(target, *, options=None, data=None):
            if options is not None:
                target.options = options
                # Mirror __init__.py _options_updated -> _ensure_router() firing immediately
                # while router_on() still holds zigbee_lock.
                self.assertTrue(coord.zigbee_lock.locked())
                self.assertEqual(coord._router_state, coordinator_mod.ROUTER_UP)
                seen_task = loop.create_task(coord._ensure_router())
                tasks.append(seen_task)

        loop = asyncio.get_running_loop()
        tasks: list[asyncio.Task] = []
        hass = SimpleNamespace(config_entries=SimpleNamespace(async_update_entry=update_entry))
        gw = SimpleNamespace(
            host="gw-test-no-error",
            zigbee_host=AsyncMock(
                return_value=gateway_mod.HostStatus(running=True, state="up", version="1.5.3", ieee=chip.ieee, pid="1")
            ),
        )
        coord = coordinator_mod.GatewayCoordinator(hass, entry, gw, "1.5.3")
        coord.data = {"bt": True, "router": coordinator_mod.ROUTER_OFF}

        orig_set = coord.async_set_updated_data

        def record_update(data):
            states_seen.append(data["router"])
            orig_set(data)

        coord.async_set_updated_data = record_update

        async def start_host():
            await asyncio.sleep(0)
            return gateway_mod.HostStatus(running=True, state="up", version="1.5.3", ieee=chip.ieee, pid="1")

        with (
            patch.object(coord, "_check_chip_reachable", new=AsyncMock()),
            patch.object(coord, "_coordinator_uses_chip", new=AsyncMock(return_value=False)),
            patch.object(coord, "_ensure_agent", new=AsyncMock()),
            patch.object(coord, "_reinterview", new=AsyncMock()),
            patch.object(coord, "_link_zigbee"),
            patch.object(coord, "_stop_host", new=AsyncMock()),
            patch.object(coord, "_network", new=AsyncMock(return_value=net)),
            patch.object(coord, "_start_host", new=AsyncMock(side_effect=start_host)),
            patch.object(coordinator_mod.z2m, "ensure_converter", new=AsyncMock()),
            patch.object(zigbee_mod, "probe", new=AsyncMock(return_value=chip)),
        ):
            await coord.router_on()
            # Also check _ensure_router() directly while zigbee_lock is held after _start_host()
            for task in tasks:
                states_seen.append(await task)

        self.assertTrue(entry.options["zigbee_router"])
        self.assertEqual(coord.data["router"], coordinator_mod.ROUTER_UP)
        self.assertNotIn(coordinator_mod.ROUTER_ERROR, states_seen)


if __name__ == "__main__":
    unittest.main()
