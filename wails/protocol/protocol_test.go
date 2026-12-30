package protocol

import (
	"bytes"
	"reflect"
	"testing"
)

func TestCombSinglePointBandwidths(t *testing.T) {
	const only20 = "梳状谱选择 20 MHz 时只能设置一个频点"
	const only30 = "梳状谱选择 30 MHz 时只能设置一个频点"
	const only40 = "梳状谱选择 40 MHz 时只能设置一个频点"
	frequencies := []int{1500, 1510, 1520}
	for _, tc := range []struct {
		text    string
		values  []int
		wantErr string
	}{
		{"8", []int{8}, ""},
		{"1,2,4,6", []int{1, 2, 4, 6}, ""},
		{"9", []int{9}, ""},
		{"12", []int{12}, ""},
		{"16", []int{16}, ""},
		{"2,12", []int{2, 12}, only30},
		{"8,8", []int{8, 8}, only20},
		{"8,4", []int{8, 4}, only20},
		{"4,8,4", []int{4, 8, 4}, only20},
		{"12,16", []int{12, 16}, only40},
		{"16,16", []int{16, 16}, only40},
		{"16,16,2", []int{16, 16, 2}, only40},
		{"8,16", []int{8, 16}, only40},
	} {
		t.Run(tc.text, func(t *testing.T) {
			got, parseErr := ParseBandwidthList(tc.text, len(tc.values))
			if tc.wantErr == "" {
				if parseErr != nil || !reflect.DeepEqual(got, tc.values) {
					t.Fatalf("parsed bandwidths: %v, %v", got, parseErr)
				}
				return
			}
			if parseErr == nil || parseErr.Error() != tc.wantErr || got != nil {
				t.Errorf("parsed invalid bandwidths: %v, %v", got, parseErr)
			}
			payload, buildErr := ExternalMultifrequencyPayload(frequencies[:len(tc.values)], tc.values)
			if buildErr == nil || buildErr.Error() != tc.wantErr || payload != nil {
				t.Errorf("encoded invalid bandwidths: %v, %v", payload, buildErr)
			}
		})
	}
}

func TestCombRanges(t *testing.T) {
	for _, tc := range []struct {
		name        string
		frequencies []int
		bandwidths  []int
		wantError   string
	}{
		{"touching", []int{7020, 7000}, []int{4, 4}, ""},
		{"overlap", []int{7000, 7019}, []int{4, 4}, "梳状谱第 1、2 行频点范围重叠"},
		{"duplicate", []int{7000, 7000}, []int{4, 2}, "梳状谱第 1、2 行频点范围重叠"},
		{"unsorted", []int{7000, 7100, 6986}, []int{4, 1, 2}, "梳状谱第 1、3 行频点范围重叠"},
		{"half MHz overlap", []int{7000, 7012}, []int{1, 4}, "梳状谱第 1、2 行频点范围重叠"},
		{"half MHz gap", []int{7000, 7013}, []int{1, 4}, ""},
		{"half MHz touching", []int{7000, 7005}, []int{1, 1}, ""},
		{"outer edges 1495 to 1545", []int{1500, 1520, 1530, 1540}, []int{2, 2, 2, 2}, "梳状谱总跨度不能超过 40 MHz，当前为 50 MHz"},
		{"exactly 40 MHz unsorted", []int{1520, 1530, 1500}, []int{2, 2, 2}, ""},
		{"five mixed points", []int{1500, 1508, 1516, 1524, 1532}, []int{1, 2, 1, 2, 1}, ""},
		{"mixed widths 39.5 MHz", []int{1532, 1500}, []int{2, 1}, ""},
		{"mixed widths 40.5 MHz", []int{1533, 1500}, []int{2, 1}, "梳状谱总跨度不能超过 40 MHz，当前为 40.5 MHz"},
		{"single invalid protocol value", []int{1500}, []int{256}, "每个带宽协议值必须在0～255之间"},
		{"single 40 MHz span", []int{1500}, []int{8}, ""},
		{"30 MHz on each side", []int{1500}, []int{12}, ""},
		{"40 MHz on each side", []int{1500}, []int{16}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := ExternalMultifrequencyPayload(tc.frequencies, tc.bandwidths)
			if tc.wantError != "" {
				if err == nil || err.Error() != tc.wantError || data != nil {
					t.Fatalf("payload %x, error %v, want %q", data, err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for i, frequency := range tc.frequencies {
				point := data[3+3*i : 6+3*i]
				if int(point[0])<<8|int(point[1]) != frequency || int(point[2]) != tc.bandwidths[i] {
					t.Fatalf("point %d changed in payload %x", i+1, data)
				}
			}
		})
	}
}

func TestNoiseBandwidthRange(t *testing.T) {
	if MinNoiseBandwidthMHz != 20 {
		t.Fatalf("噪声最小带宽应为20MHz，实际%d", MinNoiseBandwidthMHz)
	}
	for _, bounds := range []struct{ address, lowMHz, highMHz int }{
		{1, 70, 1000}, {2, 1000, 2000}, {3, 2000, 4000}, {4, 4000, 8000},
	} {
		address, lowMHz, highMHz := bounds.address, bounds.lowMHz, bounds.highMHz
		band := LegacyBands[address]
		if band.LowMHz != lowMHz || band.HighMHz != highMHz {
			t.Errorf("Signal%02d噪声频段错误：%+v", address, band)
		}
		for _, width := range []int{0, 19, 20, 21, 49, 50, 51, 100, 199, 200, 201, 400, highMHz - lowMHz} {
			entry := LegacyFrequencyEntry{Address: address, StartMHz: highMHz - width, StopMHz: highMHz}
			data, err := LegacyFrequencyPayload([]LegacyFrequencyEntry{entry})
			valid := width >= 20
			if valid != (err == nil) || valid != (data != nil) {
				t.Errorf("Signal%02d 带宽 %d MHz: %v, %v", address, width, data, err)
			}
		}
		for _, entry := range []LegacyFrequencyEntry{
			{address, lowMHz - 1, highMHz},
			{address, lowMHz, highMHz + 1},
			{address, highMHz, lowMHz},
		} {
			if data, err := LegacyFrequencyPayload([]LegacyFrequencyEntry{entry}); err == nil || data != nil {
				t.Errorf("无效频段不应通过校验：%+v", entry)
			}
		}
	}
}

func TestMainControllerReplies(t *testing.T) {
	heartbeat := []byte{0x7E, 0x15, 0, 0x0A, 0, 0, 0xE1, 0x7F}
	version := []byte{0x7E, 0x15, 0, 0x0B, 0, 2, 3, 1, 0xDA, 0x7F}
	stream := append(heartbeat, version...)
	for split := 0; split <= len(stream); split++ {
		parser := NewFrameStreamParser()
		frames := append(parser.Feed(stream[:split]), parser.Feed(stream[split:])...)
		if len(frames) != 2 || !frames[0].IsHeartbeatReply() {
			t.Fatalf("split %d: %+v", split, frames)
		}
		if got, err := frames[1].DeviceVersion(); err != nil || got != "3.1" {
			t.Fatalf("split %d: version = %q, err = %v", split, got, err)
		}
	}
	for _, f := range []Frame{
		{Function: 0x0A, Ack: 0xFF}, {Function: 0x0A, Ack: 7},
		{Function: 0x0A, Address: 1}, {Function: 0x0A, Params: []byte{0}},
		{Function: 0x0B}, {Function: 0x0B, Address: 1, Params: []byte{3, 1}},
		{Function: 0x0B, Ack: 1, Params: []byte{3, 1}}, {Function: 0x0B, Params: []byte{3}},
		{Function: 0x0B, Params: []byte{3, 1, 0}},
	} {
		if _, err := f.DeviceVersion(); f.IsHeartbeatReply() || err == nil {
			t.Fatalf("invalid reply accepted: %+v", f)
		}
	}
}

func TestFrameEncodingAndStreamParsing(t *testing.T) {
	heartbeat := HeartbeatFrame()
	if want := []byte{0x7e, 0x15, 0x00, 0x0a, 0xff, 0x00, 0xe2, 0x7f}; !bytes.Equal(heartbeat, want) {
		t.Fatalf("heartbeat frame = %x, want %x", heartbeat, want)
	}

	payload, err := LegacyEnablePayload([]LegacyEnableEntry{{Address: 1, Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	command, err := BuildFrame(1, 0x21, payload, 0xff)
	if err != nil {
		t.Fatal(err)
	}
	if want := []byte{0x7e, 0x15, 0x01, 0x21, 0xff, 0x03, 0x02, 0x01, 0x01, 0xc3, 0x7f}; !bytes.Equal(command, want) {
		t.Fatalf("legacy enable frame = %x, want %x", command, want)
	}

	parser := NewFrameStreamParser()
	if got := parser.Feed(command[:5]); len(got) != 0 {
		t.Fatalf("split frame returned %d frames before completion", len(got))
	}
	frames := parser.Feed(command[5:])
	if len(frames) != 1 || frames[0].Address != 1 || !bytes.Equal(frames[0].Params, payload) {
		t.Fatalf("split frame decoded as %+v", frames)
	}

	parser.Reset()
	frames = parser.Feed(append(append([]byte{0x00, 0xff}, heartbeat...), command...))
	if len(frames) != 2 || frames[0].Function != 0x0a || frames[1].Function != 0x21 {
		t.Fatalf("coalesced frames decoded as %+v", frames)
	}

	// Frame markers in the payload must not be mistaken for new frames.
	embeddedMarkers, err := BuildFrame(6, 0x33, []byte{0x7e, 0x7f}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := parser.Feed(embeddedMarkers); len(got) != 1 || !bytes.Equal(got[0].Params, []byte{0x7e, 0x7f}) {
		t.Fatalf("embedded markers decoded as %+v", got)
	}
}

func TestStreamParserRecoversAfterInvalidChecksum(t *testing.T) {
	invalid := HeartbeatFrame()
	invalid[6]++
	parser := NewFrameStreamParser()
	frames := parser.Feed(append(invalid, HeartbeatFrame()...))
	if len(frames) != 1 || frames[0].Function != 0x0a {
		t.Fatalf("parser returned %+v", frames)
	}
}

func TestSignal06StartupPresets(t *testing.T) {
	frames := map[int]string{
		1:  "7E 15 06 90 00 04 00 00 03 E8 66 7F",
		5:  "7E 15 06 90 00 04 00 00 13 88 B6 7F",
		10: "7E 15 06 90 00 04 00 00 27 10 1A 7F",
		20: "7E 15 06 90 00 04 00 00 4E 20 E3 7F",
	}
	for _, tc := range []struct {
		lowMHz, highMHz, pa, toneDB, combDB, combNoteW int
	}{
		{70, 999, 1, 20, 5, 110},
		{1000, 1999, 2, 20, 10, 0},
		{2000, 3999, 3, 20, 10, 0},
		{4000, 5999, 4, 5, 1, 0},
	} {
		for _, mhz := range []int{tc.lowMHz, tc.highMHz} {
			pa, band, err := Signal6RouteForFrequency(mhz)
			if err != nil || pa != tc.pa {
				t.Fatalf("%d MHz route = %d, %+v, %v", mhz, pa, band, err)
			}
			for _, mode := range []int{0x31, 0x32, 0x33, 0x28} {
				db, noteW := tc.toneDB, 0
				if mode == 0x28 {
					db, noteW = tc.combDB, tc.combNoteW
				}
				preset := band.StartupForMode(mode)
				if preset.StartupAttenuationDB != db || preset.PowerNoteW != noteW {
					t.Fatalf("%d MHz mode %02X preset = %+v", mhz, mode, preset)
				}
				frame, err := BuildFrame(6, 0x90, preset.StartupAttenuationPayload(), 0)
				if err != nil || Hex(frame) != frames[db] {
					t.Fatalf("%d MHz mode %02X attenuation = %s, %v", mhz, mode, Hex(frame), err)
				}
			}
		}
	}
	for _, mode := range []int{0x31, 0x32, 0x33, 0x28} {
		if SpecialBands()[4].StartupForMode(mode).StartupAttenuationPayload() != nil {
			t.Fatalf("unexpected Signal05 startup attenuation for mode %02X", mode)
		}
	}
}

func TestExternalRoutingAndCommandValues(t *testing.T) {
	if source, err := ChooseExternalSource([]int{70}, 0); err != nil || source != 6 {
		t.Fatalf("70 MHz should route to Signal06, got source %d and error %v", source, err)
	}
	if _, err := ChooseExternalSource([]int{69}, 0); err == nil {
		t.Fatal("Signal06 accepted a frequency below 70 MHz")
	}
	source, err := ChooseExternalSource([]int{6000, 8000}, 0)
	if err != nil || source != 5 {
		t.Fatalf("Signal05 route = %d, %v", source, err)
	}
	values, err := ExternalCommandFrequencies(source, []int{6000, 8000})
	if err != nil || !reflect.DeepEqual(values, []int{1000, 3000}) {
		t.Fatalf("Signal05 command frequencies = %v, %v", values, err)
	}
	source, err = ChooseExternalSource([]int{1000, 1999}, 0)
	if err != nil || source != 6 {
		t.Fatalf("Signal06 route = %d, %v", source, err)
	}
	if _, err := ChooseExternalSource([]int{999, 1000}, 0); err == nil {
		t.Fatal("cross-band Signal06 frequencies were accepted")
	}
	if _, err := ChooseExternalSource([]int{5999, 6000}, 0); err == nil {
		t.Fatal("mixed Signal05 and Signal06 frequencies were accepted")
	}

	payload, err := ExternalMultifrequencyPayload([]int{1000, 1020}, []int{3, 5})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := BuildFrame(5, 0x28, payload, 0xff)
	if err != nil {
		t.Fatal(err)
	}
	if want := []byte{0x7e, 0x15, 0x05, 0x28, 0xff, 0x09, 0x01, 0x00, 0x02, 0x03, 0xe8, 0x03, 0x03, 0xfc, 0x05, 0xc1, 0x7f}; !bytes.Equal(frame, want) {
		t.Fatalf("multi-frequency frame = %x, want %x", frame, want)
	}
}

func TestLegacyNoiseFrequencyBoundaries(t *testing.T) {
	for _, bounds := range []struct {
		address, lowMHz, highMHz int
		upperPayload             string
	}{
		{1, 70, 1000, "01 01 03 D4 03 E8"},
		{2, 1000, 2000, "01 02 07 BC 07 D0"},
		{3, 2000, 4000, "01 03 0F 8C 0F A0"},
		{4, 4000, 8000, "01 04 1F 2C 1F 40"},
	} {
		entry := LegacyFrequencyEntry{bounds.address, bounds.highMHz - 20, bounds.highMHz}
		data, err := LegacyFrequencyPayload([]LegacyFrequencyEntry{entry})
		if err != nil || Hex(data) != bounds.upperPayload {
			t.Fatalf("Signal%02d新上限的20MHz频段编码错误：%s / %v", bounds.address, Hex(data), err)
		}
		if _, err := LegacyFrequencyPayload([]LegacyFrequencyEntry{{bounds.address, bounds.lowMHz, bounds.lowMHz + 20}}); err != nil {
			t.Fatalf("Signal%02d合法下界与20MHz宽度被拒绝：%v", bounds.address, err)
		}
		for _, invalid := range []LegacyFrequencyEntry{
			{bounds.address, bounds.lowMHz - 1, bounds.lowMHz + 19},
			{bounds.address, bounds.highMHz - 19, bounds.highMHz},
			{bounds.address, bounds.highMHz - 19, bounds.highMHz + 1},
		} {
			if _, err := LegacyFrequencyPayload([]LegacyFrequencyEntry{invalid}); err == nil {
				t.Fatalf("Signal%02d接受越界或不足20MHz频段：%+v", bounds.address, invalid)
			}
		}
	}
}

func TestPowerAmplifierStatus(t *testing.T) {
	params := []byte{7, 1, 0x0b, 0xfe, 0x13, 0x88, 0x00, 0xfa, 0x01, 0x2c, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	status, err := ParsePAStatusPayload(params)
	if err != nil {
		t.Fatal(err)
	}
	if status.HeartbeatCount != 7 || !status.OutputEnabled || status.TemperatureC != -2 || status.VoltageMV != 5000 || status.CurrentMA != 250 || status.PowerDBM != 30 || status.FaultText() != "过温、驻波关断、未知故障位0x08" {
		t.Fatalf("status decoded as %+v", status)
	}
	if _, err := ParsePAStatusPayload(params[:19]); err == nil {
		t.Fatal("short status payload was accepted")
	}
}

func TestCommandPayloadVectors(t *testing.T) {
	tests := []struct {
		name  string
		build func() ([]byte, error)
		want  []byte
	}{
		{"legacy frequency", func() ([]byte, error) {
			return LegacyFrequencyPayload([]LegacyFrequencyEntry{{Address: 2, StartMHz: 1000, StopMHz: 1050}})
		}, []byte{0x01, 0x02, 0x03, 0xe8, 0x04, 0x1a}},
		{"legacy frequency query", func() ([]byte, error) { return LegacyFrequencyQueryPayload(3) }, []byte{0x00, 0x03, 0x00, 0x00, 0x00, 0x00}},
		{"narrowband", func() ([]byte, error) {
			return NarrowbandPayload([]NarrowbandEntry{{Address: 1, Enabled: true}})
		}, []byte{0x01, 0x01, 0x01, 0x01}},
		{"tone", func() ([]byte, error) { return ExternalTonePayload(1999, 20000) }, []byte{0x00, 0x07, 0xcf, 0x4e, 0x20}},
		{"gfsk", func() ([]byte, error) { return ExternalGFSKPayload(2800) }, []byte{0x00, 0x0a, 0xf0}},
		{"attenuation", func() ([]byte, error) { return AttenuationPayloadDB(12.345) }, []byte{0x00, 0x00, 0x30, 0x39}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := test.build()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, test.want) {
				t.Fatalf("payload = %x, want %x", got, test.want)
			}
		})
	}
	if got := ExternalClosePayload(); !bytes.Equal(got, []byte{0x01, 0x00}) {
		t.Fatalf("close payload = %x", got)
	}
}

func TestExternalDurationFrames(t *testing.T) {
	tests := []struct {
		name     string
		address  int
		function int
		build    func(int) ([]byte, error)
		want     string
	}{
		{
			name: "Signal05 single tone 60 seconds", address: 5, function: 0x31,
			build: func(duration int) ([]byte, error) { return ExternalTonePayloadWithDuration(1500, 1000, duration) },
			want:  "7E 15 05 31 00 05 3C 05 DC 03 E8 A8 7F",
		},
		{
			name: "Signal05 multi frequency 60 seconds", address: 5, function: 0x28,
			build: func(duration int) ([]byte, error) {
				return ExternalMultifrequencyPayloadWithDuration([]int{1500, 1520}, []int{2, 6}, duration)
			},
			want: "7E 15 05 28 00 09 01 3C 02 05 DC 02 05 F0 06 98 7F",
		},
		{
			name: "Signal06 GFSK 60 seconds", address: 6, function: 0x33,
			build: func(duration int) ([]byte, error) { return ExternalGFSKPayloadWithDuration(4100, duration) },
			want:  "7E 15 06 33 00 03 3C 10 04 5F 7F",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload, err := test.build(60)
			if err != nil {
				t.Fatal(err)
			}
			frame, err := BuildFrame(test.address, test.function, payload, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := Hex(frame); got != test.want {
				t.Fatalf("frame = %s, want %s", got, test.want)
			}
			for _, duration := range []int{-1, 256} {
				if _, err := test.build(duration); err == nil {
					t.Fatalf("invalid duration %d was accepted", duration)
				}
			}
		})
	}
}

func TestOperatorInputValidation(t *testing.T) {
	frequencies, err := ParseFrequencyList("1000， 1200; 1400；")
	if err != nil || !reflect.DeepEqual(frequencies, []int{1000, 1200, 1400}) {
		t.Fatalf("frequencies = %v, %v", frequencies, err)
	}
	bandwidths, err := ParseBandwidthList("1，2;3", 3)
	if err != nil || !reflect.DeepEqual(bandwidths, []int{1, 2, 3}) {
		t.Fatalf("bandwidths = %v, %v", bandwidths, err)
	}
	if _, err := ParseBandwidthList("256,3", 2); err == nil {
		t.Fatal("out-of-range bandwidth was accepted")
	}
	if _, err := LegacyFrequencyPayload([]LegacyFrequencyEntry{{Address: 2, StartMHz: 999, StopMHz: 1199}}); err == nil {
		t.Fatal("out-of-band legacy frequency was accepted")
	}
	for _, entries := range [][]NarrowbandEntry{
		nil, {{Address: 2}}, {{Address: 1}, {Address: 2}}, {{Address: 1}, {Address: 1}},
	} {
		if _, err := NarrowbandPayload(entries); err == nil {
			t.Fatalf("invalid narrowband entries accepted: %+v", entries)
		}
	}
}
func TestRangeRepliesAndInvalidChannelPairs(t *testing.T) {
	for _, data := range [][]byte{{0, 22, 160, 22, 176}, {0, 4, 22, 160, 22, 176}} {
		f := Frame{Address: 4, Function: 0x28, Params: data}
		entry, err := f.FrequencyRange()
		if err != nil || entry.StartMHz != 5792 || entry.StopMHz != 5808 {
			t.Fatalf("频段解析错误: %+v %v", entry, err)
		}
	}
	for _, data := range [][]byte{{0, 3, 22, 160, 22, 176}, {0, 4, 0, 0, 0, 0}, {0, 22, 176, 22, 160}} {
		f := Frame{Address: 4, Function: 0x28, Params: data}
		if _, err := f.FrequencyRange(); err == nil {
			t.Errorf("不应接受 %v", data)
		}
	}
	for _, data := range [][]byte{{0, 1, 0, 2}, {0, 1, 0, 1, 7}, {2, 1, 1}, {0, 5, 0}} {
		f := Frame{Address: 0xFF, Function: 0x21, Params: data}
		if _, err := f.LegacyResults(); err == nil {
			t.Errorf("不应接受 %v", data)
		}
	}
}
