package protocol

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strconv"
)

// LogField describes a contiguous range in the original frame, including its header.
type LogField struct {
	Offset int    `json:"offset"`
	Size   int    `json:"size"`
	Name   string `json:"name"`
	Value  string `json:"value"`
	Kind   string `json:"kind"`
}

type logFields []LogField

func (fields *logFields) add(size int, kind, name, value string) {
	offset := 0
	if n := len(*fields); n > 0 {
		prev := (*fields)[n-1]
		offset = prev.Offset + prev.Size
	}
	*fields = append(*fields, LogField{Offset: offset, Size: size, Kind: kind, Name: name, Value: value})
}

func (fields *logFields) param(size int, name, value string) {
	fields.add(size, "param", name, value)
}

func logAddress(address byte) string {
	switch address {
	case 0:
		return "主控设备"
	case 1, 2, 3, 4, 5, 6:
		return fmt.Sprintf("Signal%02d", address)
	case 0xFF:
		return "全部通道"
	default:
		return "未知地址"
	}
}

func logSwitch(value byte) string {
	switch value {
	case 0:
		return "关闭"
	case 1:
		return "开启"
	default:
		return "未知开关值"
	}
}

const LogEchoText = "请求回显，非应答"

// IsLogRequestEcho recognises request layouts that cannot also be successful replies.
// An empty ACK 00 is a valid reply for several other functions, including heartbeat.
func (f Frame) IsLogRequestEcho(query bool) bool {
	if f.Ack != 0 {
		return false
	}
	switch f.Function {
	case 0x0B:
		return f.Address == 0 && len(f.Params) == 0
	case 0x13:
		return f.Address >= 1 && f.Address <= 6 && len(f.Params) == 0
	case 0x0D, 0x21, 0x24, 0x28, 0x2C, 0x31, 0x32, 0x33, 0x90:
		if len(f.Params) > 0 {
			var params logFields
			params.request(f, query)
			return len(params) > 0
		}
	}
	return false
}

// LogFields annotates a DecodeFrame result for display only. ACK 00 in a
// transmitted command is a request flag, not confirmation from the device.
func LogFields(frame Frame, transmitted bool, query bool) []LogField {
	fields := make(logFields, 0, 8+len(frame.Params))
	fields.add(1, "start", "帧头", "报文开始")
	fields.add(1, "fixed", "固定字", "协议标识")
	echo := !transmitted && frame.IsLogRequestEcho(query)
	address := logAddress(frame.Address)
	if !transmitted && !echo && frame.Function == 0x13 && frame.Address >= 1 && frame.Address <= 4 {
		address = fmt.Sprintf("功放%d", frame.Address)
	}
	fields.add(1, "address", "设备地址", address)
	fields.add(1, "function", "功能码", FunctionName(frame.Address, frame.Function, query))
	if transmitted {
		flag := "请求"
		if frame.Ack != 0 && frame.Ack != 0xFF {
			flag = "未知发送标志"
		}
		fields.add(1, "ack", "应答标志", flag)
	} else if frame.Ack == 0xFF {
		fields.add(1, "ack", "应答标志", "请求标志，非应答")
	} else if echo {
		fields.add(1, "ack", "应答标志", LogEchoText)
	} else {
		fields.add(1, "ack", "应答码", frame.AckDescription())
	}
	fields.add(1, "length", "参数长度", fmt.Sprintf("%d 字节", len(frame.Params)))
	if len(frame.Params) > 0 {
		header := len(fields)
		if transmitted || echo {
			fields.request(frame, query)
		} else {
			fields.reply(frame, query)
		}
		if len(fields) == header {
			fields.param(len(frame.Params), "原始参数", "未解析")
		}
	}
	fields.add(1, "checksum", "校验和", "校验通过")
	fields.add(1, "end", "帧尾", "报文结束")
	return fields
}

func (fields *logFields) frequencyRange(start, stop int) {
	fields.param(2, "起始频率", fmt.Sprintf("%d MHz", start))
	fields.param(2, "截止频率", fmt.Sprintf("%d MHz", stop))
}

func (fields *logFields) request(f Frame, query bool) {
	p := f.Params
	n := len(p)
	_, single := LegacyBands[int(f.Address)]
	legacy := single || f.Address == 0xFF
	special := f.Address == 5 || f.Address == 6
	u16 := func(i int) int { return int(binary.BigEndian.Uint16(p[i:])) }
	frequency := func(name string, i int) {
		mhz := u16(i)
		value := fmt.Sprintf("%d MHz", mhz)
		if f.Address == 5 {
			value += fmt.Sprintf("（对应 %d MHz）", mhz+Signal05UpconverterOffsetMHz)
		}
		fields.param(2, name, value)
	}
	switch {
	case f.Function == 0x21 && legacy && p[0] == 2 && n >= 3 && n <= 1+2*len(LegacyBands) && n%2 == 1:
		fields.param(1, "操作标志", "链路控制")
		for i := 1; i < n; i += 2 {
			fields.add(1, "address", "通道地址", logAddress(p[i]))
			fields.param(1, "链路开关", logSwitch(p[i+1]))
		}
	case f.Function == 0x24 && single && n == 3 && p[0] <= 1 && p[1] == f.Address && p[2] <= 10:
		fields.param(1, "读写控制", []string{"读取", "写入保存"}[p[0]])
		fields.add(1, "address", "通道地址", logAddress(p[1]))
		if p[0] == 0 {
			fields.param(1, "占位字节", "读取时忽略")
		} else {
			fields.param(1, "功放 ATT", fmt.Sprintf("%d 档", p[2]))
		}
	case f.Function == 0x28 && single && query:
		expected, _ := LegacyFrequencyQueryPayload(int(f.Address))
		if bytes.Equal(p, expected) {
			fields.param(1, "操作标志", "频段查询")
			fields.add(1, "address", "通道地址", logAddress(p[1]))
			fields.param(4, "占位字节", "查询时填零")
		}
	case f.Function == 0x28 && legacy && !query && p[0] == 1 && n >= 6 && n <= 1+5*len(LegacyBands) && (n-1)%5 == 0:
		fields.param(1, "操作标志", "频段设置")
		for i := 1; i < n; i += 5 {
			fields.add(1, "address", "通道地址", logAddress(p[i]))
			fields.frequencyRange(u16(i+1), u16(i+3))
		}
	case f.Function == 0x2C && f.Address == 0xFF && (n == 4 || n == 6) && p[0] == 1 && n == 2+2*int(p[1]):
		fields.param(1, "操作标志", "窄带控制")
		fields.param(1, "通道数量", fmt.Sprintf("%d 路", p[1]))
		for i := 2; i < n; i += 2 {
			fields.add(1, "address", "窄带通道", fmt.Sprintf("PA%d", p[i]))
			fields.param(1, "通道开关", logSwitch(p[i+1]))
		}
	case f.Function == 0x28 && special && n >= 6 && p[0] == 1 && p[2] <= MaxCombPoints && n == 3+3*int(p[2]):
		fields.param(1, "操作标志", "梳状谱设置")
		fields.param(1, "报文倒计时", fmt.Sprintf("%d 秒", p[1]))
		fields.param(1, "频点数量", fmt.Sprintf("%d 个", p[2]))
		for i := 3; i < n; i += 3 {
			frequency(fmt.Sprintf("频点 %d", i/3), i)
			fields.param(1, fmt.Sprintf("带宽 %d", i/3), fmt.Sprintf("%g MHz", float64(p[i+2])*2.5))
		}
	case special && ((f.Function == 0x31 || f.Function == 0x32) && n == 5 || f.Function == 0x33 && n == 3):
		fields.param(1, "报文倒计时", fmt.Sprintf("%d 秒", p[0]))
		frequency("中心频率", 1)
		if n == 5 {
			fields.param(2, "频偏", fmt.Sprintf("%d kHz", u16(3)))
		}
	case f.Function == 0x90 && special && n == 4:
		fields.param(4, "衰减值", fmt.Sprintf("%.3f dB", float64(binary.BigEndian.Uint32(p))/1000))
	case f.Function == 0x0D && special && bytes.Equal(p, ExternalClosePayload()):
		fields.param(2, "关闭参数", "关闭输出")
	}
}

func (fields *logFields) reply(f Frame, query bool) {
	p := f.Params
	switch {
	case f.Function == 0x24:
		if value, write, ok := f.LegacyATTResult(); ok {
			if write {
				fields.add(1, "address", "写入通道", logAddress(p[0]))
			} else {
				fields.param(1, "读取结果", "成功")
			}
			fields.param(1, "功放 ATT", fmt.Sprintf("%d 档", value))
		}
	case f.Function == 0x0B:
		if _, err := f.DeviceVersion(); err == nil {
			fields.param(1, "主版本号", strconv.Itoa(int(p[0])))
			fields.param(1, "次版本号", strconv.Itoa(int(p[1])))
		}
	case f.Function == 0x13 && f.Ack == 0 && f.Address >= 1 && f.Address <= 4:
		if status, err := ParsePAStatusPayload(p); err == nil {
			fields.param(1, "心跳计数", fmt.Sprintf("%d 次", status.HeartbeatCount))
			fields.param(1, "输出状态", logSwitch(p[1]))
			fields.param(1, "故障标志", status.FaultText())
			fields.param(1, "温度", fmt.Sprintf("%d °C", status.TemperatureC))
			fields.param(2, "电压", fmt.Sprintf("%d mV", status.VoltageMV))
			fields.param(2, "电流", fmt.Sprintf("%d mA", status.CurrentMA))
			fields.param(2, "功率", fmt.Sprintf("%.1f dBm", status.PowerDBM))
			fields.param(len(status.Reserved), "保留区", "未定义")
		}
	case f.Function == 0x28 && query:
		if entry, err := f.FrequencyRange(); err == nil {
			fields.param(1, "操作标志", "频段查询应答")
			if len(p) == 6 {
				fields.add(1, "address", "通道地址", logAddress(p[1]))
			}
			fields.frequencyRange(entry.StartMHz, entry.StopMHz)
		}
	case f.Function == 0x21 || f.Function == 0x28:
		if _, err := f.LegacyResults(); err == nil {
			fields.param(1, "应答标志", "通道结果")
			for i := 1; i < len(p); i += 2 {
				fields.add(1, "address", "通道地址", logAddress(p[i]))
				result := f.LegacyStatusText(p[i+1])
				if f.Ack != 0 {
					result = "以整帧应答为准"
				}
				fields.add(1, "ack", "通道结果", result)
			}
		}
	}
}
