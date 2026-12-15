"""Xiaomi Gateway 3 buzzer, through openmiio_agent's local MQTT service.

AlexxIT uses the same local.status command. One short connection per command
keeps this independent from Home Assistant's MQTT broker and from the Zigbee chip.
"""

from __future__ import annotations

import asyncio
import json
import struct
from uuid import uuid4

MQTT_PORT = 1883
TIMEOUT = 5
DEFAULT_DURATION = 10
DEFAULT_VOLUME = 1


class BuzzerError(Exception):
    """The gateway did not accept the alarm command."""


def _string(value: str | bytes) -> bytes:
    raw = value.encode() if isinstance(value, str) else value
    return struct.pack("!H", len(raw)) + raw


def _packet(kind: int, body: bytes, flags: int = 0) -> bytes:
    header = bytes([(kind << 4) | flags])
    remaining = len(body)
    while True:
        digit = remaining % 128
        remaining //= 128
        if remaining:
            digit |= 0x80
        header += bytes([digit])
        if not remaining:
            return header + body


def _connect_packet() -> bytes:
    # MQTT 3.1, as AlexxIT's mini_mqtt client uses with openmiio_agent.
    body = _string("MQIsdp") + bytes([3, 0]) + struct.pack("!H", 60) + _string(f"gw3-{uuid4().hex[:12]}")
    return _packet(1, body)


def _publish_packet(params: str) -> bytes:
    payload = json.dumps({"_to": 1, "method": "local.status", "params": params}, separators=(",", ":")).encode()
    return _packet(3, _string("miio/command") + payload)


def volume_level(value: float | None) -> int:
    """Map Home Assistant's 0..1 volume to Xiaomi's 1 (low) .. 3 (high)."""
    if value is None:
        return DEFAULT_VOLUME
    return 1 + round(max(0.0, min(1.0, float(value))) * 2)


async def _exchange(host: str, params: str) -> None:
    reader, writer = await asyncio.open_connection(host, MQTT_PORT)
    try:
        writer.write(_connect_packet())
        await writer.drain()
        ack = await reader.readexactly(4)
        if ack[0] != 0x20 or ack[3] != 0:
            raise BuzzerError(f"MQTT connection refused: {ack.hex()}")
        writer.write(_publish_packet(params))
        await writer.drain()
        writer.write(_packet(14, b""))
        await writer.drain()
    finally:
        writer.close()
        await writer.wait_closed()


async def alarm(host: str, params: str) -> None:
    try:
        await asyncio.wait_for(_exchange(host, params), TIMEOUT)
    except (OSError, asyncio.TimeoutError, asyncio.IncompleteReadError) as err:
        raise BuzzerError(f"Could not send the alarm command to {host}: {err}") from err


async def start(host: str, duration: int = DEFAULT_DURATION, volume: int = DEFAULT_VOLUME) -> None:
    duration = max(1, min(86400, int(duration)))
    volume = max(1, min(3, int(volume)))
    await alarm(host, f"start_alarm,{duration},{volume}")


async def stop(host: str) -> None:
    await alarm(host, "stop_alarm")
