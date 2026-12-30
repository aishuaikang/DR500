package protocol

import "testing"

func TestLegacyATTFrames(t *testing.T) {
	var stream []byte
	for _, tc := range []struct {
		write bool
		hex   string
	}{{false, "7E 15 01 24 00 03 00 01 05 BD 7F"}, {true, "7E 15 01 24 00 03 01 01 05 BC 7F"}} {
		p, err := LegacyATTPayload(1, tc.write, 5)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := BuildFrame(1, 0x24, p, 0)
		if err != nil || Hex(raw) != tc.hex {
			t.Fatalf("frame %s, %v", Hex(raw), err)
		}
		f, err := DecodeFrame(raw)
		if err != nil || !f.IsLogRequestEcho(false) {
			t.Fatalf("echo %+v", f)
		}
		checkedLogFields(t, f, true, false)
		stream = append(stream, raw...)
	}
	parser := NewFrameStreamParser()
	if len(parser.Feed(stream[:6])) != 0 || len(parser.Feed(stream[6:])) != 2 || len(parser.Feed(stream)) != 2 {
		t.Fatal("fragmented/coalesced ATT frames")
	}
	for _, f := range []Frame{{Address: 1, Function: 0x24, Params: []byte{0, 0}}, {Address: 4, Function: 0x24, Params: []byte{4, 10}}} {
		value, write, ok := f.LegacyATTResult()
		if !ok || value != int(f.Params[1]) || write != (f.Address == 4) {
			t.Fatalf("bad result %+v", f)
		}
		checkedLogFields(t, f, false, false)
	}
	for _, v := range []int{-1, 11} {
		if _, err := LegacyATTPayload(2, true, v); err == nil {
			t.Fatal("invalid ATT accepted", v)
		}
	}
	for _, v := range []int{0, 5, 6, 255} {
		if _, err := LegacyATTPayload(v, false, 0); err == nil {
			t.Fatal("invalid source accepted", v)
		}
	}
}
