"""Tests for the Xiaomi local alarm command transport."""

from __future__ import annotations

import importlib.util
import unittest
from pathlib import Path
from unittest.mock import AsyncMock, patch

MODULE_PATH = Path(__file__).resolve().parents[1] / "custom_components" / "gw3_btproxy" / "buzzer.py"
spec = importlib.util.spec_from_file_location("gw3_buzzer", MODULE_PATH)
buzzer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(buzzer)


class PacketTests(unittest.TestCase):
    def test_start_alarm_packet_matches_the_audible_test(self):
        packet = buzzer._publish_packet("start_alarm,2,1")
        self.assertTrue(packet.startswith(b"0"))
        self.assertIn(b"miio/command", packet)
        self.assertTrue(packet.endswith(b'{"_to":1,"method":"local.status","params":"start_alarm,2,1"}'))

    def test_volume_mapping(self):
        self.assertEqual(buzzer.volume_level(None), 1)
        self.assertEqual(buzzer.volume_level(0), 1)
        self.assertEqual(buzzer.volume_level(0.5), 2)
        self.assertEqual(buzzer.volume_level(1), 3)
        self.assertEqual(buzzer.volume_level(99), 3)


class FakeWriter:
    def __init__(self):
        self.data = bytearray()
        self.closed = False

    def write(self, data):
        self.data.extend(data)

    async def drain(self):
        pass

    def close(self):
        self.closed = True

    async def wait_closed(self):
        pass


class ExchangeTests(unittest.IsolatedAsyncioTestCase):
    async def test_start_and_stop_use_one_connection_per_command(self):
        writer = FakeWriter()
        reader = type("Reader", (), {"readexactly": AsyncMock(return_value=b"\x20\x02\x00\x00")})()
        with patch("asyncio.open_connection", new=AsyncMock(return_value=(reader, writer))) as connect:
            await buzzer.start("gateway.local", 2, 1)
        connect.assert_awaited_once_with("gateway.local", 1883)
        self.assertTrue(writer.data.endswith(b'{"_to":1,"method":"local.status","params":"start_alarm,2,1"}\xe0\x00'))
        self.assertTrue(writer.closed)

    async def test_connection_refusal_is_an_error(self):
        writer = FakeWriter()
        reader = type("Reader", (), {"readexactly": AsyncMock(return_value=b"\x20\x02\x00\x05")})()
        with patch("asyncio.open_connection", new=AsyncMock(return_value=(reader, writer))):
            with self.assertRaisesRegex(buzzer.BuzzerError, "connection refused"):
                await buzzer.stop("gateway.local")
        self.assertTrue(writer.closed)


if __name__ == "__main__":
    unittest.main()
