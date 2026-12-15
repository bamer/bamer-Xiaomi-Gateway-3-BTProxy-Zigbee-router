"""Zigbee2MQTT bridge API over Home Assistant's MQTT integration.

Zigbee2MQTT retains bridge/info, which contains the network the chip must join.
Its request/response API also confirms pairing, re-interviews and converter saves
instead of assuming that an MQTT publish was accepted.
"""

from __future__ import annotations

import asyncio
import json
import logging
from pathlib import Path
from typing import Any
from urllib.parse import urlparse
from uuid import uuid4

from homeassistant.components import mqtt
from homeassistant.components.mqtt.client import async_on_subscribe_done
from homeassistant.core import HomeAssistant, callback

from .const import DEFAULT_Z2M_BASE_TOPIC, ZIGBEE_PORT
from .zigbee import Network, ZigbeeError, _same_host

_LOGGER = logging.getLogger(__name__)

RESPONSE_TIMEOUT = 15
CONVERTER_NAME = "gw3_btproxy.mjs"


def network_from_info(info: dict[str, Any]) -> Network:
    """Convert Zigbee2MQTT's bridge/info network to the form the router host uses."""
    try:
        raw = info["network"]
        epid = raw["extended_pan_id"]
        if isinstance(epid, str):
            # zigbee-herdsman 11.x reports an IEEE-style 0x string; older Z2M reported eight bytes.
            epid = list(bytes.fromhex(epid.lower().removeprefix("0x")))
        if not isinstance(epid, list) or len(epid) != 8 or any(not isinstance(v, int) or not 0 <= v <= 255 for v in epid):
            raise ValueError("extended_pan_id must be an IEEE address or eight bytes")
        return Network(
            channel=int(raw["channel"]),
            pan_id=int(raw["pan_id"]),
            extended_pan_id=":".join(f"{v:02x}" for v in epid),
        )
    except (KeyError, TypeError, ValueError) as err:
        raise ZigbeeError(f"Zigbee2MQTT published invalid network information: {err}") from err


async def bridge_info(hass: HomeAssistant, base_topic: str = DEFAULT_Z2M_BASE_TOPIC) -> dict[str, Any]:
    """Read the retained bridge/info payload; its presence also proves that Z2M uses this base topic."""
    loop = asyncio.get_running_loop()
    result: asyncio.Future[dict[str, Any]] = loop.create_future()

    @callback
    def received(message) -> None:
        try:
            info = json.loads(message.payload)
            if not isinstance(info, dict):
                raise ValueError("payload is not an object")
        except (UnicodeDecodeError, ValueError) as err:
            if not result.done():
                result.set_exception(ZigbeeError(f"Invalid Zigbee2MQTT bridge/info payload: {err}"))
            return
        if not result.done():
            result.set_result(info)

    try:
        unsubscribe = await mqtt.async_subscribe(hass, f"{base_topic}/bridge/info", received, encoding=None)
    except Exception as err:  # noqa: BLE001  HA raises when MQTT is not set up
        raise ZigbeeError("Home Assistant's MQTT integration is not set up") from err
    try:
        return await asyncio.wait_for(result, RESPONSE_TIMEOUT)
    except TimeoutError:
        raise ZigbeeError(
            f"No Zigbee2MQTT bridge/info on {base_topic!r}; check that Zigbee2MQTT is running and the base topic is correct"
        ) from None
    finally:
        unsubscribe()


async def network(hass: HomeAssistant, base_topic: str = DEFAULT_Z2M_BASE_TOPIC) -> Network:
    return network_from_info(await bridge_info(hass, base_topic))


async def uses_chip(hass: HomeAssistant, host: str, base_topic: str = DEFAULT_Z2M_BASE_TOPIC) -> bool:
    """Refuse to turn the chip into a router when Z2M already uses it as its coordinator."""
    info = await bridge_info(hass, base_topic)
    port = str(((info.get("config") or {}).get("serial") or {}).get("port", ""))
    try:
        url = urlparse(port)
        if url.scheme not in ("tcp", "socket") or url.port != ZIGBEE_PORT or not url.hostname:
            return False
    except ValueError:
        return False
    return url.hostname == host or await hass.async_add_executor_job(_same_host, url.hostname, host)


async def _request(hass: HomeAssistant, base_topic: str, endpoint: str, payload: dict[str, Any]) -> dict[str, Any]:
    """Send one bridge request and wait for its matching response."""
    loop = asyncio.get_running_loop()
    result: asyncio.Future[dict[str, Any]] = loop.create_future()
    transaction = f"gw3-btproxy-{uuid4().hex}"

    @callback
    def received(message) -> None:
        try:
            response = json.loads(message.payload)
        except (UnicodeDecodeError, ValueError):
            return
        if isinstance(response, dict) and response.get("transaction") == transaction and not result.done():
            result.set_result(response)

    response_topic = f"{base_topic}/bridge/response/{endpoint}"
    subscribed = loop.create_future()

    @callback
    def subscription_ready() -> None:
        if not subscribed.done():
            subscribed.set_result(None)

    # async_subscribe queues the broker subscription behind HA's 100-500 ms debouncer.
    # Z2M answers in milliseconds, so publishing now would miss every fast response.
    stop_watching = async_on_subscribe_done(hass, response_topic, 0, subscription_ready)
    try:
        unsubscribe = await mqtt.async_subscribe(hass, response_topic, received, encoding=None)
    except Exception as err:  # noqa: BLE001  HA raises when MQTT is not set up
        stop_watching()
        raise ZigbeeError("Could not reach Zigbee2MQTT through Home Assistant's MQTT integration") from err
    try:
        await asyncio.wait_for(subscribed, RESPONSE_TIMEOUT)
    except TimeoutError:
        unsubscribe()
        raise ZigbeeError(f"MQTT subscription to {response_topic} was not confirmed") from None
    finally:
        stop_watching()
    try:
        try:
            await mqtt.async_publish(hass, f"{base_topic}/bridge/request/{endpoint}", json.dumps({**payload, "transaction": transaction}))
        except Exception as err:  # noqa: BLE001
            raise ZigbeeError("Could not send the Zigbee2MQTT request through MQTT") from err
        try:
            response = await asyncio.wait_for(result, RESPONSE_TIMEOUT)
        except TimeoutError:
            raise ZigbeeError(f"Zigbee2MQTT did not answer {endpoint} within {RESPONSE_TIMEOUT} seconds") from None
    finally:
        unsubscribe()
    if response.get("status") != "ok":
        raise ZigbeeError(f"Zigbee2MQTT refused {endpoint}: {response.get('error') or response}")
    return response.get("data") or {}


async def permit_join(hass: HomeAssistant, seconds: int, base_topic: str = DEFAULT_Z2M_BASE_TOPIC) -> None:
    await _request(hass, base_topic, "permit_join", {"time": seconds})


async def reinterview(hass: HomeAssistant, ieee: str, base_topic: str = DEFAULT_Z2M_BASE_TOPIC) -> None:
    # The router host reports aa:bb:...; Z2M resolves devices by their 0x... IEEE address.
    z2m_ieee = ieee if ieee.startswith("0x") else "0x" + ieee.replace(":", "").lower()
    await _request(hass, base_topic, "device/interview", {"id": z2m_ieee})


def _converter_source() -> str:
    return Path(__file__).with_name(CONVERTER_NAME).read_text(encoding="utf-8")


async def ensure_converter(hass: HomeAssistant, base_topic: str = DEFAULT_Z2M_BASE_TOPIC) -> None:
    """Install/update the LED/button definition through Z2M's supported runtime API."""
    code = await hass.async_add_executor_job(_converter_source)
    try:
        await _request(hass, base_topic, "converter/save", {"name": CONVERTER_NAME, "code": code})
    except ZigbeeError as err:
        raise ZigbeeError(
            f"{err}. Enable advanced.enable_external_js in Zigbee2MQTT, then turn the router on again"
        ) from err
    _LOGGER.info("Installed the Xiaomi Gateway 3 router definition in Zigbee2MQTT")
