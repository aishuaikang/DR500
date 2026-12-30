package protocol

import "fmt"

// LegacyATTPayload encodes the three-byte 0x24 control word. The read
// request keeps the placeholder used in the DR500 3.0 manual, section 4.1.8.
func LegacyATTPayload(source int, write bool, value int) ([]byte, error) {
	if _, ok := LegacyBands[source]; !ok {
		return nil, fmt.Errorf("功放 ATT 仅支持 Signal01～04")
	}
	if !write {
		return []byte{0, byte(source), 5}, nil
	}
	if value < 0 || value > 10 {
		return nil, fmt.Errorf("功放 ATT 必须是 0～10 的整数")
	}
	return []byte{1, byte(source), byte(value)}, nil
}

// The first reply byte is zero for a read, or the source address for a saved write.
func (f Frame) LegacyATTResult() (value int, write, ok bool) {
	if f.Function != 0x24 || f.Ack != 0 || f.Address < 1 || f.Address > 4 || len(f.Params) != 2 || f.Params[1] > 10 {
		return 0, false, false
	}
	if f.Params[0] != 0 && f.Params[0] != f.Address {
		return 0, false, false
	}
	return int(f.Params[1]), f.Params[0] != 0, true
}
