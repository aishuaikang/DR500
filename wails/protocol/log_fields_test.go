package protocol

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func checkedLogFields(t *testing.T, f Frame, tx, query bool) []LogField {
	t.Helper()
	raw, err := BuildFrame(int(f.Address), int(f.Function), f.Params, int(f.Ack))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeFrame(raw)
	if err != nil {
		t.Fatal(err)
	}
	fields := LogFields(decoded, tx, query)
	offset := 0
	for _, field := range fields {
		if field.Offset != offset || field.Size <= 0 || field.Kind == "" || field.Name == "" || field.Value == "" {
			t.Fatalf("invalid field at offset %d: %+v", offset, field)
		}
		offset += field.Size
	}
	if offset != len(raw) || !bytes.Equal(decoded.Raw, raw) {
		t.Fatalf("field coverage or frame changed: %d bytes, % X, want % X", offset, decoded.Raw, raw)
	}
	return fields
}

func TestLogFieldsHeader(t *testing.T) {
	f := Frame{Function: 0x0A}
	tx := checkedLogFields(t, f, true, false)
	for i, kind := range []string{"start", "fixed", "address", "function", "ack", "length", "checksum", "end"} {
		if tx[i].Kind != kind || tx[i].Size != 1 {
			t.Fatalf("field %d: %+v", i, tx[i])
		}
	}
	if tx[4].Value != "请求" || checkedLogFields(t, f, false, false)[4].Value != "成功" {
		t.Fatal("ACK 00 must be interpreted by direction")
	}
	f.Ack = 0xFF
	if checkedLogFields(t, f, true, false)[4].Value != "请求" || !strings.Contains(checkedLogFields(t, f, false, false)[4].Value, "非应答") {
		t.Fatal("a request echo is not a reply")
	}
	f.Ack = 0xA9
	for _, tx := range []bool{true, false} {
		if !strings.Contains(checkedLogFields(t, f, tx, false)[4].Value, "未知") {
			t.Fatal("unknown flag should be explicit")
		}
	}
}

func TestLogFieldsRequestEcho(t *testing.T) {
	for _, tc := range []struct {
		frame Frame
		query bool
	}{
		{Frame{Function: 0x0B}, false},
		{Frame{Address: 1, Function: 0x13}, false},
		{Frame{Address: 6, Function: 0x13}, false},
		{Frame{Address: 3, Function: 0x28, Params: []byte{0, 3, 0, 0, 0, 0}}, true},
		{Frame{Address: 0xFF, Function: 0x2C, Params: []byte{1, 1, 1, 0}}, false},
	} {
		tx := checkedLogFields(t, tc.frame, true, tc.query)
		echo := checkedLogFields(t, tc.frame, false, tc.query)
		if tx[4].Value != "请求" || echo[4].Name != "应答标志" || echo[4].Value != "请求回显，非应答" {
			t.Fatalf("wrong direction for %+v: %v / %v", tc.frame, tx[4], echo[4])
		}
		if tx[2] != echo[2] || !slices.Equal(tx[6:], echo[6:]) {
			t.Fatalf("echo must retain the request address and payload: %v / %v", tx, echo)
		}
	}
	for _, f := range []Frame{
		{Function: 0x0B, Ack: 7},
		{Address: 1, Function: 0x13, Ack: 3},
		{Address: 1, Function: 0x13, Params: make([]byte, 20)},
		{Address: 0xFF, Function: 0x2C},
		{Address: 3, Function: 0x28, Params: []byte{0, 3, 0}},
	} {
		fields := checkedLogFields(t, f, false, false)
		if fields[4].Name != "应答码" || fields[4].Value != f.AckDescription() {
			t.Fatalf("reply mistaken for echo: %+v", fields)
		}
	}
}

func TestLogFieldsParameters(t *testing.T) {
	tests := []struct {
		name      string
		frame     Frame
		tx, query bool
		function  string
		values    string
	}{
		{"single", Frame{Address: 5, Function: 0x31, Params: []byte{60, 5, 220, 3, 232}}, true, false,
			"单音", "60 秒|1500 MHz（对应 6500 MHz）|1000 kHz"},
		{"dual", Frame{Address: 6, Function: 0x32, Params: []byte{0, 7, 207, 78, 32}}, true, false,
			"双音", "0 秒|1999 MHz|20000 kHz"},
		{"gfsk", Frame{Address: 6, Function: 0x33, Params: []byte{60, 16, 4}}, true, false,
			"GFSK", "60 秒|4100 MHz"},
		{"comb", Frame{Address: 5, Function: 0x28, Params: []byte{1, 0, 2, 3, 232, 1, 4, 176, 4}}, true, false,
			"梳状谱", "梳状谱设置|0 秒|2 个|1000 MHz（对应 6000 MHz）|2.5 MHz|1200 MHz（对应 6200 MHz）|10 MHz"},
		{"level", Frame{Address: 6, Function: 0x90, Params: []byte{0, 0, 0x30, 0x39}}, true, false,
			"衰减设置", "12.345 dB"},
		{"close", Frame{Address: 5, Function: 0x0D, Params: ExternalClosePayload()}, true, false,
			"关闭输出", "关闭输出"},
		{"ranges", Frame{Address: 0xFF, Function: 0x28, Params: []byte{1, 1, 2, 238, 3, 182, 2, 3, 232, 5, 120}}, true, false,
			"噪声调频频段设置", "频段设置|Signal01|750 MHz|950 MHz|Signal02|1000 MHz|1400 MHz"},
		{"read", Frame{Address: 3, Function: 0x28, Params: []byte{0, 3, 0, 0, 0, 0}}, true, true,
			"噪声调频频段查询", "频段查询|Signal03|查询时填零"},
		{"read reply", Frame{Address: 4, Function: 0x28, Params: []byte{0, 22, 160, 22, 176}}, false, true,
			"噪声调频频段查询", "频段查询应答|5792 MHz|5808 MHz"},
		{"read with address", Frame{Address: 4, Function: 0x28, Params: []byte{0, 4, 22, 160, 22, 176}}, false, true,
			"噪声调频频段查询", "频段查询应答|Signal04|5792 MHz|5808 MHz"},
		{"write reply", Frame{Address: 0xFF, Function: 0x28, Params: []byte{0, 1, 0, 2, 7}}, false, false,
			"噪声调频频段设置", "通道结果|Signal01|成功|Signal02|命令超时（通道码 07）"},
		{"unknown channel code", Frame{Address: 0xFF, Function: 0x21, Params: []byte{0, 1, 3}}, false, false,
			"普通信号链路控制", "通道结果|Signal01|状态未确认（通道码 03 未定义）"},
		{"device errors", Frame{Address: 0xFF, Function: 0x21, Params: []byte{0, 1, 4, 2, 5, 3, 6}}, false, false,
			"普通信号链路控制", "通道结果|Signal01|功放开启失败（通道码 04）|Signal02|数字源开启失败（通道码 05）|Signal03|电流异常（通道码 06）"},
		{"links", Frame{Address: 0xFF, Function: 0x21, Params: []byte{2, 1, 1, 2, 0}}, true, false,
			"普通信号链路控制", "链路控制|Signal01|开启|Signal02|关闭"},
		{"links error", Frame{Address: 1, Function: 0x21, Ack: 3, Params: []byte{0, 1, 0}}, false, false,
			"普通信号链路控制", "通道结果|Signal01|以整帧应答为准"},
		{"narrow", Frame{Address: 0xFF, Function: 0x2C, Params: []byte{1, 2, 1, 1, 2, 0}}, true, false,
			"窄带功放控制", "窄带控制|2 路|PA1|开启|PA2|关闭"},
		{"version", Frame{Function: 0x0B, Params: []byte{3, 1}}, false, false,
			"设备版本查询", "3|1"},
		{"status", Frame{Address: 3, Function: 0x13, Params: []byte{7, 1, 11, 254, 19, 136, 0, 250, 1, 44, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}}, false, false,
			"状态查询", "7 次|开启|过温、驻波关断、未知故障位0x08|-2 °C|5000 mV|250 mA|30.0 dBm|未定义"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fields := checkedLogFields(t, tc.frame, tc.tx, tc.query)
			var values []string
			for _, field := range fields[6 : len(fields)-2] {
				values = append(values, field.Value)
			}
			if fields[3].Value != tc.function || strings.Join(values, "|") != tc.values {
				t.Fatalf("unexpected fields: %+v", fields)
			}
		})
	}
}

func TestLogFieldsKeepUnknownParameters(t *testing.T) {
	for _, tc := range []struct {
		frame     Frame
		tx, query bool
	}{
		{Frame{Function: 0x88, Params: bytes.Repeat([]byte{0x7E, 0x7F}, MaxParamLen/2)}, true, false},
		{Frame{Address: 5, Function: 0x28, Params: []byte{1, 0, 2, 3, 232, 1}}, true, false},
		{Frame{Address: 5, Function: 0x31, Params: []byte{1, 2, 3}}, true, false},
		{Frame{Address: 0xFF, Function: 0x2C, Params: []byte{1}}, true, false},
		{Frame{Address: 4, Function: 0x28, Params: []byte{0, 22, 160, 22, 176}}, false, false},
		{Frame{Address: 4, Function: 0x28, Params: []byte{0, 3, 22, 160, 22, 176}}, false, true},
		{Frame{Address: 1, Function: 0x13, Params: make([]byte, 19)}, false, false},
		{Frame{Function: 0x0B, Ack: 7, Params: []byte{3, 1}}, false, false},
	} {
		fields := checkedLogFields(t, tc.frame, tc.tx, tc.query)
		if len(fields) != 9 || fields[6].Name != "原始参数" || fields[6].Size != len(tc.frame.Params) {
			t.Fatalf("unexpected interpretation: %+v", fields)
		}
	}
}
