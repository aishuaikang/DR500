"""Wire examples from the DR500 main controller protocol, without Qt."""

import unittest

from signal_control_protocol import (
    LEGACY_BANDS, FrameStreamParser, ProtocolError, attenuation_payload_db, build_frame, decode_frame,
    external_multifrequency_payload, heartbeat_frame, legacy_frequency_payload,
    narrowband_payload, parse_bandwidth_list, signal6_startup_settings, validate_comb_ranges,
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
    def test_narrowband_only_accepts_pa1(self):
        for enabled in (False, True):
            self.assertEqual(narrowband_payload([(1, enabled)]), bytes((1, 1, 1, enabled)))
        for channels in ([], [0], [2], [1, 2], [1, 1]):
            with self.subTest(channels=channels), self.assertRaises(ProtocolError):
                narrowband_payload([(address, True) for address in channels])

    def test_signal06_startup_attenuation(self):
        frames = {
            20: SIGNAL06_ATTENUATION_20_DB, 10: SIGNAL06_ATTENUATION_10_DB,
            5: SIGNAL06_ATTENUATION_5_DB, 1: SIGNAL06_ATTENUATION_1_DB,
        }
        for pa, frequencies, standard_db, comb_db in (
            (1, (70, 299, 999), 20, 5),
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
        for frequency_mhz in (69, 6000):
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

    def test_comb_single_point_bandwidths(self):
        frequencies = [1500, 1510, 1520]
        for values in ([8], [1, 2, 4, 6]):
            with self.subTest(values=values):
                text = ",".join(map(str, values))
                self.assertEqual(parse_bandwidth_list(text, len(values)), values)

        for values in ([8, 4], [8, 8], [4, 8, 4]):
            with self.subTest(values=values):
                error = "梳状谱选择 20 MHz 时只能设置一个频点"
                with self.assertRaisesRegex(ProtocolError, error):
                    parse_bandwidth_list(",".join(map(str, values)), len(values))
                with self.assertRaisesRegex(ProtocolError, error):
                    external_multifrequency_payload(frequencies[:len(values)], values)

    def test_comb_span_includes_both_sidebands(self):
        for frequencies, bandwidths, span in (
            ([1500, 1520, 1530, 1540], 2, "50"),
            ([1533, 1500], [2, 1], "40.5"),
        ):
            with self.subTest(frequencies=frequencies, bandwidths=bandwidths):
                with self.assertRaises(ProtocolError) as raised:
                    external_multifrequency_payload(frequencies, bandwidths)
                self.assertEqual(str(raised.exception), f"梳状谱总跨度不能超过 40 MHz，当前为 {span} MHz")

        payload = external_multifrequency_payload([1520, 1530, 1500], 2)
        self.assertEqual(payload[5::3], bytes([2, 2, 2]))

    def test_comb_single_point_keeps_full_sidebands_without_span_limit(self):
        for code, width in ((1, 2.5), (2, 5), (4, 10), (6, 15), (8, 20), (9, 22.5), (12, 30), (16, 40)):
            with self.subTest(code=code):
                self.assertEqual(parse_bandwidth_list(str(code), 1), [code])
                self.assertEqual(validate_comb_ranges([1500], [code]), (1500 - width, 1500 + width))
                expected = bytes.fromhex("01 00 01 05 DC") + bytes([code])
                self.assertEqual(external_multifrequency_payload([1500], code), expected)
                self.assertEqual(external_multifrequency_payload([1500], [code]), expected)
        for code in (-1, 256):
            with self.assertRaises(ProtocolError):
                external_multifrequency_payload([1500], code)

    def test_comb_wide_settings_still_forbid_a_second_point(self):
        for code in (8, 9, 12, 16):
            for values in ([2, code], [code, 8], [code, code]):
                with self.subTest(values=values):
                    reason = f"选择 {code * 2.5:g} MHz 时只能设置一个频点"
                    with self.assertRaisesRegex(ProtocolError, reason):
                        parse_bandwidth_list(",".join(map(str, values)), 2)
                    with self.assertRaisesRegex(ProtocolError, reason):
                        external_multifrequency_payload([1500, 1540], values)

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
            ([1500], [8]),
            ([1532, 1500], [2, 1]),
            ([1500, 1508, 1516, 1524, 1532], [1, 2, 1, 2, 1]),
        ):
            with self.subTest(frequencies=frequencies, bandwidths=bandwidths):
                payload = external_multifrequency_payload(frequencies, bandwidths)
                for i, (frequency, bandwidth) in enumerate(zip(frequencies, bandwidths)):
                    point = payload[3 + 3 * i:6 + 3 * i]
                    self.assertEqual(point, frequency.to_bytes(2, "big") + bytes([bandwidth]))

    def test_first_band_limits(self):
        self.assertEqual(LEGACY_BANDS[1][:2], (70, 1000))
        self.assertEqual(legacy_frequency_payload([(1, 70, 1000)]), bytes.fromhex("01 01 00 46 03 E8"))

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
