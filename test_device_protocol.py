"""Wire examples from the DR500 main controller protocol, without Qt."""

import unittest

from signal_control_protocol import (
    LEGACY_BANDS, FrameStreamParser, ProtocolError, attenuation_payload_db, build_frame, decode_frame,
    external_multifrequency_payload, heartbeat_frame, legacy_frequency_payload,
    parse_bandwidth_list, signal6_startup_settings,
)


HEARTBEAT = bytes.fromhex("7E 15 00 0A FF 00 E2 7F")
HEARTBEAT_REPLY = bytes.fromhex("7E 15 00 0A 00 00 E1 7F")
VERSION_QUERY = bytes.fromhex("7E 15 00 0B 00 00 E0 7F")
VERSION_REPLY = bytes.fromhex("7E 15 00 0B 00 02 03 01 DA 7F")
SIGNAL06_ATTENUATION_20_DB = bytes.fromhex("7E 15 06 90 00 04 00 00 4E 20 E3 7F")
SIGNAL06_ATTENUATION_10_DB = bytes.fromhex("7E 15 06 90 00 04 00 00 27 10 1A 7F")
SIGNAL06_ATTENUATION_5_DB = bytes.fromhex("7E 15 06 90 00 04 00 00 13 88 B6 7F")
SIGNAL06_ATTENUATION_1_DB = bytes.fromhex("7E 15 06 90 00 04 00 00 03 E8 66 7F")


class DeviceProtocolTest(unittest.TestCase):
    def test_signal06_startup_attenuation(self):
        frames = {
            20: SIGNAL06_ATTENUATION_20_DB, 10: SIGNAL06_ATTENUATION_10_DB,
            5: SIGNAL06_ATTENUATION_5_DB, 1: SIGNAL06_ATTENUATION_1_DB,
        }
        for pa, frequencies, standard_db, comb_db in (
            (1, (300, 999), 20, 5),
            (2, (1000, 1999), 20, 10),
            (3, (2000, 3999), 20, 10),
            (4, (4000, 5999), 5, 1),
        ):
            for frequency_mhz in frequencies:
                for mode in (0x31, 0x32, 0x33, 0x28):
                    with self.subTest(frequency_mhz=frequency_mhz, mode=mode):
                        expected_db = comb_db if mode == 0x28 else standard_db
                        route, db, payload = signal6_startup_settings(frequency_mhz, mode)
                        self.assertEqual((route, db), (pa, expected_db))
                        self.assertEqual(build_frame(6, 0x90, payload), frames[expected_db])
                self.assertEqual(signal6_startup_settings(frequency_mhz)[1], standard_db)
        for frequency_mhz in (299, 6000):
            with self.assertRaises(ProtocolError):
                signal6_startup_settings(frequency_mhz, 0x28)
        with self.assertRaises(ProtocolError):
            signal6_startup_settings(500, 0x90)

    def test_manual_attenuation_retains_its_limits_and_precision(self):
        for db in (1, 5, 9.999, 40.001):
            with self.assertRaises(ProtocolError):
                attenuation_payload_db(db)
        for db, value in ((10, 10000), (12.345, 12345), (40, 40000)):
            self.assertEqual(attenuation_payload_db(db), value.to_bytes(4, "big"))

    def test_comb_bandwidth_consistency(self):
        frequencies = [1000, 1200, 1400, 1600, 1800]
        for values in ([8], [8] * 5, [16, 16], [1, 2, 4, 6, 12], [20, 40]):
            with self.subTest(values=values):
                text = ",".join(map(str, values))
                self.assertEqual(parse_bandwidth_list(text, len(values)), values)
                payload = external_multifrequency_payload(frequencies[:len(values)], values)
                self.assertEqual(payload[5::3], bytes(values))
        for value in (8, 16):
            payload = external_multifrequency_payload(frequencies, value)
            self.assertEqual(payload[5::3], bytes([value] * len(frequencies)))

        error = "梳状谱选择 20 MHz 或 40 MHz 时，所有频点的带宽必须一致"
        for values in ([8, 4], [4, 8, 4], [12, 16], [16, 16, 2], [8, 16]):
            with self.subTest(values=values):
                with self.assertRaisesRegex(ProtocolError, error):
                    parse_bandwidth_list(",".join(map(str, values)), len(values))
                with self.assertRaisesRegex(ProtocolError, error):
                    external_multifrequency_payload(frequencies[:len(values)], values)

    def test_comb_range_overlap(self):
        for frequencies, bandwidths, rows in (
            ([7000, 7019], 4, "1、2"),
            ([7000, 7000], [4, 2], "1、2"),
            ([7000, 7100, 6986], [4, 1, 2], "1、3"),
            ([7000, 7012], [1, 4], "1、2"),
        ):
            with self.subTest(frequencies=frequencies, bandwidths=bandwidths):
                with self.assertRaisesRegex(ProtocolError, f"梳状谱第 {rows} 行频点范围重叠"):
                    external_multifrequency_payload(frequencies, bandwidths)

        for frequencies, bandwidths in (
            ([7020, 7000], [4, 4]),
            ([7000, 7013], [1, 4]),
            ([7000, 7005], [1, 1]),
        ):
            with self.subTest(frequencies=frequencies, bandwidths=bandwidths):
                payload = external_multifrequency_payload(frequencies, bandwidths)
                for i, (frequency, bandwidth) in enumerate(zip(frequencies, bandwidths)):
                    point = payload[3 + 3 * i:6 + 3 * i]
                    self.assertEqual(point, frequency.to_bytes(2, "big") + bytes([bandwidth]))

    def test_noise_bandwidth_range(self):
        for address, (low, high, _) in LEGACY_BANDS.items():
            for width in (0, 49):
                with self.subTest(address=address, width=width):
                    with self.assertRaisesRegex(ProtocolError, f"Signal{address:02d} .*带宽至少 50 MHz，当前为 {width} MHz"):
                        legacy_frequency_payload([(address, low, low + width)])
            for width in (50, 51, 199, 200, 201, 400, high - low):
                with self.subTest(address=address, width=width):
                    self.assertTrue(legacy_frequency_payload([(address, high - width, high)]))
            for start, stop in ((low - 1, low + 49), (high - 49, high + 1), (low - 1, high), (low, high + 1), (low + 50, low)):
                with self.assertRaisesRegex(ProtocolError, "频率必须在"):
                    legacy_frequency_payload([(address, start, stop)])

    def test_noise_bandwidth_checked_per_channel(self):
        for stop in (7049, 8001):
            with self.assertRaisesRegex(ProtocolError, "Signal04"):
                legacy_frequency_payload([(1, 750, 950), (4, 7000, stop)])
        self.assertEqual(
            legacy_frequency_payload([(1, 750, 800), (4, 7000, 7201)]),
            bytes.fromhex("01 01 02 EE 03 20 04 1B 58 1C 21"),
        )

    def test_function_name_depends_on_address(self):
        for address in (1, 2, 3, 4, 0xFF, 5, 6):
            expected = "梳状谱" if address in (5, 6) else "噪声调频频段设置"
            self.assertEqual(decode_frame(build_frame(address, 0x28)).function_text, expected)

    def test_range_replies_and_invalid_channel_pairs(self):
        for data in ("00 16 A0 16 B0", "00 04 16 A0 16 B0"):
            frame = decode_frame(build_frame(4, 0x28, bytes.fromhex(data)))
            self.assertEqual(frame.frequency_range(), (5792, 5808))
        wide_reply = decode_frame(build_frame(4, 0x28, bytes.fromhex("00 15 E0 17 70")))
        self.assertEqual(wide_reply.frequency_range(), (5600, 6000))
        for data in ("00 03 16 A0 16 B0", "00 04 00 00 00 00", "00 16 B0 16 A0"):
            with self.assertRaises(ProtocolError):
                decode_frame(build_frame(4, 0x28, bytes.fromhex(data))).frequency_range()
        for data in ("00 01 00 02", "00 01 00 01 07", "02 01 01", "00 05 00"):
            with self.assertRaises(ProtocolError):
                decode_frame(build_frame(0xFF, 0x21, bytes.fromhex(data))).legacy_results()
        frame = decode_frame(build_frame(0xFF, 0x21, bytes.fromhex("00 01 00 04 07")))
        self.assertEqual(frame.legacy_results(), {1: 0, 4: 7})

    def test_main_controller_vectors(self):
        self.assertEqual(heartbeat_frame(), HEARTBEAT)
        self.assertEqual(build_frame(0, 0x0B), VERSION_QUERY)
        self.assertTrue(decode_frame(HEARTBEAT_REPLY).is_heartbeat_reply())
        self.assertEqual(decode_frame(VERSION_REPLY).device_version(), "3.1")

    def test_fragmented_and_coalesced_replies(self):
        stream = HEARTBEAT_REPLY + VERSION_REPLY
        for split in range(len(stream) + 1):
            parser = FrameStreamParser()
            frames = parser.feed(stream[:split]) + parser.feed(stream[split:])
            self.assertEqual([f.raw for f in frames], [HEARTBEAT_REPLY, VERSION_REPLY])
        damaged = VERSION_REPLY[:-2] + b"\x00\x7f"
        frames = FrameStreamParser().feed(damaged + VERSION_REPLY)
        self.assertEqual([f.raw for f in frames], [VERSION_REPLY])

    def test_echo_wrong_address_error_and_wrong_length(self):
        for raw in (HEARTBEAT, build_frame(1, 0x0A), build_frame(0, 0x0A, ack=7),
                    build_frame(0, 0x0A, b"\x00"), VERSION_REPLY):
            self.assertFalse(decode_frame(raw).is_heartbeat_reply())
        for raw in (VERSION_QUERY, build_frame(1, 0x0B, b"\x03\x01"),
                    build_frame(0, 0x0B, b"\x03\x01", ack=1), build_frame(0, 0x0B, b"\x03"),
                    build_frame(0, 0x0B, b"\x03\x01\x00"), HEARTBEAT_REPLY):
            with self.assertRaises(ProtocolError):
                decode_frame(raw).device_version()
