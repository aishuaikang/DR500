#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""DR500 six-source/four-PA host controller."""

from __future__ import annotations

import os
import socket
import sys
import threading
import time
from datetime import datetime
from pathlib import Path

from PyQt5.QtCore import QIODevice, QObject, QPoint, QSaveFile, Qt, QTimer, pyqtSignal
from PyQt5.QtGui import QColor, QFont
from PyQt5.QtWidgets import (
    QApplication,
    QCheckBox,
    QComboBox,
    QDoubleSpinBox,
    QFileDialog,
    QFormLayout,
    QFrame,
    QGridLayout,
    QGroupBox,
    QHBoxLayout,
    QLabel,
    QLineEdit,
    QMainWindow,
    QMessageBox,
    QPushButton,
    QScrollArea,
    QSpinBox,
    QSplitter,
    QStyledItemDelegate,
    QTextEdit,
    QVBoxLayout,
    QWidget,
)

from signal_control_protocol import (
    function_name,
    COMB_SPAN_STEP_MHZ,
    LEGACY_BANDS,
    MAX_COMB_POINTS,
    MAX_COMB_SPAN_MHZ,
    MIN_FREQUENCY_MHZ,
    MIN_NOISE_BANDWIDTH_MHZ,
    Frame,
    FrameStreamParser,
    ProtocolError,
    attenuation_payload_db,
    build_frame,
    choose_external_source,
    external_command_frequencies,
    external_close_payload,
    external_gfsk_payload,
    external_multifrequency_payload,
    external_tone_payload,
    heartbeat_frame,
    legacy_enable_payload,
    legacy_frequency_payload,
    legacy_frequency_query_payload,
    legacy_status_text,
    narrowband_payload,
    parse_bandwidth_list,
    parse_frequency_list,
    parse_pa_status_payload,
    signal6_startup_settings,
    validate_comb_ranges,
    validate_external_frequencies,
)

APP_TITLE = "信号控制系统"
DEFAULT_HOST = "192.168.100.109"
DEFAULT_PORT = 8082
MAX_LOG_ENTRIES = 2000
COMB_BANDWIDTH_CODES = (1, 2, 8, 16)


def now_text() -> str:
    return datetime.now().strftime("%H:%M:%S.%f")[:-3]


def bytes_hex(data: bytes) -> str:
    return " ".join(f"{value:02X}" for value in data)


class TransportSignals(QObject):
    connected = pyqtSignal()
    disconnected = pyqtSignal(str)
    error = pyqtSignal(str)
    frame_received = pyqtSignal(object)
    bytes_received = pyqtSignal(bytes)


class TcpTransport:
    """Small thread-based TCP transport with a length-based frame parser."""

    def __init__(self) -> None:
        self.signals = TransportSignals()
        self._socket: socket.socket | None = None
        self._thread: threading.Thread | None = None
        self._stop_event = threading.Event()
        self._send_lock = threading.Lock()
        self._state_lock = threading.Lock()
        self._connected = False

    @property
    def connected(self) -> bool:
        with self._state_lock:
            return self._connected

    def connect(self, host: str, port: int) -> None:
        if self._thread and self._thread.is_alive():
            return
        self._stop_event.clear()
        self._thread = threading.Thread(
            target=self._worker, args=(host, port), daemon=True, name="dr500-tcp"
        )
        self._thread.start()

    def disconnect(self) -> None:
        self._stop_event.set()
        sock = self._socket
        if sock is not None:
            try:
                sock.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass
            try:
                sock.close()
            except OSError:
                pass

    def send(self, frame: bytes) -> bool:
        if not self.connected or self._socket is None:
            self.signals.error.emit("尚未连接设备")
            return False
        try:
            with self._send_lock:
                if self._socket is None:
                    raise ConnectionError("连接已关闭")
                self._socket.sendall(frame)
            return True
        except OSError as exc:
            self.signals.error.emit(f"发送失败：{exc}")
            self.disconnect()
            return False

    def _worker(self, host: str, port: int) -> None:
        reason = "连接已断开"
        parser = FrameStreamParser()
        sock: socket.socket | None = None
        try:
            sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            sock.settimeout(5.0)
            self._socket = sock
            if self._stop_event.is_set():
                return
            sock.connect((host, port))
            sock.settimeout(0.5)
            with self._state_lock:
                self._connected = True
            self.signals.connected.emit()

            while not self._stop_event.is_set():
                try:
                    data = sock.recv(4096)
                except socket.timeout:
                    continue
                if not data:
                    reason = "设备主动断开连接"
                    break
                self.signals.bytes_received.emit(bytes(data))
                for frame in parser.feed(data):
                    self.signals.frame_received.emit(frame)
        except OSError as exc:
            if not self._stop_event.is_set():
                reason = f"网络错误：{exc}"
                self.signals.error.emit(reason)
        finally:
            with self._state_lock:
                self._connected = False
            self._socket = None
            if sock is not None:
                try:
                    sock.close()
                except OSError:
                    pass
            self.signals.disconnected.emit(reason)


class LegacySignalCard(QGroupBox):
    enable_requested = pyqtSignal(int, bool)
    frequency_requested = pyqtSignal(int, int, int)
    frequency_query_requested = pyqtSignal(int)
    status_query_requested = pyqtSignal(int)

    def __init__(self, address: int, parent: QWidget | None = None) -> None:
        low, high, band = LEGACY_BANDS[address]
        super().__init__(f"Signal{address:02d} · 功放{address} · {band}", parent)
        self.address = address
        self.select_box = QCheckBox("批量选择")
        self.start_spin = QSpinBox()
        self.stop_spin = QSpinBox()
        self.status_label = QLabel("待机")

        self.start_spin.setRange(low, high)
        self.stop_spin.setRange(low, high)
        default_start_mhz = {1: 750, 2: 1500, 3: 2400, 4: 5600}[address]
        self.start_spin.setValue(default_start_mhz)
        self.stop_spin.setValue(default_start_mhz + MIN_NOISE_BANDWIDTH_MHZ)
        self.start_spin.setSuffix(" MHz")
        self.stop_spin.setSuffix(" MHz")
        for spin in (self.start_spin, self.stop_spin):
            spin.setToolTip(f"每段带宽至少 {MIN_NOISE_BANDWIDTH_MHZ} MHz，起止频率须在通道范围内")

        open_button = QPushButton("开启链路")
        close_button = QPushButton("关闭链路")
        set_button = QPushButton("设置频段")
        query_frequency_button = QPushButton("查询频段")
        query_status_button = QPushButton("查询状态")
        open_button.setProperty("role", "success")
        close_button.setProperty("role", "danger")
        set_button.setProperty("role", "primary")

        open_button.clicked.connect(lambda: self.enable_requested.emit(address, True))
        close_button.clicked.connect(lambda: self.enable_requested.emit(address, False))
        set_button.clicked.connect(
            lambda: self.frequency_requested.emit(
                address, self.start_spin.value(), self.stop_spin.value()
            )
        )
        query_frequency_button.clicked.connect(
            lambda: self.frequency_query_requested.emit(address)
        )
        query_status_button.clicked.connect(lambda: self.status_query_requested.emit(address))

        top = QHBoxLayout()
        top.addWidget(self.select_box)
        top.addStretch(1)
        top.addWidget(open_button)
        top.addWidget(close_button)

        form = QFormLayout()
        form.setLabelAlignment(Qt.AlignRight)
        form.addRow("起始频率：", self.start_spin)
        form.addRow("截止频率：", self.stop_spin)

        command_row = QHBoxLayout()
        command_row.addWidget(set_button)
        command_row.addWidget(query_frequency_button)
        command_row.addWidget(query_status_button)

        self.status_label.setObjectName("cardStatus")
        self.status_label.setWordWrap(True)
        self.status_label.setTextInteractionFlags(Qt.TextSelectableByMouse)

        layout = QVBoxLayout(self)
        layout.addLayout(top)
        layout.addLayout(form)
        layout.addLayout(command_row)
        layout.addWidget(self.status_label)

    def selected(self) -> bool:
        return self.select_box.isChecked()

    def frequency_values(self) -> tuple[int, int, int]:
        return self.address, self.start_spin.value(), self.stop_spin.value()

    def set_status(self, text: str, ok: bool | None = None) -> None:
        self.status_label.setText(text)
        if ok is True:
            self.status_label.setStyleSheet("color:#16803a;font-weight:600")
        elif ok is False:
            self.status_label.setStyleSheet("color:#c62828;font-weight:600")
        else:
            self.status_label.setStyleSheet("color:#52606d")


class MainWindow(QMainWindow):
    def __init__(self) -> None:
        super().__init__()
        self.transport = TcpTransport()
        self.legacy_cards: dict[int, LegacySignalCard] = {}
        self.narrow_checks: dict[int, QCheckBox] = {}
        self.narrow_status: dict[int, QLabel] = {}
        self.last_narrow_command: dict[int, bool] = {}
        self.pending_frequency_queries: dict[int, float] = {}
        self.pending_special_replies: dict[tuple[int, int], float] = {}
        self.narrow_deadline = 0.0
        self.last_special_source = 0
        self.last_special_function = 0
        self.last_special_pa = 0
        self.active_special_source = 0
        self.active_special_pa = 0
        self.pending_special_status_source = 0
        self.last_heartbeat_sent = 0.0
        self.last_heartbeat_ack = 0.0
        self.heartbeat_watch_started = 0.0
        self._connection_started = False
        self._retry_seconds = 1

        self.setWindowTitle(APP_TITLE)
        self.resize(1580, 980)
        self.setMinimumSize(1180, 760)
        self._build_ui()
        self._connect_signals()
        self._apply_style()

        self.heartbeat_timer = QTimer(self)
        self.heartbeat_timer.timeout.connect(self._send_heartbeat)
        self.heartbeat_watch_timer = QTimer(self)
        self.heartbeat_watch_timer.setInterval(1000)
        self.heartbeat_watch_timer.timeout.connect(self._refresh_heartbeat_age)
        self.heartbeat_watch_timer.timeout.connect(self._expire_pending_replies)
        self.heartbeat_watch_timer.start()
        self.reconnect_timer = QTimer(self)
        self.reconnect_timer.setSingleShot(True)
        self.reconnect_timer.timeout.connect(self._try_connect)
        self.version_timer = QTimer(self)
        self.version_timer.setSingleShot(True)
        self.version_timer.timeout.connect(self._version_timeout)

    def _build_ui(self) -> None:
        central = QWidget()
        root_layout = QVBoxLayout(central)
        root_layout.setContentsMargins(10, 10, 10, 10)
        root_layout.setSpacing(8)

        root_layout.addWidget(self._build_connection_group())

        splitter = QSplitter(Qt.Horizontal)
        splitter.addWidget(self._wrap_scroll(self._build_left_region()))
        splitter.addWidget(self._wrap_scroll(self._build_right_region()))
        splitter.setStretchFactor(0, 3)
        splitter.setStretchFactor(1, 2)
        splitter.setSizes([920, 620])
        root_layout.addWidget(splitter, 1)
        root_layout.addWidget(self._build_log_group())

        self.setCentralWidget(central)
        self.statusBar().showMessage("就绪")

    def _build_connection_group(self) -> QGroupBox:
        group = QGroupBox("连接控制")
        layout = QHBoxLayout(group)
        self.host_edit = QLineEdit(DEFAULT_HOST)
        self.host_edit.setMaximumWidth(170)
        self.port_spin = QSpinBox()
        self.port_spin.setRange(1, 65535)
        self.port_spin.setValue(DEFAULT_PORT)
        self.port_spin.setMaximumWidth(100)
        self.connect_button = QPushButton("连接")
        self.disconnect_button = QPushButton("断开")
        self.disconnect_button.setEnabled(False)
        self.connection_status = QLabel("● 未连接")
        self.device_status = QLabel("● 设备状态未知")
        self.connection_status.setObjectName("connectionStatus")
        self.device_status.setObjectName("deviceStatus")

        layout.addWidget(QLabel("IP："))
        layout.addWidget(self.host_edit)
        layout.addWidget(QLabel("端口："))
        layout.addWidget(self.port_spin)
        layout.addWidget(self.connect_button)
        layout.addWidget(self.disconnect_button)
        layout.addSpacing(20)
        layout.addWidget(self.connection_status)
        layout.addSpacing(16)
        layout.addWidget(self.device_status)
        layout.addStretch(1)
        return group

    def _build_left_region(self) -> QWidget:
        panel = QWidget()
        layout = QVBoxLayout(panel)
        title = QLabel("区域一")
        title.setObjectName("regionTitle")
        layout.addWidget(title)

        ordinary_group = QGroupBox("普通信号控制（Signal01～Signal04）")
        ordinary_layout = QVBoxLayout(ordinary_group)
        cards_layout = QGridLayout()
        for index, address in enumerate(range(1, 5)):
            card = LegacySignalCard(address)
            self.legacy_cards[address] = card
            cards_layout.addWidget(card, index // 2, index % 2)
        ordinary_layout.addLayout(cards_layout)

        batch_frame = QFrame()
        batch_layout = QHBoxLayout(batch_frame)
        select_all = QPushButton("全选")
        select_none = QPushButton("取消全选")
        batch_open = QPushButton("开启选中")
        batch_close = QPushButton("关闭选中")
        batch_frequency = QPushButton("批量设置频段")
        batch_open.setProperty("role", "success")
        batch_close.setProperty("role", "danger")
        batch_frequency.setProperty("role", "primary")
        select_all.clicked.connect(lambda: self._select_all_legacy(True))
        select_none.clicked.connect(lambda: self._select_all_legacy(False))
        batch_open.clicked.connect(lambda: self._batch_legacy_enable(True))
        batch_close.clicked.connect(lambda: self._batch_legacy_enable(False))
        batch_frequency.clicked.connect(self._batch_legacy_frequency)
        for widget in (select_all, select_none, batch_open, batch_close, batch_frequency):
            batch_layout.addWidget(widget)
        batch_layout.addStretch(1)
        ordinary_layout.addWidget(batch_frame)
        layout.addWidget(ordinary_group)

        layout.addWidget(self._build_narrowband_group())
        layout.addStretch(1)
        return panel

    def _build_narrowband_group(self) -> QGroupBox:
        group = QGroupBox("窄带功放控制（2通道）")
        layout = QVBoxLayout(group)
        grid = QGridLayout()
        labels = {1: "窄带功放1", 2: "窄带功放2"}
        for row, address in enumerate((1, 2)):
            check = QCheckBox(labels[address])
            status = QLabel("关闭/未知")
            open_button = QPushButton("打开")
            close_button = QPushButton("关闭")
            open_button.setProperty("role", "success")
            close_button.setProperty("role", "danger")
            open_button.clicked.connect(
                lambda _checked=False, addr=address: self._send_narrowband([(addr, True)])
            )
            close_button.clicked.connect(
                lambda _checked=False, addr=address: self._send_narrowband([(addr, False)])
            )
            self.narrow_checks[address] = check
            self.narrow_status[address] = status
            grid.addWidget(check, row, 0)
            grid.addWidget(status, row, 1)
            grid.addWidget(open_button, row, 2)
            grid.addWidget(close_button, row, 3)
        layout.addLayout(grid)

        buttons = QHBoxLayout()
        open_selected = QPushButton("打开选中")
        close_selected = QPushButton("关闭选中")
        all_off = QPushButton("全部关闭")
        open_selected.setProperty("role", "success")
        close_selected.setProperty("role", "danger")
        all_off.setProperty("role", "danger")
        open_selected.clicked.connect(lambda: self._narrow_selected(True))
        close_selected.clicked.connect(lambda: self._narrow_selected(False))
        all_off.clicked.connect(lambda: self._send_narrowband([(1, False), (2, False)]))
        buttons.addWidget(open_selected)
        buttons.addWidget(close_selected)
        buttons.addWidget(all_off)
        buttons.addStretch(1)
        layout.addLayout(buttons)
        return group

    def _build_right_region(self) -> QWidget:
        panel = QWidget()
        panel.setMinimumWidth(520)
        layout = QVBoxLayout(panel)
        title = QLabel("区域二：特殊信号输出与心跳监控")
        title.setObjectName("regionTitle")
        layout.addWidget(title)
        layout.addWidget(self._build_special_group())
        layout.addWidget(self._build_heartbeat_group())
        layout.addWidget(self._build_response_group())
        layout.addStretch(1)
        return panel

    def _build_special_group(self) -> QGroupBox:
        group = QGroupBox("Signal05 / Signal06 输出控制")
        layout = QVBoxLayout(group)
        form = QFormLayout()
        form.setLabelAlignment(Qt.AlignRight)

        self.special_source_combo = QComboBox()
        self.special_source_combo.addItem("自动选择（推荐）", 0)
        self.special_source_combo.addItem("Signal05 · 6000～8000MHz · 功放4", 5)
        self.special_source_combo.addItem(f"Signal06 · {MIN_FREQUENCY_MHZ}～5999MHz · 全局独占", 6)
        self.special_mode_combo = QComboBox()
        self.special_mode_combo.addItem("单音 0x31", 0x31)
        self.special_mode_combo.addItem("双音 0x32", 0x32)
        self.special_mode_combo.addItem("GFSK 0x33", 0x33)
        self.special_mode_combo.addItem("梳状谱 0x28", 0x28)

        self.center_frequency_spin = QSpinBox()
        self.center_frequency_spin.setRange(MIN_FREQUENCY_MHZ, 8000)
        self.center_frequency_spin.setValue(4500)
        self.center_frequency_spin.setSuffix(" MHz")
        self.offset_spin = QSpinBox()
        self.offset_spin.setRange(0, 20000)
        self.offset_spin.setValue(1000)
        self.offset_spin.setSuffix(" kHz")
        self.multi_frequency_edit = QLineEdit("4100, 4120")
        self.multi_frequency_edit.setPlaceholderText("用逗号或空格分隔，例如 4100 4120")
        self.multi_bandwidth_edit = QLineEdit("2, 2")
        self.multi_bandwidth_edit.setPlaceholderText("按频点顺序输入，例如 1, 2")
        self.multi_bandwidth_edit.setToolTip(
            "协议值 1、2、8、16 分别对应单侧带宽 2.5、5、20、40 MHz。\n"
            "多点仅可用 1 或 2，多个值用逗号或空格分隔。\n"
            f"按中心频点 ± 单侧带宽计算。多个频点含边带的总跨度不能超过 {MAX_COMB_SPAN_MHZ} MHz。"
        )
        self.multi_bandwidth_combo = QComboBox()
        self.multi_bandwidth_combo.setItemDelegate(QStyledItemDelegate(self.multi_bandwidth_combo))
        self.multi_bandwidth_combo.setStyleSheet(
            "QComboBox QAbstractItemView::item { min-height: 26px; padding: 2px 4px; }"
            "QComboBox QAbstractItemView::item:disabled { color: #788590; }"
        )
        self.multi_bandwidth_combo.addItem("整组设置")
        self.single_point_bandwidth_items = []
        for value in COMB_BANDWIDTH_CODES:
            span = value * COMB_SPAN_STEP_MHZ
            label = f"{span / 2:g} MHz（{value}）"
            if span >= MAX_COMB_SPAN_MHZ:
                label += " 仅限单点"
            self.multi_bandwidth_combo.addItem(label, value)
            if span >= MAX_COMB_SPAN_MHZ:
                combo = self.multi_bandwidth_combo
                self.single_point_bandwidth_items.append(combo.model().item(combo.count() - 1))
        bandwidth_row = QHBoxLayout()
        bandwidth_row.addWidget(self.multi_bandwidth_edit, 1)
        bandwidth_row.addWidget(self.multi_bandwidth_combo)
        self.attenuation_spin = QDoubleSpinBox()
        self.attenuation_spin.setRange(10.0, 40.0)
        self.attenuation_spin.setDecimals(3)
        self.attenuation_spin.setSingleStep(1.0)
        self.attenuation_spin.setValue(40.0)
        self.attenuation_spin.setSuffix(" dB")

        self.center_label = QLabel("中心频率：")
        self.offset_label = QLabel("频偏：")
        self.multi_label = QLabel(f"频点（最多{MAX_COMB_POINTS}个）：")
        self.multi_bandwidth_label = QLabel("单侧带宽协议值：")
        form.addRow("信号源：", self.special_source_combo)
        form.addRow("输出类型：", self.special_mode_combo)
        form.addRow(self.center_label, self.center_frequency_spin)
        form.addRow(self.offset_label, self.offset_spin)
        form.addRow(self.multi_label, self.multi_frequency_edit)
        form.addRow(self.multi_bandwidth_label, bandwidth_row)
        form.addRow("手动衰减：", self.attenuation_spin)
        layout.addLayout(form)

        self.route_hint_label = QLabel()
        self.route_hint_label.setWordWrap(True)
        self.route_hint_label.setObjectName("hintLabel")
        layout.addWidget(self.route_hint_label)

        self.special_start_button = QPushButton("启动输出")
        stop_button = QPushButton("关闭当前输出")
        stop5_button = QPushButton("恢复关闭 Signal05")
        stop6_button = QPushButton("恢复关闭 Signal06")
        attenuation_button = QPushButton("设置衰减")
        status_button = QPushButton("查询功放状态")
        self.special_start_button.setProperty("role", "success")
        stop_button.setProperty("role", "danger")
        stop5_button.setProperty("role", "danger")
        stop6_button.setProperty("role", "danger")
        attenuation_button.setProperty("role", "primary")
        status_button.setProperty("role", "primary")
        self.special_start_button.clicked.connect(self._start_special_output)
        stop_button.clicked.connect(self._stop_current_special)
        stop5_button.clicked.connect(lambda: self._stop_special_source(5))
        stop6_button.clicked.connect(lambda: self._stop_special_source(6))
        attenuation_button.clicked.connect(self._set_special_attenuation)
        status_button.clicked.connect(lambda: self._query_special_pa_status())

        command_grid = QGridLayout()
        command_grid.setHorizontalSpacing(8)
        command_grid.setVerticalSpacing(7)
        command_grid.addWidget(self.special_start_button, 0, 0)
        command_grid.addWidget(stop_button, 0, 1)
        command_grid.addWidget(attenuation_button, 1, 0)
        command_grid.addWidget(status_button, 1, 1)
        command_grid.addWidget(stop5_button, 2, 0)
        command_grid.addWidget(stop6_button, 2, 1)
        command_grid.setColumnStretch(0, 1)
        command_grid.setColumnStretch(1, 1)
        layout.addLayout(command_grid)

        self.special_status_label = QLabel("当前输出：未启动")
        self.special_status_label.setObjectName("specialStatus")
        layout.addWidget(self.special_status_label)

        self.special_pa_status_label = QLabel("功放状态：未查询")
        self.special_pa_status_label.setObjectName("specialStatus")
        self.special_pa_status_label.setWordWrap(True)
        self.special_pa_status_label.setTextInteractionFlags(Qt.TextSelectableByMouse)
        layout.addWidget(self.special_pa_status_label)

        self.special_mode_combo.currentIndexChanged.connect(self._update_special_fields)
        self.special_source_combo.currentIndexChanged.connect(self._update_special_fields)
        self.center_frequency_spin.valueChanged.connect(self._update_route_hint)
        self.multi_frequency_edit.textChanged.connect(self._update_route_hint)
        self.multi_bandwidth_edit.textChanged.connect(self._update_route_hint)
        self.multi_bandwidth_combo.currentIndexChanged.connect(self._fill_comb_bandwidth)
        self._update_special_fields()
        return group

    def _build_heartbeat_group(self) -> QGroupBox:
        group = QGroupBox("心跳与设备在线监控")
        layout = QGridLayout(group)
        self.auto_heartbeat_check = QCheckBox("自动发送心跳")
        self.auto_heartbeat_check.setChecked(True)
        self.heartbeat_interval_spin = QSpinBox()
        self.heartbeat_interval_spin.setRange(2, 30)
        self.heartbeat_interval_spin.setValue(30)
        self.heartbeat_interval_spin.setSuffix(" 秒")
        self.heartbeat_log_check = QCheckBox("在日志中显示心跳报文")
        self.heartbeat_status_label = QLabel("未连接")
        self.heartbeat_status_label.setObjectName("heartbeatStatus")
        send_button = QPushButton("立即发送心跳")
        send_button.clicked.connect(lambda: self._send_heartbeat(force_log=True))
        self.version_button = QPushButton("查询版本")
        self.version_button.setEnabled(False)
        self.version_button.clicked.connect(self._query_version)
        self.version_label = QLabel("版本未查询")
        self.version_label.setWordWrap(True)
        self.heartbeat_interval_spin.valueChanged.connect(self._restart_heartbeat_timer)
        self.auto_heartbeat_check.toggled.connect(self._restart_heartbeat_timer)
        layout.addWidget(self.auto_heartbeat_check, 0, 0)
        layout.addWidget(QLabel("间隔："), 0, 1)
        layout.addWidget(self.heartbeat_interval_spin, 0, 2)
        layout.addWidget(send_button, 1, 0, 1, 3)
        layout.addWidget(self.heartbeat_log_check, 2, 0, 1, 3)
        layout.addWidget(self.heartbeat_status_label, 3, 0, 1, 3)
        layout.addWidget(self.version_label, 4, 0, 1, 2)
        layout.addWidget(self.version_button, 4, 2)
        layout.setColumnStretch(0, 1)
        return group

    def _build_response_group(self) -> QGroupBox:
        group = QGroupBox("最近设备应答")
        layout = QVBoxLayout(group)
        self.last_response_label = QLabel("暂无应答")
        self.last_response_label.setWordWrap(True)
        self.last_response_label.setTextInteractionFlags(Qt.TextSelectableByMouse)
        layout.addWidget(self.last_response_label)
        return group

    def _build_log_group(self) -> QGroupBox:
        group = QGroupBox("通信日志")
        layout = QVBoxLayout(group)
        buttons = QHBoxLayout()
        clear_button = QPushButton("清空日志")
        save_button = QPushButton("保存日志")
        clear_button.clicked.connect(lambda: self.log_edit.clear())
        save_button.clicked.connect(self._save_log)
        buttons.addStretch(1)
        buttons.addWidget(save_button)
        buttons.addWidget(clear_button)
        self.log_edit = QTextEdit()
        self.log_edit.setReadOnly(True)
        self.log_edit.document().setMaximumBlockCount(MAX_LOG_ENTRIES)
        self.log_edit.setMinimumHeight(175)
        self.log_edit.setFont(QFont("Consolas", 9))
        layout.addLayout(buttons)
        layout.addWidget(self.log_edit)
        return group

    @staticmethod
    def _wrap_scroll(widget: QWidget) -> QScrollArea:
        scroll = QScrollArea()
        scroll.setWidgetResizable(True)
        scroll.setFrameShape(QFrame.NoFrame)
        scroll.setWidget(widget)
        return scroll

    def _connect_signals(self) -> None:
        self.connect_button.clicked.connect(self._connect_device)
        self.disconnect_button.clicked.connect(self._disconnect_device)
        self.transport.signals.connected.connect(self._on_connected)
        self.transport.signals.disconnected.connect(self._on_disconnected)
        self.transport.signals.error.connect(self._on_error)
        self.transport.signals.frame_received.connect(self._on_frame)

        for card in self.legacy_cards.values():
            card.enable_requested.connect(self._legacy_enable)
            card.frequency_requested.connect(self._legacy_frequency)
            card.frequency_query_requested.connect(self._legacy_frequency_query)
            card.status_query_requested.connect(self._legacy_status_query)

    def _apply_style(self) -> None:
        self.setStyleSheet(
            """
            QMainWindow { background:#f3f6f9; }
            QWidget { font-family:'Microsoft YaHei UI'; font-size:10pt; color:#23313c; }
            QGroupBox { background:white; border:1px solid #ccd6e0; border-radius:6px;
                        margin-top:12px; padding-top:10px; font-weight:600; }
            QGroupBox::title { subcontrol-origin:margin; left:10px; padding:0 5px; color:#263746; }
            QLineEdit, QSpinBox, QDoubleSpinBox, QComboBox, QTextEdit {
                border:1px solid #b8c6d1; border-radius:4px; padding:5px; background:white;
            }
            QPushButton { border:1px solid #9fb0be; border-radius:4px; padding:6px 12px;
                          background:#f7f9fb; }
            QPushButton:hover { background:#e9f0f6; }
            QPushButton[role='primary'] { color:white; background:#1976d2; border-color:#1976d2; }
            QPushButton[role='success'] { color:white; background:#2e9d50; border-color:#2e9d50; }
            QPushButton[role='danger'] { color:white; background:#d64545; border-color:#d64545; }
            QPushButton:disabled { color:#788590; background:#eef1f3; border-color:#ccd6e0; }
            QLabel#regionTitle { font-size:14pt; font-weight:700; color:#16354f; padding:4px; }
            QLabel#hintLabel { color:#4c6575; background:#eef5fa; padding:7px; border-radius:4px; }
            QLabel#cardStatus, QLabel#specialStatus { background:#f4f7f9; padding:6px; border-radius:4px; }
            QStatusBar { background:white; }
            """
        )

    def _connect_device(self) -> None:
        if not self.host_edit.text().strip():
            self._show_error("请输入设备IP地址")
            return
        self._connection_started = True
        self._retry_seconds = 1
        self.connect_button.setEnabled(False)
        self.disconnect_button.setEnabled(True)
        self.disconnect_button.setText("取消连接")
        self.host_edit.setEnabled(False)
        self.port_spin.setEnabled(False)
        self.connection_status.setText("● 连接中…")
        self.connection_status.setStyleSheet("color:#d17b00;font-weight:600")
        self._try_connect()

    def _try_connect(self) -> None:
        if not self._connection_started:
            return
        host = self.host_edit.text().strip()
        self._log("INFO", f"正在连接 {host}:{self.port_spin.value()}")
        self.transport.connect(host, self.port_spin.value())

    def _disconnect_device(self) -> None:
        self._connection_started = False
        self.heartbeat_timer.stop()
        self.version_timer.stop()
        self.disconnect_button.setEnabled(False)
        if self.reconnect_timer.isActive():
            self.reconnect_timer.stop()
            self._on_disconnected("已停止重连")
        else:
            self.transport.disconnect()

    def _on_connected(self) -> None:
        if not self._connection_started or not self.transport.connected:
            return
        self._retry_seconds = 1
        self.disconnect_button.setText("断开")
        self.version_button.setEnabled(True)
        self.connection_status.setText("● TCP 已连接")
        self.connection_status.setStyleSheet("color:#16803a;font-weight:700")
        self.device_status.setText("● 等待心跳应答")
        self.device_status.setStyleSheet("color:#d17b00;font-weight:600")
        self.statusBar().showMessage("TCP连接成功")
        self._log("INFO", "TCP连接成功")
        self.last_heartbeat_sent = 0.0
        self.last_heartbeat_ack = 0.0
        self._restart_heartbeat_timer()
        self._send_heartbeat(force_log=True)

    def _on_disconnected(self, reason: str) -> None:
        self.heartbeat_timer.stop()
        self.version_timer.stop()
        self.version_button.setEnabled(False)
        self.version_label.setText("版本未查询")
        self.last_response_label.setText("暂无应答")
        retry = self._connection_started
        self.connect_button.setEnabled(not retry)
        self.disconnect_button.setEnabled(retry)
        self.disconnect_button.setText("停止重连" if retry else "断开")
        self.host_edit.setEnabled(not retry)
        self.port_spin.setEnabled(not retry)
        self.connection_status.setText("● 正在重连…" if retry else "● 未连接")
        self.connection_status.setStyleSheet("color:#d17b00" if retry else "color:#6b7780")
        self.device_status.setText("● 设备离线")
        self.device_status.setStyleSheet("color:#c62828;font-weight:700")
        self.heartbeat_status_label.setText("未连接")
        self.pending_frequency_queries.clear()
        self.pending_special_replies.clear()
        self.last_narrow_command.clear()
        for label in self.narrow_status.values():
            label.setText("状态未知")
            label.setStyleSheet("")
        self.special_status_label.setText("当前输出：连接已断开，状态未知")
        self.special_status_label.setStyleSheet("")
        self.last_special_source = self.last_special_pa = self.last_special_function = 0
        self.active_special_source = 0
        self.active_special_pa = 0
        self.pending_special_status_source = 0
        self.special_pa_status_label.setText("功放状态：连接已断开，当前链路未知")
        self.special_pa_status_label.setStyleSheet("color:#52606d")
        if retry:
            reason += f"，{self._retry_seconds}秒后自动重连"
            self.reconnect_timer.start(self._retry_seconds * 1000)
            self._retry_seconds = min(30, self._retry_seconds * 2)
        self.statusBar().showMessage(reason)
        self._log("WARN", reason)

    def _on_error(self, message: str) -> None:
        self._log("ERROR", message)
        self.statusBar().showMessage(message, 6000)

    def _send_command(
        self,
        address: int,
        function: int,
        params: bytes = b"",
        description: str = "",
        ack: int = 0x00,
        log_frame: bool = True,
    ) -> bool:
        try:
            frame = build_frame(address, function, params, ack)
        except ProtocolError as exc:
            self._show_error(str(exc))
            return False
        if not self.transport.send(frame):
            return False
        if log_frame:
            name = function_name(address, function, query=len(params) == 6 and params[0] == 0)
            suffix = f" · {description}" if description else ""
            self._log("TX", f"ADDR=0x{address:02X} {name}{suffix}\n    {bytes_hex(frame)}")
        return True

    def _legacy_enable(self, address: int, enabled: bool) -> None:
        try:
            payload = legacy_enable_payload([(address, enabled)])
        except ProtocolError as exc:
            self._show_error(str(exc))
            return
        text = "开启链路" if enabled else "关闭链路"
        if self._send_command(address, 0x21, payload, f"Signal{address:02d} {text}"):
            self.legacy_cards[address].set_status(f"命令已发送：{text}")

    def _legacy_frequency(self, address: int, start: int, stop: int) -> None:
        try:
            payload = legacy_frequency_payload([(address, start, stop)])
        except ProtocolError as exc:
            self._show_error(str(exc))
            return
        if self._send_command(address, 0x28, payload, f"{start}～{stop}MHz"):
            self.legacy_cards[address].set_status("频段设置命令已发送")

    def _legacy_frequency_query(self, address: int) -> None:
        try:
            payload = legacy_frequency_query_payload(address)
        except ProtocolError as exc:
            self._show_error(str(exc))
            return
        if address not in self.pending_frequency_queries and self._send_command(
                address, 0x28, payload, f"查询Signal{address:02d}频段"):
            self.pending_frequency_queries[address] = time.monotonic() + 8

    def _legacy_status_query(self, address: int) -> None:
        self._send_command(address, 0x13, b"", f"查询Signal{address:02d}状态")

    def _selected_legacy(self) -> list[LegacySignalCard]:
        return [card for card in self.legacy_cards.values() if card.selected()]

    def _select_all_legacy(self, selected: bool) -> None:
        for card in self.legacy_cards.values():
            card.select_box.setChecked(selected)

    def _batch_legacy_enable(self, enabled: bool) -> None:
        selected = self._selected_legacy()
        if not selected:
            self._show_error("请先选择至少一个普通信号源")
            return
        if len(selected) == 1:
            self._legacy_enable(selected[0].address, enabled)
            return
        entries = [(card.address, enabled) for card in selected]
        try:
            payload = legacy_enable_payload(entries)
        except ProtocolError as exc:
            self._show_error(str(exc))
            return
        text = "开启" if enabled else "关闭"
        names = "、".join(f"Signal{card.address:02d}" for card in selected)
        self._send_command(0xFF, 0x21, payload, f"批量{text}{names}")

    def _batch_legacy_frequency(self) -> None:
        selected = self._selected_legacy()
        if not selected:
            self._show_error("请先选择至少一个普通信号源")
            return
        if len(selected) == 1:
            self._legacy_frequency(*selected[0].frequency_values())
            return
        try:
            payload = legacy_frequency_payload([card.frequency_values() for card in selected])
        except ProtocolError as exc:
            self._show_error(str(exc))
            return
        self._send_command(0xFF, 0x28, payload)

    def _send_narrowband(self, entries: list[tuple[int, bool]]) -> None:
        if self.last_narrow_command:
            self.statusBar().showMessage("窄带控制正在等待设备应答", 3000)
            return
        try:
            payload = narrowband_payload(entries)
        except ProtocolError as exc:
            self._show_error(str(exc))
            return
        description = ", ".join(
            f"窄带{address}={'开' if enabled else '关'}" for address, enabled in entries
        )
        if self._send_command(0xFF, 0x2C, payload, description):
            self.last_narrow_command = dict(entries)
            self.narrow_deadline = time.monotonic() + 8
            for address, enabled in entries:
                self.narrow_status[address].setText("命令已发送：" + ("打开" if enabled else "关闭"))

    def _narrow_selected(self, enabled: bool) -> None:
        entries = [
            (address, enabled)
            for address, checkbox in self.narrow_checks.items()
            if checkbox.isChecked()
        ]
        if not entries:
            self._show_error("请先选择窄带通道")
            return
        self._send_narrowband(entries)

    def _special_mode(self) -> int:
        return int(self.special_mode_combo.currentData())

    def _preferred_special_source(self) -> int:
        return int(self.special_source_combo.currentData())

    def _current_special_frequencies(self) -> list[int]:
        if self._special_mode() == 0x28:
            return parse_frequency_list(self.multi_frequency_edit.text())
        return [self.center_frequency_spin.value()]

    def _resolve_special_source(self) -> tuple[int, list[int]]:
        frequencies = self._current_special_frequencies()
        source = choose_external_source(frequencies, self._preferred_special_source())
        validate_external_frequencies(source, frequencies)
        return source, frequencies

    def _fill_comb_bandwidth(self, index: int) -> None:
        value = self.multi_bandwidth_combo.itemData(index)
        if value is None:
            return
        self.multi_bandwidth_combo.setCurrentIndex(0)
        try:
            count = len(parse_frequency_list(self.multi_frequency_edit.text()))
        except ProtocolError:
            return
        if not self.multi_bandwidth_combo.model().item(index).isEnabled():
            return
        self.multi_bandwidth_edit.setText(", ".join([str(value)] * count))

    def _current_comb_bandwidths(self, count: int) -> list[int]:
        return parse_bandwidth_list(self.multi_bandwidth_edit.text(), count, allowed_codes=COMB_BANDWIDTH_CODES)

    def _start_special_output(self) -> None:
        try:
            source, frequencies = self._resolve_special_source()
            command_frequencies = external_command_frequencies(source, frequencies)
            function = self._special_mode()
            if function == 0x28:
                bandwidths = self._current_comb_bandwidths(len(frequencies))
                payload = external_multifrequency_payload(command_frequencies, bandwidths)
                description = f"Signal{source:02d} 梳状谱 {frequencies}MHz"
                if source == 5:
                    description += f"（下发频率{command_frequencies}MHz）"
            elif function in (0x31, 0x32):
                offset_khz = self.offset_spin.value() if function == 0x32 else 0
                payload = external_tone_payload(command_frequencies[0], offset_khz)
                mode_name = "单音" if function == 0x31 else "双音"
                description = (
                    f"Signal{source:02d} {mode_name} 中心={frequencies[0]}MHz "
                    f"频偏={offset_khz}kHz"
                )
                if source == 5:
                    description += f"（下发中心={command_frequencies[0]}MHz）"
            else:
                payload = external_gfsk_payload(command_frequencies[0])
                description = f"Signal{source:02d} GFSK 中心={frequencies[0]}MHz"
                if source == 5:
                    description += f"（下发中心={command_frequencies[0]}MHz）"
            pa = 4
            if source == 6:
                # 所有频点已校验为同一功放频段，每次启动只设置一次衰减。
                pa, db, attenuation = signal6_startup_settings(frequencies[0], function)
                if not self._send_command(source, 0x90, attenuation, f"Signal06 启动前自动衰减={db} dB"):
                    return
        except ProtocolError as exc:
            self._show_error(str(exc))
            return

        if self._send_command(source, function, payload, description):
            self.last_special_source = source
            self.last_special_function = function
            self.pending_special_replies[source, function] = time.monotonic() + 8
            self.last_special_pa = pa
            self.special_status_label.setText(f"当前输出：等待Signal{source:02d}应答")
            self.special_status_label.setStyleSheet("color:#d17b00;font-weight:600")

    def _set_special_attenuation(self) -> None:
        try:
            source, _ = self._resolve_special_source()
            payload = attenuation_payload_db(self.attenuation_spin.value())
        except ProtocolError as exc:
            self._show_error(str(exc))
            return
        self._send_command(
            source,
            0x90,
            payload,
            f"Signal{source:02d} 衰减={self.attenuation_spin.value():.3f}dB",
        )

    def _query_special_pa_status(
        self, source: int | None = None, automatic: bool = False
    ) -> bool:
        if source not in (5, 6):
            if self.active_special_source in (5, 6):
                source = self.active_special_source
            else:
                source = self._preferred_special_source()
        if source not in (5, 6):
            self._show_error("当前没有已知的特殊信号链路，请先启动输出或明确选择Signal05/Signal06")
            return False

        description = (
            f"Signal{source:02d} 启动成功后自动查询功放状态"
            if automatic
            else f"查询Signal{source:02d}当前占用功放状态"
        )
        if not self._send_command(source, 0x13, b"", description):
            return False

        self.pending_special_status_source = source
        prefix = "自动查询" if automatic else "查询"
        self.special_pa_status_label.setText(
            f"功放状态：{prefix}Signal{source:02d}映射功放，等待应答…"
        )
        self.special_pa_status_label.setStyleSheet("color:#d17b00;font-weight:600")
        return True

    @staticmethod
    def _format_pa_status(status) -> str:
        output = "开启" if status.output_enabled else "关闭"
        reserved = bytes_hex(status.reserved) or "无"
        return (
            f"心跳计数={status.heartbeat_count} · 输出={output} · "
            f"故障={status.fault_text}（0x{status.fault_flags:02X}） · "
            f"温度={status.temperature_c}°C · 电压={status.voltage_mv}mV · "
            f"电流={status.current_ma}mA · 功率={status.power_dbm:.1f}dBm · "
            f"保留={reserved}"
        )

    def _stop_current_special(self) -> None:
        source = self._preferred_special_source()
        if source == 0:
            source = self.last_special_source
        if source not in (5, 6):
            self._show_error("当前没有已知的特殊信号源，请使用恢复关闭Signal05或Signal06")
            return
        self._stop_special_source(source)

    def _stop_special_source(self, source: int) -> None:
        if self._send_command(
            source, 0x0D, external_close_payload(), f"关闭Signal{source:02d}输出"
        ):
            self.last_special_source = source
            self.last_special_function = 0x0D
            self.pending_special_replies[source, 0x0D] = time.monotonic() + 8
            self.special_status_label.setText(f"当前输出：等待关闭Signal{source:02d}")
            self.special_status_label.setStyleSheet("color:#d17b00;font-weight:600")

    def _update_special_fields(self) -> None:
        mode = self._special_mode()
        is_multi = mode == 0x28
        has_offset = mode == 0x32
        self.center_label.setVisible(not is_multi)
        self.center_frequency_spin.setVisible(not is_multi)
        self.offset_label.setVisible(has_offset)
        self.offset_spin.setVisible(has_offset)
        self.multi_label.setVisible(is_multi)
        self.multi_frequency_edit.setVisible(is_multi)
        self.multi_bandwidth_label.setVisible(is_multi)
        self.multi_bandwidth_edit.setVisible(is_multi)
        self.multi_bandwidth_combo.setVisible(is_multi)
        self._update_route_hint()

    def _update_route_hint(self) -> None:
        mode = self._special_mode()
        is_comb = mode == 0x28
        span_hint = ""
        try:
            source, frequencies = self._resolve_special_source()
            if is_comb:
                for item in self.single_point_bandwidth_items:
                    item.setEnabled(len(frequencies) == 1)
                bandwidths = self._current_comb_bandwidths(len(frequencies))
                low, high = validate_comb_ranges(frequencies, bandwidths)
                span = high - low
                span_hint = f"占用 {low:g}–{high:g} MHz · 总跨度 {span:g} MHz"
                if len(frequencies) > 1:
                    remaining = MAX_COMB_SPAN_MHZ - span
                    span_hint += f" · 剩余 {remaining:g} MHz" if remaining else " · 已达上限"
                elif span >= MAX_COMB_SPAN_MHZ:
                    span_hint += " · 仅限单点"
                span_hint += "\n"
            if source == 5:
                text = "预计路由：Signal05 → 功放4（6～8GHz）"
                text += "。界面填写实际6～8GHz输出频率，下发前自动减去5GHz。"
            else:
                pa, db, _ = signal6_startup_settings(frequencies[0], mode)
                band = (f"{MIN_FREQUENCY_MHZ}～999MHz", "1～2GHz", "2～4GHz", "4～6GHz")[pa - 1]
                text = f"启动前自动设置衰减为 {db} dB。"
                if is_comb and pa == 1:
                    text += "功率备注 110 W。"
                text += f"\nSignal06 → 功放{pa}（{band}），全局独占。请先关闭其他链路。"
            self.route_hint_label.setText(span_hint + text)
            self.route_hint_label.setStyleSheet("")
            self.special_start_button.setEnabled(True)
        except ProtocolError as exc:
            self.special_start_button.setEnabled(not is_comb)
            self.route_hint_label.setText(f"参数提示：{exc}")
            self.route_hint_label.setStyleSheet("color:#c62828;background:#fff1f1;padding:7px")

    def _restart_heartbeat_timer(self) -> None:
        self.heartbeat_timer.stop()
        if self.transport.connected and self.auto_heartbeat_check.isChecked():
            self.heartbeat_watch_started = time.monotonic()
            self.heartbeat_timer.start(self.heartbeat_interval_spin.value() * 1000)

    def _send_heartbeat(self, force_log: bool = False) -> None:
        if not self.transport.connected:
            if force_log:
                self._show_error("尚未连接设备")
            return
        frame = heartbeat_frame()
        if self.transport.send(frame):
            self.last_heartbeat_sent = time.monotonic()
            self.heartbeat_status_label.setText("心跳已发送，等待应答…")
            if force_log or self.heartbeat_log_check.isChecked():
                self._log("TX", f"心跳\n    {bytes_hex(frame)}")

    def _refresh_heartbeat_age(self) -> None:
        if not self.transport.connected or not self.heartbeat_timer.isActive():
            return
        age = time.monotonic() - max(self.heartbeat_watch_started, self.last_heartbeat_ack)
        if age > max(15, self.heartbeat_interval_spin.value() * 2):
            self.device_status.setText("● 心跳应答超时")
            self.device_status.setStyleSheet("color:#c62828;font-weight:700")
            self._log("WARN", "心跳应答超时，正在自动重连")
            self.heartbeat_timer.stop()
            self.transport.disconnect()

    def _query_version(self) -> None:
        if not self.version_timer.isActive() and self._send_command(0, 0x0B):
            self.version_button.setEnabled(False)
            self.version_label.setText("查询中…")
            self.version_timer.start(3000)

    def _version_timeout(self) -> None:
        self.version_button.setEnabled(self.transport.connected)
        self.version_label.setText("查询超时")
        self.last_response_label.setText("设备版本查询超时")
        self._log("WARN", "设备版本查询超时")

    def _on_frame(self, frame: Frame) -> None:
        if not self._connection_started:
            return
        if frame.function in (0x0A, 0x0B) and frame.address != 0:
            self._log("WARN", f"忽略设备地址异常的应答\n    {frame.hex()}")
            return
        if frame.function == 0x0B:
            if not self.version_timer.isActive() or (frame.ack == 0 and not frame.params):
                self._log("WARN", f"忽略回显或非本次版本应答\n    {frame.hex()}")
                return
            self.version_timer.stop()
            self.version_button.setEnabled(True)
            try:
                message = f"设备软件版本 V{frame.device_version()}"
                level = "RX"
            except ProtocolError as exc:
                message = f"设备版本查询失败：{exc}"
                level = "ERROR"
            self.version_label.setText(message)
            self.last_response_label.setText(message)
            self._log(level, f"{message}\n    {frame.hex()}")
            return
        if frame.function == 0x0A:
            if frame.ack == 0xFF or self.last_heartbeat_sent <= self.last_heartbeat_ack:
                if self.heartbeat_log_check.isChecked():
                    self._log("WARN", f"忽略回显或重复心跳\n    {frame.hex()}")
                return
            if not frame.is_heartbeat_reply():
                message = f"心跳失败：{frame.ack_text}" if frame.ack else "心跳应答格式错误"
                self.device_status.setText("● 心跳异常")
                self.device_status.setStyleSheet("color:#c62828;font-weight:700")
                self.heartbeat_status_label.setText(message)
                self._log("ERROR", f"{message}\n    {frame.hex()}")
                return
            self.last_heartbeat_ack = time.monotonic()
            latency_ms = max(0.0, (self.last_heartbeat_ack - self.last_heartbeat_sent) * 1000.0)
            self.device_status.setText("● 设备正常")
            self.device_status.setStyleSheet("color:#16803a;font-weight:700")
            self.heartbeat_status_label.setText(f"心跳正常 · 往返约 {latency_ms:.1f} ms")
            if self.heartbeat_log_check.isChecked():
                self._log("RX", f"心跳应答 · {latency_ms:.1f}ms\n    {frame.hex()}")
            return

        query = frame.function == 0x28 and frame.address in self.pending_frequency_queries
        function_text = function_name(frame.address, frame.function, query=query)
        legacy_write = frame.function in (0x21, 0x28) and frame.address not in (5, 6) and not query
        if legacy_write:
            level, result = self._apply_legacy_results(frame)
        else:
            level = "RX" if frame.ack == 0 else "ERROR"
            result = frame.ack_text
        self.last_response_label.setText(
            f"{now_text()} · 地址0x{frame.address:02X} · {function_text} · "
            f"ACK=0x{frame.ack:02X} · {result} · 参数={bytes_hex(frame.params) or '无'}"
        )
        self._log(
            level,
            f"ADDR=0x{frame.address:02X} {function_text} ACK=0x{frame.ack:02X} {result}\n"
            f"    {frame.hex()}",
        )
        if not legacy_write:
            self._apply_response_state(frame)

    def _apply_legacy_results(self, frame: Frame) -> tuple[str, str]:
        try:
            results = frame.legacy_results()
        except ProtocolError as exc:
            return "WARN", str(exc)
        action = "链路控制" if frame.function == 0x21 else "频段设置"
        summary = []
        for address, status in results.items():
            text = frame.ack_text if frame.ack else legacy_status_text(frame.function, status)
            self.legacy_cards[address].set_status(f"{action}：{text}", status == 0)
            summary.append(f"Signal{address:02d} {text}")
        level = "ERROR" if frame.ack or any(results.values()) else "RX"
        return level, "、".join(summary) or frame.ack_text

    def _expire_pending_replies(self) -> None:
        now = time.monotonic()
        if self.last_narrow_command and now >= self.narrow_deadline:
            for address in self.last_narrow_command:
                self.narrow_status[address].setText("应答超时，状态未知")
                self.narrow_status[address].setStyleSheet("color:#c62828")
            self.last_narrow_command.clear()
        for address, deadline in list(self.pending_frequency_queries.items()):
            if now >= deadline:
                self.legacy_cards[address].set_status("频段查询：应答超时", False)
                del self.pending_frequency_queries[address]
        for key, deadline in list(self.pending_special_replies.items()):
            if now >= deadline:
                self.special_status_label.setText(f"Signal{key[0]:02d} 应答超时，状态未知")
                self.special_status_label.setStyleSheet("color:#c62828")
                del self.pending_special_replies[key]

    def _apply_response_state(self, frame: Frame) -> None:
        if frame.ack == 0xFF:
            return
        if frame.address in (5, 6) and frame.function in (0x0D, 0x28, 0x31, 0x32, 0x33):
            key = (frame.address, frame.function)
            if frame.params or key not in self.pending_special_replies:
                return
            del self.pending_special_replies[key]
        if frame.function == 0x28 and frame.address in self.pending_frequency_queries:
            address = frame.address
            card = self.legacy_cards[address]
            if frame.ack:
                card.set_status(f"频段查询失败：{frame.ack_text}", False)
            else:
                try:
                    start_mhz, stop_mhz = frame.frequency_range()
                except ProtocolError:
                    return
                card.start_spin.setValue(start_mhz)
                card.stop_spin.setValue(stop_mhz)
                card.set_status(
                    f"频段查询：{start_mhz}～{stop_mhz}MHz，带宽{stop_mhz - start_mhz}MHz",
                    True,
                )
            del self.pending_frequency_queries[address]
        elif frame.function == 0x13 and frame.address in self.legacy_cards:
            card = self.legacy_cards[frame.address]
            if frame.ack != 0:
                card.set_status(f"状态查询失败：{frame.ack_text}", False)
                if self.pending_special_status_source:
                    self.special_pa_status_label.setText(
                        f"功放状态查询失败：{frame.ack_text}"
                    )
                    self.special_pa_status_label.setStyleSheet(
                        "color:#c62828;font-weight:700"
                    )
                    self.pending_special_status_source = 0
                return
            try:
                status = parse_pa_status_payload(frame.params)
            except ProtocolError as exc:
                card.set_status(f"状态应答格式错误：{exc}", False)
                if self.pending_special_status_source:
                    self.special_pa_status_label.setText(f"功放状态应答格式错误：{exc}")
                    self.special_pa_status_label.setStyleSheet(
                        "color:#c62828;font-weight:700"
                    )
                    self.pending_special_status_source = 0
                return

            detail = self._format_pa_status(status)
            card.set_status(f"功放状态：{detail}", True)
            if self.pending_special_status_source:
                source = self.pending_special_status_source
                self.special_pa_status_label.setText(
                    f"Signal{source:02d} → 功放{frame.address}：{detail}"
                )
                self.special_pa_status_label.setStyleSheet(
                    "color:#16803a;font-weight:600"
                )
                if self.active_special_source == source:
                    self.active_special_pa = frame.address
                self.pending_special_status_source = 0
        elif frame.function == 0x13 and frame.address in (5, 6):
            if frame.ack == 0:
                text = "固件返回了逻辑地址，应返回物理功放地址0x01～0x04"
            else:
                text = frame.ack_text
            self.special_pa_status_label.setText(
                f"Signal{frame.address:02d}功放状态查询失败：{text}"
            )
            self.special_pa_status_label.setStyleSheet("color:#c62828;font-weight:700")
            if self.pending_special_status_source == frame.address:
                self.pending_special_status_source = 0
        elif frame.function == 0x2C:
            if frame.address != 0xFF or frame.params or not self.last_narrow_command:
                return
            ok = frame.ack == 0
            for address, enabled in self.last_narrow_command.items():
                self.narrow_status[address].setText(
                    ("打开" if enabled else "关闭") if ok else frame.ack_text
                )
                self.narrow_status[address].setStyleSheet(
                    "color:#16803a;font-weight:600" if ok and enabled
                    else "color:#52606d" if ok
                    else "color:#c62828;font-weight:600"
                )
            self.last_narrow_command.clear()
        elif frame.address in (5, 6) and frame.function in (0x28, 0x31, 0x32, 0x33):
            if frame.ack == 0:
                self.special_status_label.setText(
                    f"当前输出：Signal{frame.address:02d} 已启动 · "
                    f"{frame.function_text}"
                )
                self.special_status_label.setStyleSheet("color:#16803a;font-weight:700")
                self.last_special_source = frame.address
                self.active_special_source = frame.address
                self.active_special_pa = self.last_special_pa
                self._query_special_pa_status(frame.address, automatic=True)
            else:
                self.special_status_label.setText(f"启动失败：{frame.ack_text}")
                self.special_status_label.setStyleSheet("color:#c62828;font-weight:700")
        elif frame.address in (5, 6) and frame.function == 0x0D:
            if frame.ack == 0:
                self.special_status_label.setText(f"当前输出：Signal{frame.address:02d} 已关闭")
                self.special_status_label.setStyleSheet("color:#52606d")
                if self.last_special_source == frame.address:
                    self.last_special_source = 0
                    self.last_special_pa = 0
                if self.active_special_source == frame.address:
                    self.active_special_source = 0
                    self.active_special_pa = 0
                if self.pending_special_status_source == frame.address:
                    self.pending_special_status_source = 0
                self.special_pa_status_label.setText("功放状态：链路已关闭")
                self.special_pa_status_label.setStyleSheet("color:#52606d")
            else:
                self.special_status_label.setText(
                    f"关闭Signal{frame.address:02d}失败：{frame.ack_text}，链路仍保持占用"
                )
                self.special_status_label.setStyleSheet("color:#c62828;font-weight:700")

    def _show_error(self, message: str) -> None:
        self._log("ERROR", message)
        QMessageBox.warning(self, "参数或操作错误", message)

    def _log(self, level: str, message: str) -> None:
        colors = {
            "TX": "#0d5bd7",
            "RX": "#138a3d",
            "ERROR": "#c62828",
            "WARN": "#b06800",
            "INFO": "#334e5c",
        }
        color = colors.get(level, "#334e5c")
        safe = message.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")
        safe = safe.replace("\n", "<br>&nbsp;&nbsp;&nbsp;&nbsp;")
        bar = self.log_edit.verticalScrollBar()
        follow = bar.value() == bar.maximum()
        if not follow:
            # 记录首行位置，淘汰旧日志时保持当前阅读位置。
            anchor = self.log_edit.cursorForPosition(QPoint(0, 0))
            top = self.log_edit.cursorRect(anchor).top()
        self.log_edit.append(
            f"<span style='color:{color}'><b>[{now_text()}] {level}</b> {safe}</span>"
        )
        if follow:
            bar.setValue(bar.maximum())
        else:
            bar.setValue(bar.value() + self.log_edit.cursorRect(anchor).top() - top)

    def _save_log(self) -> None:
        default_name = f"signal_log_{datetime.now():%Y%m%d_%H%M%S}.txt"
        filename, _ = QFileDialog.getSaveFileName(
            self, "保存通信日志", str(Path.cwd() / default_name), "文本文件 (*.txt)"
        )
        if not filename:
            return

        data = self.log_edit.toPlainText().encode("utf-8")
        output = QSaveFile(filename)
        if not output.open(QIODevice.WriteOnly | QIODevice.Text):
            self._show_error(f"无法打开日志文件：{output.errorString()}")
            return
        if output.write(data) != len(data):
            error = output.errorString()
            output.cancelWriting()
            self._show_error(f"写入通信日志失败：{error}")
            return
        if not output.commit():
            self._show_error(f"保存通信日志失败：{output.errorString()}")
            return
        self.statusBar().showMessage(f"日志已保存：{filename}", 5000)

    def closeEvent(self, event) -> None:  # noqa: N802 - Qt API
        self._connection_started = False
        self.reconnect_timer.stop()
        self.version_timer.stop()
        self.heartbeat_timer.stop()
        self.transport.disconnect()
        event.accept()


def main() -> int:
    app = QApplication(sys.argv)
    app.setStyle("Fusion")
    window = MainWindow()
    window.show()
    if os.environ.get("SIGNAL_HOST_SMOKE_TEST") == "1":
        QTimer.singleShot(300, app.quit)
    return app.exec_()


if __name__ == "__main__":
    raise SystemExit(main())
