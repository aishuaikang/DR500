package protocol

import (
	"bytes"
	"reflect"
	"testing"
)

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

func TestExternalRoutingAndCommandValues(t *testing.T) {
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

	payload, err := ExternalMultifrequencyPayload([]int{1000, 1200}, []int{3, 7})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := BuildFrame(5, 0x28, payload, 0xff)
	if err != nil {
		t.Fatal(err)
	}
	if want := []byte{0x7e, 0x15, 0x05, 0x28, 0xff, 0x09, 0x01, 0x00, 0x02, 0x03, 0xe8, 0x03, 0x04, 0xb0, 0x07, 0x0a, 0x7f}; !bytes.Equal(frame, want) {
		t.Fatalf("multi-frequency frame = %x, want %x", frame, want)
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
			return LegacyFrequencyPayload([]LegacyFrequencyEntry{{Address: 2, StartMHz: 1000, StopMHz: 1400}})
		}, []byte{0x01, 0x02, 0x03, 0xe8, 0x05, 0x78}},
		{"legacy frequency query", func() ([]byte, error) { return LegacyFrequencyQueryPayload(3) }, []byte{0x00, 0x03, 0x00, 0x00, 0x00, 0x00}},
		{"narrowband", func() ([]byte, error) {
			return NarrowbandPayload([]NarrowbandEntry{{Address: 1, Enabled: true}, {Address: 2}})
		}, []byte{0x01, 0x02, 0x01, 0x01, 0x02, 0x00}},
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
				return ExternalMultifrequencyPayloadWithDuration([]int{1500, 2000}, []int{10, 20}, duration)
			},
			want: "7E 15 05 28 00 09 01 3C 02 05 DC 0A 07 D0 14 A0 7F",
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
	if _, err := LegacyFrequencyPayload([]LegacyFrequencyEntry{{Address: 2, StartMHz: 999, StopMHz: 1200}}); err == nil {
		t.Fatal("out-of-band legacy frequency was accepted")
	}
	if _, err := NarrowbandPayload([]NarrowbandEntry{{Address: 1}, {Address: 1}}); err == nil {
		t.Fatal("duplicate narrowband address was accepted")
	}
}
