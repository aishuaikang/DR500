package main

import (
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dr500/protocol"
)

func localController(t *testing.T) (*Controller, net.Conn) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	c := NewController()
	t.Cleanup(c.Disconnect)
	if err := c.Connect("127.0.0.1", listener.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	readDeviceFrame(t, conn)
	return c, conn
}

func TestIgnoredRepliesCannotChangeOutput(t *testing.T) {
	for _, f := range []protocol.Frame{
		{Address: 5, Function: 0x31},
		{Address: 6, Function: 0x28},
		{Address: 5, Function: 0x0D},
		{Address: 0xFF, Function: 0x28, Params: []byte{0, 1, 0}},
		{Address: 1, Function: 0x21, Params: []byte{0, 1, 0}},
	} {
		c := NewController()
		before := c.GetState()
		source := c.applyResponseLocked(f)
		after := c.GetState()
		if source != 0 || after.Special.Status != before.Special.Status || after.Legacy[0] != before.Legacy[0] {
			t.Errorf("无对应请求的应答改变了界面状态: %+v", f)
		}
	}
}

func TestStopFailureSurvivesOtherReplyAndCanRetry(t *testing.T) {
	c, device := localController(t)
	c.mu.Lock()
	session := c.active
	c.addActiveOutputLocked(5, 4, 30)
	c.addActiveOutputLocked(6, 2, 60)
	c.mu.Unlock()
	for _, source := range []int{5, 6} {
		if err := c.StopSpecial(source); err != nil {
			t.Fatal(err)
		}
		readDeviceFrame(t, device)
	}
	c.onFrame(session, protocol.Frame{Address: 5, Function: 0x0D, Ack: 3})
	c.onFrame(session, protocol.Frame{Address: 6, Function: 0x0D})
	s := c.GetState().Special
	if s.Tone != "error" || !strings.Contains(s.Status, "Signal05 关闭失败") ||
		!slices.Equal(s.Unconfirmed, []int{5}) || len(s.ActiveOutputs) != 1 || s.ActiveSource != 5 {
		t.Fatalf("另一通道成功覆盖了失败状态: %+v", s)
	}
	if err := c.StopSpecial(5); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	c.checkReplyTimeouts(session, time.Now().Add(replyTimeout+time.Second))
	s = c.GetState().Special
	if len(s.PendingStops) != 0 || !strings.Contains(s.Status, "关闭应答超时") || s.ActiveSource != 5 {
		t.Fatalf("关闭应答超时后不应显示已关闭: %+v", s)
	}
	if err := c.StopSpecial(5); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	c.onFrame(session, protocol.Frame{Address: 5, Function: 0x0D})
	s = c.GetState().Special
	if s.ActiveSource != 0 || len(s.Unconfirmed)+len(s.PendingStops) != 0 || s.Tone != "neutral" {
		t.Fatalf("重试应答成功后仍有残留状态: %+v", s)
	}
}

func TestManualAndTimedCloseShareOnePendingStop(t *testing.T) {
	c, device := localController(t)
	c.mu.Lock()
	session := c.active
	c.addActiveOutputLocked(6, 2, 1)
	c.startOutputTimerLocked(6, 1)
	c.mu.Unlock()
	if err := c.StopSpecial(6); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	deadline := time.Now().Add(3 * time.Second)
	for {
		c.mu.RLock()
		fired := c.outputTimers[6] == nil
		c.mu.RUnlock()
		if fired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("未执行定时任务")
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.onFrame(session, protocol.Frame{Address: 6, Function: 0x0D})
	if strings.Count(c.logText(), "关闭Signal06输出") != 1 || c.GetState().Special.ActiveSource != 0 {
		t.Fatal(c.logText())
	}
}

func TestStopBeforeStartAckAndDisconnect(t *testing.T) {
	c, device := localController(t)
	c.mu.Lock()
	session := c.active
	c.pendingSpecialStarts = []pendingSpecialStart{{source: 5, mode: 0x31, pa: 4, durationSeconds: 30}}
	c.mu.Unlock()
	if err := c.StopSpecial(5); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	c.onFrame(session, protocol.Frame{Address: 5, Function: 0x0D})
	c.onFrame(session, protocol.Frame{Address: 5, Function: 0x31})
	if s := c.GetState().Special; len(s.ActiveOutputs)+len(s.PendingStarts)+len(s.PendingStops) > 0 {
		t.Fatal("迟到的启动应答恢复了已经关闭的状态")
	}
	c.mu.Lock()
	c.startOutputTimerLocked(6, 60)
	c.mu.Unlock()
	if err := c.StopSpecial(6); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	c.Disconnect()
	c.onFrame(session, protocol.Frame{Address: 6, Function: 0x0D, Ack: 3})
	s := c.GetState().Special
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.outputTimers)+len(s.PendingStops)+len(s.Unconfirmed) != 0 || s.Tone != "neutral" {
		t.Fatalf("断线后残留旧会话的定时器或关闭状态: %+v", s)
	}
}

func TestFrequencyLogUsesCommandContext(t *testing.T) {
	c, device := localController(t)
	var entries []LegacyFrequencyInput
	for _, card := range c.GetState().Legacy {
		entries = append(entries, LegacyFrequencyInput{card.Address, card.StartMHz, card.StopMHz})
	}
	if err := c.BatchLegacyFrequency(entries); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	writeDeviceFrame(t, device, 0xFF, 0x28, []byte{0, 1, 0, 2, 0, 3, 0, 4, 0})
	waitForState(t, c, func(s Snapshot) bool { return s.Legacy[3].FrequencyResult == "success" })
	log := c.logText()
	if strings.Contains(log, "梳状谱") || strings.Count(log, "噪声调频频段设置") != 2 {
		t.Fatal(log)
	}
	if err := c.LegacyFrequencyQuery(4); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	writeDeviceFrame(t, device, 4, 0x28, []byte{0, 22, 160, 22, 176})
	waitForState(t, c, func(s Snapshot) bool { return s.Legacy[3].FrequencyQueryRevision == 1 })
	if strings.Count(c.logText(), "噪声调频频段查询") != 2 {
		t.Fatal(c.logText())
	}
	for _, source := range []byte{5, 6} {
		if got := protocol.FunctionName(source, 0x28, false); got != "梳状谱" {
			t.Fatal(got)
		}
	}
}

func TestSignal05HostTimingAndFrequencyConversion(t *testing.T) {
	c, device := localController(t)
	for _, mode := range []int{0x31, 0x32, 0x33, 0x28} {
		req := SpecialRequest{Source: 5, Mode: mode, CenterMHz: 7000, FrequenciesText: "7000", BandwidthsText: "8", DurationSeconds: 60}
		if err := c.StartSpecial(req); err != nil {
			t.Fatal(err)
		}
		frame := readDeviceFrame(t, device)
		durationIndex, frequencyIndex := 0, 1
		if mode == 0x28 {
			durationIndex, frequencyIndex = 1, 3
		}
		if frame.Address != 5 || int(frame.Function) != mode || frame.Params[durationIndex] != 0 ||
			int(frame.Params[frequencyIndex])<<8|int(frame.Params[frequencyIndex+1]) != 2000 {
			t.Fatalf("Signal05 实际下发频率或倒计时错误: %s", frame.Hex())
		}
		writeDeviceFrame(t, device, 5, mode, nil)
		readDeviceFrame(t, device)
	}
}

func TestCombSpanRejectedBeforeSending(t *testing.T) {
	c, device := localController(t)
	const want = "梳状谱总跨度不能超过 40 MHz，当前为 50 MHz"
	for _, req := range []SpecialRequest{
		{Mode: 0x28, FrequenciesText: "1500 1520 1530 1540", BandwidthsText: "2 2 2 2", DurationSeconds: 60},
		{Mode: 0x28, Source: 5, FrequenciesText: "6540,6500", BandwidthsText: "2,2", DurationSeconds: 60},
		{Mode: 0x28, Source: 6, FrequenciesText: "1500,1540", Bandwidth: 2, DurationSeconds: 60},
	} {
		if preview := c.PreviewSpecial(req); preview.Error != want {
			t.Errorf("预览未提示超限：%+v", preview)
		}
		if err := c.StartSpecial(req); err == nil || err.Error() != want {
			t.Errorf("应拒绝超限的梳状谱：%v", err)
		}
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
}

func TestRemovedCombBandwidthsRejectedBeforeSending(t *testing.T) {
	c, device := localController(t)
	for _, code := range []int{4, 6, 12} {
		width := strconv.Itoa(code)
		for _, req := range []SpecialRequest{
			{Source: 5, FrequenciesText: "6500", BandwidthsText: width},
			{Source: 6, FrequenciesText: "1500", BandwidthsText: width},
			{Source: 5, FrequenciesText: "6500,6520", BandwidthsText: "2，" + width},
			{Source: 6, FrequenciesText: "1500,1520", BandwidthsText: width + ";2", Bandwidth: 2},
			{Source: 6, FrequenciesText: "1500", Bandwidth: code},
			{FrequenciesText: "1500,1520", Bandwidth: code},
		} {
			req.Mode, req.DurationSeconds = 0x28, 60
			preview := c.PreviewSpecial(req)
			if !strings.Contains(preview.Error, "重新选择") || strings.Contains(preview.Error, "只能设置一个频点") {
				t.Errorf("已移除的档位应提示重选：%+v，预览为 %q", req, preview.Error)
			}
			if err := c.StartSpecial(req); err == nil || err.Error() != preview.Error {
				t.Errorf("预览和启动应一致拒绝已移除的档位：%+v，错误为 %v", req, err)
			}
		}
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
}

func TestCombSinglePointHasNoSpanLimit(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  SpecialRequest
		code byte
	}{
		{"Signal05 20 MHz", SpecialRequest{Source: 5, FrequenciesText: "6500", BandwidthsText: "8"}, 8},
		{"Signal05 40 MHz", SpecialRequest{Source: 5, FrequenciesText: "6500", BandwidthsText: "16"}, 16},
		{"Signal06 40 MHz", SpecialRequest{Source: 6, FrequenciesText: "1500", BandwidthsText: "16"}, 16},
		{"Signal06 legacy 20 MHz", SpecialRequest{Source: 6, FrequenciesText: "1500", Bandwidth: 8}, 8},
		{"Signal06 legacy 40 MHz", SpecialRequest{Source: 6, FrequenciesText: "1500", Bandwidth: 16}, 16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, device := localController(t)
			req := tc.req
			req.Mode, req.DurationSeconds = 0x28, 60
			multi := req
			multi.FrequenciesText += "," + req.FrequenciesText
			if req.BandwidthsText != "" {
				multi.BandwidthsText += ",2"
			}
			preview := c.PreviewSpecial(multi)
			if !strings.Contains(preview.Error, "只能设置一个频点") {
				t.Fatalf("多点预览未提示带宽限制：%+v", preview)
			}
			if err := c.StartSpecial(multi); err == nil || err.Error() != preview.Error {
				t.Fatalf("多点启动应拒绝该档位：%v", err)
			}
			expectOutputQuiet(t, device, 30*time.Millisecond)
			if preview := c.PreviewSpecial(req); preview.Error != "" {
				t.Fatalf("单点预览误报：%+v", preview)
			}
			if err := c.StartSpecial(req); err != nil {
				t.Fatal(err)
			}
			if req.Source == 6 {
				expectSignal6Attenuation(t, device, 10)
			}
			got := readDeviceFrame(t, device)
			if int(got.Address) != req.Source || got.Function != 0x28 || !slices.Equal(got.Params, []byte{1, 0, 1, 0x05, 0xDC, tc.code}) {
				t.Fatalf("单点协议编码错误：%s", got.Hex())
			}
		})
	}
}

func TestSignal06UsesEachCombBandwidth(t *testing.T) {
	c, device := localController(t)
	req := SpecialRequest{Mode: 0x28, FrequenciesText: "4100,4120", BandwidthsText: "1, 2", Bandwidth: 8, DurationSeconds: 60}
	if preview := c.PreviewSpecial(req); preview.Error != "" || !preview.IndependentBandwidth {
		t.Fatalf("Signal06 未启用逐点带宽：%+v", preview)
	}
	for _, bad := range []string{"8, 1", "2, 16", "1", "8, 8", "16,16"} {
		req.BandwidthsText = bad
		if err := c.StartSpecial(req); err == nil {
			t.Fatalf("不应发送无效的带宽列表 %q", bad)
		}
	}
	for _, tc := range []struct{ widths, params string }{
		{"1, 2", "01 00 02 10 04 01 10 18 02"},
		{"2, 1", "01 00 02 10 04 02 10 18 01"},
		{"2, 2", "01 00 02 10 04 02 10 18 02"},
	} {
		req.BandwidthsText = tc.widths
		if err := c.StartSpecial(req); err != nil {
			t.Fatal(err)
		}
		expectSignal6Attenuation(t, device, 1)
		got := readDeviceFrame(t, device)
		if got.Address != 6 || got.Function != 0x28 || protocol.Hex(got.Params) != tc.params {
			t.Fatalf("Signal06 各频点带宽不一致：%s", got.Hex())
		}
	}
}

func TestNarrowAcknowledgementOnlyOnce(t *testing.T) {
	c, device := localController(t)
	if err := c.Narrowband([]NarrowInput{{Address: 1, Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	frame := readDeviceFrame(t, device)
	c.mu.RLock()
	session := c.active
	c.mu.RUnlock()
	c.onFrame(session, frame)
	c.onFrame(session, protocol.Frame{Address: 1, Function: 0x2C})
	if c.GetState().Narrow[0].Status == "打开" {
		t.Error("回显或错误地址不应确认窄带状态")
	}
	if err := c.Narrowband([]NarrowInput{{Address: 2, Enabled: true}}); err == nil {
		t.Fatal("等待应答期间不能覆盖上次请求")
	}
	c.onFrame(session, protocol.Frame{Address: 0xFF, Function: 0x2C})
	state := c.GetState().Narrow[0]
	if state.Status != "打开" {
		t.Fatal(state)
	}
	c.onFrame(session, protocol.Frame{Address: 0xFF, Function: 0x2C, Ack: 3})
	if c.GetState().Narrow[0] != state {
		t.Fatal("已经确认的窄带状态被重复回包覆盖")
	}
	c.Disconnect()
	if !strings.Contains(c.GetState().Narrow[0].Status, "未知") {
		t.Fatal("断开后保留了窄带状态")
	}
}

func TestConfirmedStopsInCurrentSession(t *testing.T) {
	c, device := localController(t)
	if err := c.SetOutputNarrowband([]int{1, 2}, 60); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	confirmNarrowOutput(t, c, device)
	if err := c.StopOutputNarrowband(); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	if len(c.GetState().RecentStops) != 0 {
		t.Fatal("发送关闭请求时不能提前报告已关闭")
	}
	confirmNarrowOutput(t, c, device)
	stopped := c.GetState()
	if !slices.Equal(stopped.RecentStops, []string{"PA1", "PA2"}) {
		t.Fatal(stopped.RecentStops)
	}
	stopped.RecentStops[0] = "mutated"
	if err := c.LegacyEnable(3, false); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	writeDeviceFrame(t, device, 3, 0x21, []byte{0, 3, 0})
	s := waitForState(t, c, func(s Snapshot) bool { return s.Legacy[2].EnableConfirmed })
	if !slices.Equal(s.RecentStops, []string{"PA1", "PA2", "Signal03"}) || s.Legacy[2].Status != "已关闭" {
		t.Fatalf("缺少分批确认的关闭结果：%v, %s", s.RecentStops, s.Legacy[2].Status)
	}
	if err := c.StartNoiseFM([]int{3}, 10); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	if len(c.GetState().RecentStops) != 0 {
		t.Fatal("新一轮输出不应保留上次的关闭结果")
	}
	writeDeviceFrame(t, device, 3, 0x21, []byte{0, 3, 0})
	waitForState(t, c, func(s Snapshot) bool { return s.Legacy[2].AutoStopAt != "" })
	if err := c.StartNoiseFM([]int{3}, 60); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	c.mu.RLock()
	session := c.active
	c.mu.RUnlock()
	c.checkReplyTimeouts(session, time.Now().Add(replyTimeout+time.Second))
	s = c.GetState()
	if s.Legacy[2].AutoStopAt != "" || !strings.Contains(s.Legacy[2].EnableError, "未定时") || len(s.RecentStops) != 0 {
		t.Fatalf("重启超时不能沿用旧倒计时或显示已关闭：%+v", s.Legacy[2])
	}
	if err := c.StopSpecial(6); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	writeDeviceFrame(t, device, 6, 0x0D, nil)
	waitForState(t, c, func(s Snapshot) bool { return slices.Equal(s.RecentStops, []string{"Signal06"}) })
	c.Disconnect()
	if len(c.GetState().RecentStops) != 0 {
		t.Fatal("断开后不能沿用旧会话的关闭结果")
	}
}
