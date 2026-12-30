"""Exercise the Qt controller over loopback TCP only."""

import os
import socket
import time
import unittest
from itertools import combinations
from unittest.mock import patch

os.environ.setdefault("QT_QPA_PLATFORM", "offscreen")

from PyQt5.QtTest import QTest
from PyQt5.QtWidgets import QApplication, QGroupBox, QLabel, QPushButton

from SignalControlHost import MainWindow
from signal_control_protocol import build_frame
from test_device_protocol import (
    HEARTBEAT, HEARTBEAT_REPLY, SIGNAL06_ATTENUATION_1_DB, SIGNAL06_ATTENUATION_5_DB,
    SIGNAL06_ATTENUATION_10_DB,
    VERSION_QUERY, VERSION_REPLY,
)


class DeviceConnectionTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.app = QApplication.instance() or QApplication([])

    def setUp(self):
        self.listener = socket.socket()
        self.addCleanup(self.listener.close)
        self.listener.bind(("127.0.0.1", 0))
        self.listener.listen()
        self.listener.settimeout(2)
        self.window = MainWindow()
        self.addCleanup(self.window.close)
        self.window.host_edit.setText("127.0.0.1")
        self.window.port_spin.setValue(self.listener.getsockname()[1])
        self.assertFalse(self.window.version_button.isEnabled())
        self.window.connect_button.click()
        self.device = self.accept_device()

    def wait_until(self, condition):
        deadline = time.monotonic() + 3
        while not condition():
            if time.monotonic() > deadline:
                self.fail(self.window.log_edit.toPlainText())
            QTest.qWait(10)

    def accept_device(self):
        device, _ = self.listener.accept()
        self.addCleanup(device.close)
        device.settimeout(2)
        self.wait_until(self.window.version_button.isEnabled)
        self.expect_request(device, HEARTBEAT)
        return device

    def expect_request(self, device, expected):
        data = b""
        while len(data) < len(expected):
            chunk = device.recv(len(expected) - len(data))
            self.assertTrue(chunk)
            data += chunk
        self.assertEqual(data, expected)

    def test_narrowband_pa1_controls(self):
        group = next(g for g in self.window.findChildren(QGroupBox) if g.title() == "窄带功放控制")
        labels = [label.text() for label in group.findChildren(QLabel)]
        self.assertIn("PA1　2400–2500 MHz、5150–5250 MHz、5720–5860 MHz", labels)
        buttons = {b.text(): b for b in group.findChildren(QPushButton)}
        self.assertEqual(set(buttons), {"打开", "关闭"})
        for action, value in (("打开", 1), ("关闭", 0)):
            buttons[action].click()
            self.expect_request(self.device, build_frame(0xFF, 0x2C, bytes((1, 1, 1, value))))
            self.assertIs(self.window.pending_narrow_enabled, bool(value))
            self.device.sendall(build_frame(0xFF, 0x2C))
            self.wait_until(lambda: self.window.narrow_status.text() == action)
            self.assertIsNone(self.window.pending_narrow_enabled)

    def test_handshake_and_version(self):
        w = self.window
        w.heartbeat_log_check.setChecked(True)
        self.device.sendall(HEARTBEAT)
        self.wait_until(lambda: "回显" in w.log_edit.toPlainText())
        self.assertEqual(w.last_heartbeat_ack, 0)
        self.device.sendall(HEARTBEAT_REPLY[:4])
        w.version_button.click()
        self.expect_request(self.device, VERSION_QUERY)
        self.assertFalse(w.version_button.isEnabled())
        self.device.sendall(HEARTBEAT_REPLY[4:] + VERSION_QUERY + VERSION_REPLY)
        self.wait_until(lambda: "V3.1" in w.version_label.text())
        self.assertEqual(w.device_status.text(), "● 设备正常")
        w.version_button.click()
        self.expect_request(self.device, VERSION_QUERY)
        self.device.sendall(bytes.fromhex("7E 15 00 0B 01 00 DF 7F"))
        self.wait_until(lambda: "不支持" in w.version_label.text())
        w.version_button.click()
        self.expect_request(self.device, VERSION_QUERY)
        w.version_timer.start(10)
        self.wait_until(lambda: w.version_label.text() == "查询超时")
        self.assertTrue(w.version_button.isEnabled())
        self.assertTrue(w.transport.connected)
        w.disconnect_button.click()
        self.wait_until(w.connect_button.isEnabled)
        self.assertFalse(w.reconnect_timer.isActive())
        self.assertEqual(w.version_label.text(), "版本未查询")

    def test_selected_legacy_commands_address_only_the_selected_channels(self):
        w = self.window
        selections = (group for size in range(1, 5) for group in combinations((1, 2, 3, 4), size))
        for selected in selections:
            with self.subTest(selected=selected):
                w._select_all_legacy(False)
                frequencies = bytearray([1])
                for address in selected:
                    card = w.legacy_cards[address]
                    card.select_box.setChecked(True)
                    frequencies.append(address)
                    frequencies.extend(card.start_spin.value().to_bytes(2, "big"))
                    frequencies.extend(card.stop_spin.value().to_bytes(2, "big"))
                destination = selected[0] if len(selected) == 1 else 0xFF
                w._batch_legacy_frequency()
                self.expect_request(self.device, build_frame(destination, 0x28, bytes(frequencies)))
                for enabled in (True, False):
                    w._batch_legacy_enable(enabled)
                    params = b"\x02" + b"".join(bytes([a, enabled]) for a in selected)
                    self.expect_request(self.device, build_frame(destination, 0x21, params))

    def test_noise_bandwidth_limits_in_single_and_batch_controls(self):
        w = self.window
        first, second = w.legacy_cards[1], w.legacy_cards[2]
        for card in w.legacy_cards.values():
            for spin in (card.start_spin, card.stop_spin):
                self.assertIn("带宽至少 50 MHz", spin.toolTip())

        first.select_box.setChecked(True)
        first.stop_spin.setValue(first.start_spin.value() + 49)
        with patch.object(w, "_show_error") as error, patch.object(w, "_send_command") as send:
            w._batch_legacy_frequency()
            send.assert_not_called()
            self.assertIn("Signal01", error.call_args.args[0])

        first.stop_spin.setValue(first.start_spin.value() + 50)
        second.select_box.setChecked(True)
        second.stop_spin.setValue(second.start_spin.value() + 49)
        with patch.object(w, "_show_error") as error, patch.object(w, "_send_command") as send:
            w._batch_legacy_frequency()
            send.assert_not_called()
            self.assertIn("Signal02", error.call_args.args[0])

        second.stop_spin.setValue(second.start_spin.value() + 201)
        w._batch_legacy_frequency()
        self.expect_request(self.device, build_frame(0xFF, 0x28, bytes.fromhex("01 01 02 EE 03 20 02 05 DC 06 A5")))

    def test_legacy_channel_results_override_successful_header(self):
        w = self.window
        w.log_edit.clear()
        self.device.sendall(bytes.fromhex("7E 15 FF 21 00 03 00 01 03 C4 7F"))
        self.wait_until(lambda: "ACK=0x00" in w.last_response_label.text())
        for text in (w.log_edit.toPlainText(), w.last_response_label.text(),
                     w.legacy_cards[1].status_label.text()):
            self.assertIn("通道码 03 未定义", text)
            self.assertNotIn("成功", text)
            self.assertNotIn("互锁", text)
        self.assertIn("ERROR", w.log_edit.toPlainText())
        self.device.sendall(build_frame(0xFF, 0x21, bytes.fromhex("00 01 00 03 05")))
        self.wait_until(lambda: "数字源开启失败" in w.last_response_label.text())
        self.assertIn("成功", w.legacy_cards[1].status_label.text())
        self.assertIn("数字源开启失败", w.legacy_cards[3].status_label.text())
        self.device.sendall(build_frame(1, 0x28, bytes.fromhex("00 01 07")))
        self.wait_until(lambda: "超时" in w.last_response_label.text())
        self.assertIn("超时", w.legacy_cards[1].status_label.text())

    def test_signal06_sets_attenuation_before_each_start(self):
        w = self.window
        w.attenuation_spin.setValue(12.345)
        w.multi_bandwidth_edit.setText("2")
        for preferred, center_mhz, standard_db, comb_db in (
            (6, 70, 20, 5), (0, 299, 20, 5), (0, 1500, 20, 10), (0, 3999, 20, 10),
            (6, 4000, 5, 1), (0, 5999, 5, 1),
        ):
            w.special_source_combo.setCurrentIndex(w.special_source_combo.findData(preferred))
            w.center_frequency_spin.setValue(center_mhz)
            w.multi_frequency_edit.setText(str(center_mhz))
            center = center_mhz.to_bytes(2, "big")
            for mode, params in (
                (0x31, b"\x00" + center + b"\x00\x00"),
                (0x32, b"\x00" + center + b"\x03\xe8"),
                (0x28, b"\x01\x00\x01" + center + b"\x02"),
                (0x33, b"\x00" + center),
            ):
                with self.subTest(preferred=preferred, mode=mode, center_mhz=center_mhz):
                    w.special_mode_combo.setCurrentIndex(w.special_mode_combo.findData(mode))
                    db = comb_db if mode == 0x28 else standard_db
                    hint = w.route_hint_label.text()
                    self.assertIn(f"自动设置衰减为 {db} dB", hint)
                    self.assertEqual("功率备注 110 W" in hint, mode == 0x28 and center_mhz < 1000)
                    w.special_start_button.click()
                    attenuation = build_frame(6, 0x90, (db * 1000).to_bytes(4, "big"))
                    self.expect_request(self.device, attenuation + build_frame(6, mode, params))
                    self.assertEqual(w.attenuation_spin.value(), 12.345)

        w.center_frequency_spin.setValue(6000)
        self.assertNotIn("自动设置衰减", w.route_hint_label.text())
        w.special_start_button.click()
        self.expect_request(self.device, build_frame(5, 0x33, bytes.fromhex("00 03 E8")))

    def test_failed_attenuation_prevents_start(self):
        w = self.window
        w.center_frequency_spin.setValue(4000)
        for mode, frame in ((0x31, SIGNAL06_ATTENUATION_5_DB), (0x28, SIGNAL06_ATTENUATION_1_DB)):
            w.special_mode_combo.setCurrentIndex(w.special_mode_combo.findData(mode))
            with patch.object(w.transport, "send", return_value=False) as send:
                w.special_start_button.click()
                send.assert_called_once_with(frame)
        self.assertFalse(w.pending_special_replies)
        self.assertEqual(w.last_special_source, 0)
        self.assertEqual(w.last_special_function, 0)
        self.assertEqual(w.last_special_pa, 0)

    def test_comb_widths_follow_points_on_both_sources(self):
        w = self.window
        w.special_mode_combo.setCurrentIndex(w.special_mode_combo.findData(0x28))
        for preferred, frequencies, source, points in (
            (6, "4100, 4120", 6, "10 04 02 10 18 01"),
            (5, "6500, 6520", 5, "05 DC 02 05 F0 01"),
            (0, "4100, 4120", 6, "10 04 02 10 18 01"),
        ):
            with self.subTest(preferred=preferred):
                w.special_source_combo.setCurrentIndex(w.special_source_combo.findData(preferred))
                w.multi_frequency_edit.setText(frequencies)
                self.assertFalse(w.multi_bandwidth_edit.isHidden())
                w.multi_bandwidth_edit.setText("2, 1")
                w._start_special_output()
                if source == 6:
                    self.expect_request(self.device, SIGNAL06_ATTENUATION_1_DB)
                self.expect_request(self.device, build_frame(source, 0x28, bytes.fromhex("01 00 02 " + points)))

    def test_comb_span_blocks_start_until_corrected(self):
        w = self.window
        w.special_mode_combo.setCurrentIndex(w.special_mode_combo.findData(0x28))
        self.assertNotIn("参数提示", w.route_hint_label.text())
        w.multi_frequency_edit.setText("1500 1520 1530 1540")
        w.multi_bandwidth_edit.setText("2 2 2 2")
        self.assertIn("梳状谱总跨度不能超过 40 MHz，当前为 50 MHz", w.route_hint_label.text())
        self.assertFalse(w.special_start_button.isEnabled())
        w.special_start_button.click()
        w.multi_frequency_edit.setText("1500, 1520, 1530")
        w.multi_bandwidth_edit.setText("2, 2, 2")
        self.assertNotIn("参数提示", w.route_hint_label.text())
        self.assertTrue(w.special_start_button.isEnabled())
        w.special_start_button.click()
        self.expect_request(self.device, SIGNAL06_ATTENUATION_10_DB)
        self.expect_request(self.device, build_frame(6, 0x28, bytes.fromhex("01 00 03 05 DC 02 05 F0 02 05 FA 02")))

    def test_comb_group_widths_and_mixed_values(self):
        w = self.window
        w.special_mode_combo.setCurrentIndex(w.special_mode_combo.findData(0x28))
        group = w.multi_bandwidth_combo
        self.assertEqual(w.multi_bandwidth_edit.text(), "2, 2")
        self.assertEqual([group.itemData(i) for i in range(1, group.count())], [1, 2, 8, 16])
        for value in (1, 2):
            group.setCurrentIndex(group.findData(value))
            self.assertEqual(w.multi_bandwidth_edit.text(), f"{value}, {value}")
        w.multi_bandwidth_edit.setText("8")
        w.multi_bandwidth_edit.editingFinished.emit()
        self.assertEqual(w.multi_bandwidth_edit.text(), "8")
        self.assertIn("20 MHz 时只能设置一个频点", w.route_hint_label.text())
        w.multi_frequency_edit.setText("4100, 4200, 4300")
        self.assertEqual(w.multi_bandwidth_edit.text(), "8")
        for invalid in ("8, 8, 8", "8, 16, 8", "6, 16, 6", "1, 2"):
            w.multi_bandwidth_edit.setText(invalid)
            with patch.object(w, "_show_error") as error, patch.object(w, "_send_command") as send:
                w._start_special_output()
                send.assert_not_called()
                error.assert_called_once()
                self.assertIn(error.call_args.args[0], w.route_hint_label.text())
        w.special_mode_combo.setCurrentIndex(w.special_mode_combo.findData(0x31))
        self.assertTrue(w.multi_bandwidth_edit.isHidden())
        self.assertTrue(group.isHidden())

    def test_comb_removed_widths_require_reselection(self):
        w = self.window
        w.special_mode_combo.setCurrentIndex(w.special_mode_combo.findData(0x28))
        group = w.multi_bandwidth_combo
        for code in (4, 6, 12):
            for frequencies, text in (("1500", str(code)), ("6500, 6510", f"1, {code}")):
                with self.subTest(code=code, frequencies=frequencies):
                    w.multi_frequency_edit.setText(frequencies)
                    w.multi_bandwidth_edit.setText(text)
                    self.assertFalse(w.special_start_button.isEnabled())
                    self.assertEqual(w.multi_bandwidth_edit.text(), text)
                    self.assertIn(f"协议值 {code} 不可用，请重新选择带宽", w.route_hint_label.text())
                    with patch.object(w, "_show_error") as error, patch.object(w, "_send_command") as send:
                        w._start_special_output()
                        send.assert_not_called()
                        error.assert_called_once()
                        self.assertIn(error.call_args.args[0], w.route_hint_label.text())
                    group.setCurrentIndex(group.findData(2))
                    self.assertTrue(w.special_start_button.isEnabled())
                    self.assertEqual(w.multi_frequency_edit.text(), frequencies)

    def test_comb_single_point_selection_preserves_width_code(self):
        w = self.window
        w.special_mode_combo.setCurrentIndex(w.special_mode_combo.findData(0x28))
        group = w.multi_bandwidth_combo
        self.assertIn("单侧带宽", w.multi_bandwidth_label.text())
        for code, span, edges in ((8, 40, "1480–1520"), (16, 80, "1460–1540")):
            with self.subTest(code=code):
                option = group.model().item(group.findData(code))
                self.assertFalse(option.isEnabled())
                w.multi_frequency_edit.setText("1500")
                self.assertTrue(option.isEnabled())
                group.setCurrentIndex(group.findData(code))
                self.assertEqual(w.multi_bandwidth_edit.text(), str(code))
                hint = w.route_hint_label.text()
                self.assertIn(edges, hint)
                self.assertIn(f"总跨度 {span} MHz", hint)
                self.assertIn("仅限单点", hint)
                self.assertNotRegex(hint, "上限|剩余|超出")
                self.assertTrue(w.special_start_button.isEnabled())
                w.special_start_button.click()
                self.expect_request(self.device, SIGNAL06_ATTENUATION_10_DB)
                self.expect_request(self.device, build_frame(6, 0x28, bytes.fromhex("01 00 01 05 DC") + bytes([code])))
                w.multi_frequency_edit.setText("1500, 1540")
                self.assertEqual(w.multi_bandwidth_edit.text(), str(code))
                self.assertFalse(w.special_start_button.isEnabled())
                self.assertIn("只能设置一个频点", w.route_hint_label.text())
                self.assertFalse(option.isEnabled())
        w.multi_frequency_edit.setText("1500")
        group.setCurrentIndex(group.findData(2))
        self.assertNotIn("剩余", w.route_hint_label.text())
        w.multi_frequency_edit.setText("1500, 1510")
        group.setCurrentIndex(group.findData(2))
        self.assertIn("剩余 20 MHz", w.route_hint_label.text())

    def test_only_dual_tone_uses_the_offset_draft(self):
        w = self.window
        w.center_frequency_spin.setValue(4500)
        self.assertEqual(w.special_mode_combo.currentData(), 0x31)
        for mode, offset_khz in ((0x31, 0), (0x32, 1234), (0x31, 0)):
            with self.subTest(mode=mode):
                w.special_mode_combo.setCurrentIndex(w.special_mode_combo.findData(mode))
                self.assertEqual(w.offset_spin.isHidden(), mode == 0x31)
                self.assertEqual(w.offset_label.isHidden(), mode == 0x31)
                if mode == 0x32:
                    w.offset_spin.setValue(1234)
                w.log_edit.clear()
                w._start_special_output()
                params = bytes.fromhex("00 11 94") + offset_khz.to_bytes(2, "big")
                self.expect_request(self.device, SIGNAL06_ATTENUATION_5_DB)
                self.expect_request(self.device, build_frame(6, mode, params))
                self.assertIn(f"频偏={offset_khz}kHz", w.log_edit.toPlainText())
        w.special_mode_combo.setCurrentIndex(w.special_mode_combo.findData(0x32))
        self.assertEqual(w.offset_spin.value(), 1234)

    def test_initial_timeout_reconnect_and_manual_cancel(self):
        w = self.window
        w.auto_heartbeat_check.setChecked(False)
        w.heartbeat_watch_started = time.monotonic() - 65
        w._refresh_heartbeat_age()
        self.assertTrue(w.transport.connected)
        w.auto_heartbeat_check.setChecked(True)
        w._refresh_heartbeat_age()
        self.assertTrue(w.transport.connected)
        w.heartbeat_watch_started = time.monotonic() - 65
        w._refresh_heartbeat_age()
        self.wait_until(w.reconnect_timer.isActive)
        self.assertFalse(w.version_button.isEnabled())
        self.wait_until(lambda: not w.reconnect_timer.isActive())
        second = self.accept_device()
        second.sendall(HEARTBEAT_REPLY)
        self.wait_until(lambda: w.device_status.text() == "● 设备正常")
        second.close()
        self.wait_until(w.reconnect_timer.isActive)
        w.disconnect_button.click()
        self.assertTrue(w.connect_button.isEnabled())
        self.assertFalse(w.reconnect_timer.isActive())
        self.assertTrue(w.host_edit.isEnabled())
