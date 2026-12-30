package main

import (
	"net"
	"strings"
	"testing"
	"time"

	"dr500/protocol"
)

func expectNoiseFrame(t *testing.T, device net.Conn, address, function int, params string) {
	t.Helper()
	frame := readDeviceFrame(t, device)
	if int(frame.Address) != address || int(frame.Function) != function || frame.Ack != 0 || protocol.Hex(frame.Params) != params {
		t.Fatalf("期望地址 %02X、功能 %02X、参数 %s，实际 %s", address, function, params, frame.Hex())
	}
}

func noiseTimer(c *Controller, address int) *time.Timer {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.outputTimers[address]
}

func TestNoiseDefaultFrequencyRanges(t *testing.T) {
	cards := NewController().GetState().Legacy
	want := []LegacyFrequencyInput{{1, 750, 800}, {2, 1500, 1550}, {3, 2400, 2450}, {4, 5600, 5650}}
	bounds := [4][2]int{{70, 1000}, {1000, 2000}, {2000, 4000}, {4000, 8000}}
	if len(cards) != len(want) {
		t.Fatalf("期望 %d 路噪声调频，实际 %d 路", len(want), len(cards))
	}
	for i, card := range cards {
		got := LegacyFrequencyInput{card.Address, card.StartMHz, card.StopMHz}
		if got != want[i] {
			t.Errorf("默认频段应为 %+v，实际 %+v", want[i], got)
		}
		if card.LowMHz != bounds[i][0] || card.HighMHz != bounds[i][1] {
			t.Errorf("Signal%02d公布的噪声频段错误：%d～%d", card.Address, card.LowMHz, card.HighMHz)
		}
	}
}

func TestNoiseSingleChannelUsesItsOwnAddress(t *testing.T) {
	c, device := localController(t)
	for _, tc := range []struct {
		band LegacyFrequencyInput
		want string
	}{
		{LegacyFrequencyInput{1, 70, 1000}, "01 01 00 46 03 E8"},
		{LegacyFrequencyInput{1, 700, 900}, "01 01 02 BC 03 84"},
		{LegacyFrequencyInput{2, 1500, 1700}, "01 02 05 DC 06 A4"},
		{LegacyFrequencyInput{3, 2400, 2600}, "01 03 09 60 0A 28"},
		{LegacyFrequencyInput{4, 5600, 5800}, "01 04 15 E0 16 A8"},
	} {
		address := tc.band.Address
		if err := c.BatchLegacyFrequency([]LegacyFrequencyInput{tc.band}); err != nil {
			t.Fatal(err)
		}
		expectNoiseFrame(t, device, address, 0x28, tc.want)
		reply := []byte{0, byte(address), 0}
		writeDeviceFrame(t, device, address, 0x28, reply)
		waitForState(t, c, func(s Snapshot) bool { return s.Legacy[address-1].FrequencyResult == "success" })
		for _, enabled := range []bool{true, false} {
			if err := c.BatchLegacyEnable([]int{address}, enabled); err != nil {
				t.Fatal(err)
			}
			params := []byte{2, byte(address), 0}
			if enabled {
				params[2] = 1
			}
			expectNoiseFrame(t, device, address, 0x21, protocol.Hex(params))
			writeDeviceFrame(t, device, address, 0x21, reply)
			waitForState(t, c, func(s Snapshot) bool {
				card := s.Legacy[address-1]
				return card.EnableConfirmed && card.Enabled == enabled && card.AutoStopAt == ""
			})
		}
	}
}

func TestNoiseUpdatedUpperBoundsAcceptTwentyMHz(t *testing.T) {
	c, device := enginePipeController(t)
	for _, test := range []struct {
		address, highMHz int
		payload          string
	}{
		{1, 1000, "01 01 03 D4 03 E8"},
		{2, 2000, "01 02 07 BC 07 D0"},
		{3, 4000, "01 03 0F 8C 0F A0"},
		{4, 8000, "01 04 1F 2C 1F 40"},
	} {
		if err := c.LegacyFrequency(test.address, test.highMHz-19, test.highMHz); err == nil || !strings.Contains(err.Error(), "带宽至少 20 MHz") {
			t.Fatalf("Signal%02d的19MHz频段未被明确拒绝：%v", test.address, err)
		}
		if err := c.LegacyFrequency(test.address, test.highMHz-19, test.highMHz+1); err == nil || !strings.Contains(err.Error(), "频率必须在") {
			t.Fatalf("Signal%02d上界+1频段未被明确拒绝：%v", test.address, err)
		}
		finished := make(chan error, 1)
		go func() { finished <- c.LegacyFrequency(test.address, test.highMHz-20, test.highMHz) }()
		expectNoiseFrame(
			t,
			device,
			test.address,
			0x28,
			test.payload,
		)
		if err := engineTaskResult(t, finished); err != nil {
			t.Fatal(err)
		}
		writeDeviceFrame(t, device, test.address, 0x28, []byte{0, byte(test.address), 0})
		waitForState(t, c, func(state Snapshot) bool {
			card := state.Legacy[test.address-1]
			return card.FrequencyResult == "success" && card.StartMHz == test.highMHz-20 && card.StopMHz == test.highMHz
		})
	}
	expectOutputQuiet(t, device, 20*time.Millisecond)
}

func TestNoiseMultiChannelUsesBroadcastAddress(t *testing.T) {
	c, device := localController(t)
	ranges := []LegacyFrequencyInput{{1, 750, 800}, {2, 1500, 1590}, {3, 2400, 2599}, {4, 5600, 5800}}
	for mask := 1; mask < 1<<len(ranges); mask++ {
		var selected []LegacyFrequencyInput
		var addresses []int
		frequency, open, closeParams, reply := []byte{1}, []byte{2}, []byte{2}, []byte{0}
		for i, band := range ranges {
			if mask&(1<<i) == 0 {
				continue
			}
			address := byte(band.Address)
			selected = append(selected, band)
			addresses = append(addresses, band.Address)
			frequency = append(frequency, address, byte(band.StartMHz>>8), byte(band.StartMHz), byte(band.StopMHz>>8), byte(band.StopMHz))
			open = append(open, address, 1)
			closeParams = append(closeParams, address, 0)
			reply = append(reply, address, 0)
		}
		if len(addresses) < 2 {
			continue
		}
		if err := c.BatchLegacyFrequency(selected); err != nil {
			t.Fatal(err)
		}
		expectNoiseFrame(t, device, 0xFF, 0x28, protocol.Hex(frequency))
		writeDeviceFrame(t, device, 0xFF, 0x28, reply)
		first := addresses[0] - 1
		waitForState(t, c, func(s Snapshot) bool { return s.Legacy[first].FrequencyResult == "success" })
		if err := c.StartNoiseFM(addresses, 60); err != nil {
			t.Fatal(err)
		}
		expectNoiseFrame(t, device, 0xFF, 0x21, protocol.Hex(open))
		writeDeviceFrame(t, device, 0xFF, 0x21, reply)
		waitForState(t, c, func(s Snapshot) bool { return s.Legacy[first].EnableConfirmed && s.Legacy[first].Enabled })
		if err := c.BatchLegacyEnable(addresses, false); err != nil {
			t.Fatal(err)
		}
		expectNoiseFrame(t, device, 0xFF, 0x21, protocol.Hex(closeParams))
		writeDeviceFrame(t, device, 0xFF, 0x21, reply)
		waitForState(t, c, func(s Snapshot) bool { return s.Legacy[first].EnableConfirmed && !s.Legacy[first].Enabled })
	}
}

func TestNoisePartialReplyWithUnknownChannelStatus(t *testing.T) {
	t.Parallel()
	c, device := localController(t)
	if err := c.StartNoiseFM([]int{1, 2, 3}, 10); err != nil {
		t.Fatal(err)
	}
	expectNoiseFrame(t, device, 0xFF, 0x21, "02 01 01 02 01 03 01")
	// 原始广播帧只报告 Signal01。帧头 ACK 为 00，通道结果为 03。
	raw := []byte{0x7E, 0x15, 0xFF, 0x21, 0, 3, 0, 1, 3, 0xC4, 0x7F}
	if _, err := device.Write(raw); err != nil {
		t.Fatal(err)
	}
	s := waitForState(t, c, func(s Snapshot) bool { return s.Legacy[0].EnableResult == "error" })
	card := s.Legacy[0]
	if !card.Enabled || card.EnableConfirmed || card.AutoStopAt != "" || noiseTimer(c, 1) != nil ||
		!strings.Contains(card.EnableError, "通道码 03") || !strings.Contains(card.EnableError, "未定义") {
		t.Fatalf("状态未确认时应显示原始通道码、保留关闭入口且不启动定时器：%+v", card)
	}
	entry := s.Logs[len(s.Logs)-1]
	if !entry.Received || entry.Level != "ERROR" || !strings.Contains(entry.Message, "ACK=0x00 Signal01") ||
		!strings.Contains(entry.Message, "通道码 03") || !strings.HasSuffix(entry.Message, protocol.Hex(raw)) {
		t.Fatalf("接收日志未保留通道异常：%+v", entry)
	}
	fields, err := c.ExplainLogFrame(s.LogRevision)
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) < 9 || fields[8].Name != "通道结果" || !strings.Contains(fields[8].Value, "通道码 03") {
		t.Fatalf("详情没有区分帧头应答和通道结果：%+v", fields)
	}
	if err := c.ClosePreviousNoiseFM([]int{1}); err != nil {
		t.Fatal(err)
	}
	expectNoiseFrame(t, device, 1, 0x21, "02 01 00")
	writeDeviceFrame(t, device, 1, 0x21, []byte{0, 1, 0})
	writeDeviceFrame(t, device, 0xFF, 0x21, []byte{0, 2, 0, 3, 5})
	s = waitForState(t, c, func(s Snapshot) bool { return s.Legacy[2].EnableResult == "error" })
	if s.Legacy[0].Enabled || s.Legacy[0].EnableError != "" || !s.Legacy[1].EnableConfirmed || s.Legacy[1].AutoStopAt == "" ||
		noiseTimer(c, 2) == nil || noiseTimer(c, 3) != nil || s.Legacy[2].AutoStopAt != "" {
		t.Fatalf("分批应答时只有确认成功的通道应开始计时：%+v", s.Legacy)
	}
	expectOutputQuiet(t, device, 9*time.Second)
	expectNoiseFrame(t, device, 2, 0x21, "02 02 00")
}

func TestNoiseTimerKeepsOnlyOriginalChannels(t *testing.T) {
	t.Parallel()
	c, device := localController(t)
	if err := c.StartNoiseFM([]int{1, 2, 3, 4}, 10); err != nil {
		t.Fatal(err)
	}
	expectNoiseFrame(t, device, 0xFF, 0x21, "02 01 01 02 01 03 01 04 01")
	for _, card := range c.GetState().Legacy {
		if card.AutoStopAt != "" || noiseTimer(c, card.Address) != nil {
			t.Fatal("收到开启确认前不应计时")
		}
	}
	writeDeviceFrame(t, device, 0xFF, 0x21, []byte{0, 1, 0, 2, 0, 3, 0, 4, 0})
	s := waitForState(t, c, func(s Snapshot) bool { return s.Legacy[3].EnableConfirmed })
	for _, card := range s.Legacy {
		if !card.EnableConfirmed || card.AutoStopAt == "" || card.AutoStopAt != s.Legacy[0].AutoStopAt || noiseTimer(c, card.Address) == nil {
			t.Fatalf("同一帧确认的通道应同时计时：%+v", card)
		}
	}
	if err := c.BatchLegacyEnable([]int{1}, false); err != nil {
		t.Fatal(err)
	}
	expectNoiseFrame(t, device, 1, 0x21, "02 01 00")
	writeDeviceFrame(t, device, 1, 0x21, []byte{0, 1, 0})
	if err := c.StartNoiseFM([]int{2}, 60); err != nil {
		t.Fatal(err)
	}
	expectNoiseFrame(t, device, 2, 0x21, "02 02 01")
	writeDeviceFrame(t, device, 2, 0x21, []byte{0, 2, 0})
	s = waitForState(t, c, func(s Snapshot) bool { return s.Legacy[1].EnableConfirmed })
	if s.Legacy[0].Enabled || s.Legacy[0].AutoStopAt != "" || s.Legacy[1].AutoStopAt == "" ||
		noiseTimer(c, 1) != nil || noiseTimer(c, 2) == nil || noiseTimer(c, 2) == noiseTimer(c, 3) {
		t.Fatalf("手动关闭或重新启动未正确替换旧定时任务：%+v", s.Legacy)
	}
	expectOutputQuiet(t, device, 9*time.Second)
	expectNoiseFrame(t, device, 0xFF, 0x21, "02 03 00 04 00")
	writeDeviceFrame(t, device, 0xFF, 0x21, []byte{0, 3, 0, 4, 0})
	s = waitForState(t, c, func(s Snapshot) bool { return !s.Legacy[2].Enabled && !s.Legacy[3].Enabled })
	if !s.Legacy[1].Enabled || !s.Legacy[1].EnableConfirmed || s.Legacy[2].AutoStopAt != "" || s.Legacy[3].AutoStopAt != "" {
		t.Fatalf("定时关闭影响重新启动的通道或未清除到期时间：%+v", s.Legacy)
	}
}

func TestNoiseDurationAndDisconnect(t *testing.T) {
	c, device := localController(t)
	if err := c.StartNoiseFM([]int{4}, 120); err != nil {
		t.Fatal(err)
	}
	expectNoiseFrame(t, device, 4, 0x21, "02 04 01")
	writeDeviceFrame(t, device, 4, 0x21, []byte{0, 4, 0})
	waitForState(t, c, func(s Snapshot) bool { return s.Legacy[3].AutoStopAt != "" })
	c.Disconnect()
	card := c.GetState().Legacy[3]
	if card.Enabled || card.AutoStopAt != "" || noiseTimer(c, 4) != nil {
		t.Fatalf("断开后仍有定时输出：%+v", card)
	}
}
