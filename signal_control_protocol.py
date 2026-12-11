#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""DR500 host-computer protocol helpers.

Wire format: 7E 15 ADDR FUNC ACK LEN PARAMS CHECKSUM 7F.
The checksum is the low-byte two's complement of bytes from 0x15 through the
last parameter. There is no escaping, so stream parsing is length based.
"""

from __future__ import annotations

from dataclasses import dataclass
from typing import Iterable, Sequence

FRAME_START = 0x7E
FRAME_FIXED = 0x15
FRAME_END = 0x7F
MAX_PARAM_LEN = 248
SIGNAL05_UPCONVERTER_OFFSET_MHZ = 5000

ACK_TEXT = {
    0x00: "成功",
    0x01: "参数错误或功能不支持",
    0x02: "长度错误",
    0x03: "设备忙或链路互锁",
    0x04: "功放开启失败",
    0x05: "控制失败",
    0x07: "设备应答超时",
    0xFF: "请求",
}

FUNCTION_TEXT = {
    0x0A: "心跳",
    0x0D: "关闭输出",
    0x13: "状态查询",
    0x21: "普通信号链路控制",
    0x24: "旧信号源衰减",
    0x28: "频率设置/常规多频",
    0x2C: "窄带功放控制",
    0x31: "单音",
    0x32: "双音",
    0x33: "GFSK",
    0x90: "衰减设置",
}

LEGACY_BANDS = {
    1: (1, 999, "0–1 GHz"),
    2: (1000, 1999, "1–2 GHz"),
    3: (2000, 3999, "2–4 GHz"),
    4: (4000, 6000, "4–6 GHz"),
}


class ProtocolError(ValueError):
    """Raised when a command cannot be represented by the device protocol."""


@dataclass(frozen=True)
class Frame:
    address: int
    function: int
    ack: int
    params: bytes
    raw: bytes

    @property
    def ack_text(self) -> str:
        return ACK_TEXT.get(self.ack, f"未知状态 0x{self.ack:02X}")

    @property
    def function_text(self) -> str:
        return FUNCTION_TEXT.get(self.function, f"功能 0x{self.function:02X}")

    def hex(self) -> str:
        return " ".join(f"{value:02X}" for value in self.raw)


@dataclass(frozen=True)
class PowerAmplifierStatus:
    heartbeat_count: int
    output_enabled: bool
    fault_flags: int
    temperature_c: int
    voltage_mv: int
    current_ma: int
    power_dbm: float
    reserved: bytes

    @property
    def fault_text(self) -> str:
        faults: list[str] = []
        if self.fault_flags & 0x01:
            faults.append("过温")
        if self.fault_flags & 0x02:
            faults.append("驻波关断")
        if self.fault_flags & 0x04:
            faults.append("通信超时")
        unknown = self.fault_flags & ~0x07
        if unknown:
            faults.append(f"未知故障位0x{unknown:02X}")
        return "、".join(faults) if faults else "无"


def checksum(data: Iterable[int]) -> int:
    return (-sum(data)) & 0xFF


def _byte(value: int, name: str) -> int:
    if not 0 <= int(value) <= 0xFF:
        raise ProtocolError(f"{name}必须在0～255之间")
    return int(value)


def _u16(value: int, name: str) -> bytes:
    value = int(value)
    if not 0 <= value <= 0xFFFF:
        raise ProtocolError(f"{name}必须在0～65535之间")
    return value.to_bytes(2, "big")


def build_frame(address: int, function: int, params: bytes = b"", ack: int = 0x00) -> bytes:
    address = _byte(address, "地址")
    function = _byte(function, "功能码")
    ack = _byte(ack, "应答标志")
    params = bytes(params)
    if len(params) > MAX_PARAM_LEN:
        raise ProtocolError(f"参数长度不能超过{MAX_PARAM_LEN}字节")
    frame = bytearray((FRAME_START, FRAME_FIXED, address, function, ack, len(params)))
    frame.extend(params)
    frame.append(checksum(frame[1:]))
    frame.append(FRAME_END)
    return bytes(frame)


def decode_frame(raw: bytes) -> Frame:
    raw = bytes(raw)
    if len(raw) < 8:
        raise ProtocolError("报文长度不足")
    if raw[0] != FRAME_START or raw[1] != FRAME_FIXED or raw[-1] != FRAME_END:
        raise ProtocolError("报文头尾错误")
    param_len = raw[5]
    if param_len > MAX_PARAM_LEN or len(raw) != 8 + param_len:
        raise ProtocolError("报文参数长度不匹配")
    expected = checksum(raw[1:6 + param_len])
    if raw[6 + param_len] != expected:
        raise ProtocolError(
            f"校验错误：收到0x{raw[6 + param_len]:02X}，应为0x{expected:02X}"
        )
    return Frame(raw[2], raw[3], raw[4], raw[6:6 + param_len], raw)


def parse_pa_status_payload(params: bytes) -> PowerAmplifierStatus:
    params = bytes(params)
    if len(params) != 20:
        raise ProtocolError("功放状态参数必须正好为20字节")
    return PowerAmplifierStatus(
        heartbeat_count=params[0],
        output_enabled=params[1] == 0x01,
        fault_flags=params[2],
        temperature_c=int.from_bytes(params[3:4], "big", signed=True),
        voltage_mv=int.from_bytes(params[4:6], "big"),
        current_ma=int.from_bytes(params[6:8], "big"),
        power_dbm=int.from_bytes(params[8:10], "big") / 10.0,
        reserved=params[10:],
    )


class FrameStreamParser:
    """Length-based parser for a TCP byte stream."""

    def __init__(self) -> None:
        self.buffer = bytearray()

    def reset(self) -> None:
        self.buffer.clear()

    def feed(self, data: bytes) -> list[Frame]:
        self.buffer.extend(data)
        frames: list[Frame] = []
        while True:
            start = self.buffer.find(FRAME_START)
            if start < 0:
                self.buffer.clear()
                break
            if start:
                del self.buffer[:start]
            if len(self.buffer) < 6:
                break
            if self.buffer[1] != FRAME_FIXED:
                del self.buffer[0]
                continue
            param_len = self.buffer[5]
            if param_len > MAX_PARAM_LEN:
                del self.buffer[0]
                continue
            total_len = 8 + param_len
            if len(self.buffer) < total_len:
                break
            candidate = bytes(self.buffer[:total_len])
            if candidate[-1] != FRAME_END:
                del self.buffer[0]
                continue
            try:
                frames.append(decode_frame(candidate))
                del self.buffer[:total_len]
            except ProtocolError:
                del self.buffer[0]
        return frames


def heartbeat_frame() -> bytes:
    return build_frame(0x00, 0x0A, b"", ack=0xFF)


def legacy_enable_payload(entries: Sequence[tuple[int, bool]]) -> bytes:
    if not entries or len(entries) > 4:
        raise ProtocolError("普通信号控制数量必须为1～4")
    data = bytearray((0x02,))
    seen: set[int] = set()
    for address, enabled in entries:
        address = int(address)
        if address not in LEGACY_BANDS or address in seen:
            raise ProtocolError("普通信号地址必须是1～4且不能重复")
        seen.add(address)
        data.extend((address, 0x01 if enabled else 0x00))
    return bytes(data)


def legacy_frequency_payload(entries: Sequence[tuple[int, int, int]]) -> bytes:
    if not entries or len(entries) > 4:
        raise ProtocolError("频率设置数量必须为1～4")
    data = bytearray((0x01,))
    seen: set[int] = set()
    for address, start_mhz, stop_mhz in entries:
        address = int(address)
        if address not in LEGACY_BANDS or address in seen:
            raise ProtocolError("普通信号地址必须是1～4且不能重复")
        low, high, _ = LEGACY_BANDS[address]
        start_mhz, stop_mhz = int(start_mhz), int(stop_mhz)
        if not low <= start_mhz <= stop_mhz <= high:
            raise ProtocolError(
                f"Signal{address:02d}频率必须在{low}～{high}MHz内，且起始频率不能大于截止频率"
            )
        seen.add(address)
        data.append(address)
        data.extend(_u16(start_mhz, "起始频率"))
        data.extend(_u16(stop_mhz, "截止频率"))
    return bytes(data)


def legacy_frequency_query_payload(address: int) -> bytes:
    address = int(address)
    if address not in LEGACY_BANDS:
        raise ProtocolError("普通信号地址必须是1～4")
    return bytes((0x00, address, 0x00, 0x00, 0x00, 0x00))


def narrowband_payload(entries: Sequence[tuple[int, bool]]) -> bytes:
    if not entries or len(entries) > 2:
        raise ProtocolError("窄带控制数量必须为1～2")
    data = bytearray((0x01, len(entries)))
    seen: set[int] = set()
    for address, enabled in entries:
        address = int(address)
        if address not in (1, 2) or address in seen:
            raise ProtocolError("窄带地址必须是1或2且不能重复")
        seen.add(address)
        data.extend((address, 0x01 if enabled else 0x00))
    return bytes(data)


def signal6_pa_for_frequency(frequency_mhz: int) -> int:
    frequency_mhz = int(frequency_mhz)
    if 0 < frequency_mhz < 1000:
        return 1
    if 1000 <= frequency_mhz < 2000:
        return 2
    if 2000 <= frequency_mhz < 4000:
        return 3
    if 4000 <= frequency_mhz < 6000:
        return 4
    raise ProtocolError("Signal06频率必须满足0 < f < 6000MHz")


def validate_external_frequencies(source: int, frequencies_mhz: Sequence[int]) -> None:
    if source not in (5, 6):
        raise ProtocolError("特殊信号源只能选择Signal05或Signal06")
    if not frequencies_mhz:
        raise ProtocolError("至少需要一个频点")
    frequencies = [int(value) for value in frequencies_mhz]
    if source == 5:
        if any(not 6000 <= value <= 8000 for value in frequencies):
            raise ProtocolError("Signal05频率范围为6000～8000MHz")
        return
    routes = {signal6_pa_for_frequency(value) for value in frequencies}
    if len(routes) != 1:
        raise ProtocolError("Signal06多频输出的所有频点必须位于同一个功放频段")


def external_command_frequencies(
    source: int, frequencies_mhz: Sequence[int]
) -> list[int]:
    """Convert physical output frequencies to signal-source command values.

    Signal05 is followed by a fixed +5 GHz up-converter, so its protocol must
    receive the requested physical frequency minus 5000 MHz. Validation is
    intentionally performed before conversion so routing always uses the
    actual 6～8 GHz output frequency.
    """

    frequencies = [int(value) for value in frequencies_mhz]
    validate_external_frequencies(source, frequencies)
    if source == 5:
        return [value - SIGNAL05_UPCONVERTER_OFFSET_MHZ for value in frequencies]
    return frequencies


def choose_external_source(frequencies_mhz: Sequence[int], preferred: int = 0) -> int:
    frequencies = [int(value) for value in frequencies_mhz]
    if not frequencies:
        raise ProtocolError("至少需要一个频点")
    if preferred in (5, 6):
        validate_external_frequencies(preferred, frequencies)
        return preferred
    if preferred != 0:
        raise ProtocolError("信号源选择无效")
    if all(6000 <= value <= 8000 for value in frequencies):
        return 5
    if all(0 < value < 6000 for value in frequencies):
        validate_external_frequencies(6, frequencies)
        return 6
    raise ProtocolError("自动选择时频点不能跨越Signal05/Signal06的6000MHz边界")


def external_multifrequency_payload(
    frequencies_mhz: Sequence[int], bandwidth: int | Sequence[int]
) -> bytes:
    frequencies = [int(value) for value in frequencies_mhz]
    if not frequencies or len(frequencies) > 81:
        raise ProtocolError("常规多频的频点数量必须为1～81")
    if isinstance(bandwidth, int):
        bandwidths = [bandwidth] * len(frequencies)
    else:
        bandwidths = [int(value) for value in bandwidth]
    if len(bandwidths) != len(frequencies):
        raise ProtocolError("每个频点必须有对应带宽")
    data = bytearray((0x01, 0x00, len(frequencies)))
    for frequency, point_bandwidth in zip(frequencies, bandwidths):
        data.extend(_u16(frequency, "频率"))
        data.append(_byte(point_bandwidth, "带宽"))
    if len(data) > MAX_PARAM_LEN:
        raise ProtocolError("常规多频参数过长")
    return bytes(data)


def external_tone_payload(center_mhz: int, offset_khz: int) -> bytes:
    offset_khz = int(offset_khz)
    if not 0 <= offset_khz <= 20000:
        raise ProtocolError("频偏必须在0～20000kHz之间")
    return b"\x00" + _u16(center_mhz, "中心频率") + _u16(offset_khz, "频偏")


def external_gfsk_payload(center_mhz: int) -> bytes:
    return b"\x00" + _u16(center_mhz, "中心频率")


def external_close_payload() -> bytes:
    return b"\x01\x00"


def attenuation_payload_db(db_value: float) -> bytes:
    db_value = float(db_value)
    if not 10.0 <= db_value <= 40.0:
        raise ProtocolError("衰减值必须在10～40dB之间")
    scaled = round(db_value * 1000.0)
    return scaled.to_bytes(4, "big")


def parse_frequency_list(text: str) -> list[int]:
    normalized = text.replace("，", ",").replace(";", ",").replace("；", ",")
    values = [part.strip() for part in normalized.split(",") if part.strip()]
    if not values:
        raise ProtocolError("请输入至少一个频点")
    try:
        return [int(value) for value in values]
    except ValueError as exc:
        raise ProtocolError("频点必须是用逗号分隔的整数MHz") from exc


def parse_bandwidth_list(text: str, expected_count: int) -> list[int]:
    normalized = text.replace("，", ",").replace(";", ",").replace("；", ",")
    values = [part.strip() for part in normalized.split(",") if part.strip()]
    if len(values) != int(expected_count):
        raise ProtocolError(f"带宽数量必须与频点数量一致（需要{expected_count}个）")
    try:
        bandwidths = [int(value) for value in values]
    except ValueError as exc:
        raise ProtocolError("带宽必须是用逗号分隔的整数") from exc
    if any(not 0 <= value <= 255 for value in bandwidths):
        raise ProtocolError("每个带宽协议值必须在0～255之间")
    return bandwidths
