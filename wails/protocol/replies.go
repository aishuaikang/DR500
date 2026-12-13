package protocol

import (
	"encoding/binary"
	"fmt"
)

// 通道结果按功能码定义，不能用帧头 ACK 的含义解释参数中的同一个数值。
func (f Frame) LegacyStatusText(status byte) string {
	if f.Ack != 0 {
		return f.AckDescription()
	}
	if status == 0 {
		return "成功"
	}
	if f.Function == 0x21 {
		switch status {
		case 4:
			return "功放开启失败（通道码 04）"
		case 5:
			return "数字源开启失败（通道码 05）"
		case 6:
			return "电流异常（通道码 06）"
		}
	}
	if f.Function == 0x28 && status == 7 {
		return "命令超时（通道码 07）"
	}
	return fmt.Sprintf("状态未确认（通道码 %02X 未定义）", status)
}

// 查询应答有两种记录格式：表格为标志加起止频率，部分固件还回传地址。
// 调用方必须已发起查询，因为五字节的批量写应答也以零开头。
func (f Frame) FrequencyRange() (LegacyFrequencyEntry, error) {
	address := int(f.Address)
	band, ok := LegacyBands[address]
	p := f.Params
	if !ok || f.Function != 0x28 || f.Ack != 0 || (len(p) != 5 && len(p) != 6) || p[0] != 0 {
		return LegacyFrequencyEntry{}, fmt.Errorf("无效的频段查询应答")
	}
	if len(p) == 6 {
		if p[1] != f.Address {
			return LegacyFrequencyEntry{}, fmt.Errorf("频段应答地址不一致")
		}
		p = p[1:]
	}
	start := int(binary.BigEndian.Uint16(p[1:3]))
	stop := int(binary.BigEndian.Uint16(p[3:5]))
	if start < band.LowMHz || start > stop || stop > band.HighMHz {
		return LegacyFrequencyEntry{}, fmt.Errorf("频段应答超出范围：%d～%dMHz", start, stop)
	}
	return LegacyFrequencyEntry{Address: address, StartMHz: start, StopMHz: stop}, nil
}

// Validate the entire list before changing any channel. Partial pairs, echoes
// and duplicate addresses must never count as successful confirmations.
func (f Frame) LegacyResults() (map[int]byte, error) {
	_, single := LegacyBands[int(f.Address)]
	p := f.Params
	if (!single && f.Address != 0xFF) || (f.Function != 0x28 && f.Function != 0x21) || f.Ack == 0xFF {
		return nil, fmt.Errorf("无效的通道应答")
	}
	statuses := make(map[int]byte)
	if len(p) == 0 && (f.Ack != 0 || f.Function == 0x21) {
		return statuses, nil
	}
	if len(p) < 3 || len(p)%2 == 0 || p[0] != 0 {
		return nil, fmt.Errorf("通道应答格式错误")
	}
	for i := 1; i < len(p); i += 2 {
		address := int(p[i])
		_, exists := statuses[address]
		if _, ok := LegacyBands[address]; !ok || exists || (single && p[i] != f.Address) {
			return nil, fmt.Errorf("通道应答地址重复或不匹配")
		}
		statuses[address] = p[i+1]
		if f.Ack != 0 {
			statuses[address] = f.Ack
		}
	}
	return statuses, nil
}
