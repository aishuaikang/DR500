package main

import (
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"dr500/protocol"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestOutputStartupGuardsWindowAppAndConnection(t *testing.T) {
	c, device := localController(t)
	notices := 0
	windows := WindowService{controller: c, notifyExitBlocked: func() {
		notices++
		_ = c.GetState() // Callbacks must not run while holding a controller lock.
	}}
	if err := c.BeginOutputStartup(); err != nil {
		t.Fatal(err)
	}
	if !c.GetState().OutputLocked || c.BeginOutputStartup() == nil || c.DisconnectIfIdle() == nil {
		t.Fatal("启动流程等待应答期间不得退出、重复启动或断开设备")
	}
	event := application.NewWindowEvent()
	windows.onOperationClosing(event)
	if !event.IsCancelled() || windows.shouldQuit() || notices != 2 {
		t.Fatal("主窗口和应用退出都应被阻止并提示")
	}
	if err := c.StartNoiseFM([]int{2, 3}, 60); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	c.EndOutputStartup()
	if !c.GetState().OutputLocked || c.approveExit() {
		t.Fatal("命令已发送，不能在收到开启应答前退出")
	}
	writeDeviceFrame(t, device, 0xFF, 0x21, []byte{0, 2, 0, 3, 0})
	waitForState(t, c, func(s Snapshot) bool { return s.Legacy[1].EnableConfirmed && s.Legacy[2].EnableConfirmed })
	if !c.GetState().OutputLocked || c.DisconnectIfIdle() == nil {
		t.Fatal("已开启时禁止断开设备")
	}
	if err := c.BatchLegacyEnable([]int{2, 3}, false); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	if c.approveExit() || !c.GetState().OutputLocked {
		t.Fatal("仅发送关闭命令不能解除退出保护")
	}
	writeDeviceFrame(t, device, 0xFF, 0x21, []byte{0, 2, 0, 3, 1})
	s := waitForState(t, c, func(s Snapshot) bool { return s.Legacy[2].EnableResult == "error" })
	if !s.OutputLocked || s.Legacy[1].Enabled || c.approveExit() {
		t.Fatal("部分通道关闭失败时不得退出")
	}
	if err := c.BatchLegacyEnable([]int{3}, false); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	writeDeviceFrame(t, device, 3, 0x21, []byte{0, 3, 0})
	waitForState(t, c, func(s Snapshot) bool { return !s.OutputLocked })
	event = application.NewWindowEvent()
	windows.onOperationClosing(event)
	if event.IsCancelled() || !windows.shouldQuit() || notices != 2 {
		t.Fatal("所有关闭应答成功后应允许正常退出")
	}
	if c.BeginOutputStartup() == nil || c.StartNoiseFM([]int{1}, 60) == nil || c.SetOutputNarrowband([]int{1}, 60) == nil {
		t.Fatal("批准退出后不应执行迟到的启动命令")
	}
	expectOutputQuiet(t, device, 50*time.Millisecond)
}

func TestOutputGuardCancelledStartupAndReentrantClose(t *testing.T) {
	c, _ := localController(t)
	if err := c.BeginOutputStartup(); err != nil {
		t.Fatal(err)
	}
	c.EndOutputStartup()
	if c.GetState().OutputLocked {
		t.Fatal("未发出开启命令的启动取消后应解锁")
	}
	c.commandMu.Lock()
	allowed := c.approveExit()
	c.commandMu.Unlock()
	if allowed {
		t.Fatal("写入与状态更新之间不得批准退出")
	}
	if err := c.DisconnectIfIdle(); err != nil || !c.approveExit() {
		t.Fatalf("空闲时应允许断开与退出：%v", err)
	}
	if err := c.Connect("127.0.0.1", 8082); err == nil || !strings.Contains(err.Error(), "退出") {
		t.Fatalf("退出后不能重新连接：%v", err)
	}
}

func TestOutputGuardSpecialTimeoutAndFailure(t *testing.T) {
	c, device := localController(t)
	c.mu.RLock()
	session := c.active
	c.mu.RUnlock()
	start := SpecialRequest{Source: 6, Mode: 0x33, CenterMHz: 4500, DurationSeconds: 60}
	if err := c.StartSpecial(start); err != nil {
		t.Fatal(err)
	}
	expectSignal6Attenuation(t, device, 5)
	readDeviceFrame(t, device)
	if !c.GetState().OutputLocked || c.approveExit() {
		t.Fatal("启动待确认期间不能退出")
	}
	c.onFrame(session, protocol.Frame{Address: 6, Function: 0x33, Ack: 4})
	if c.GetState().OutputLocked {
		t.Fatal("已明确拒绝且没有其他输出时应允许修改设置")
	}
	if err := c.StartSpecial(start); err != nil {
		t.Fatal(err)
	}
	expectSignal6Attenuation(t, device, 5)
	readDeviceFrame(t, device)
	c.checkReplyTimeouts(session, time.Now().Add(replyTimeout+time.Second))
	if s := c.GetState(); !s.OutputLocked || !slices.Equal(s.Special.Unconfirmed, []int{6}) {
		t.Fatal("启动应答超时后应保留未知状态与退出保护")
	}
	for _, ack := range []byte{4, 0} {
		if err := c.StopSpecial(6); err != nil {
			t.Fatal(err)
		}
		readDeviceFrame(t, device)
		if c.approveExit() || !c.GetState().OutputLocked {
			t.Fatal("等待关闭应答时不能退出")
		}
		c.onFrame(session, protocol.Frame{Address: 6, Function: 0x0D, Ack: ack})
		if c.GetState().OutputLocked != (ack != 0) {
			t.Fatalf("关闭应答 %d 后保护状态错误", ack)
		}
	}
}

func TestOutputGuardNarrowQueuedStop(t *testing.T) {
	c, device := localController(t)
	if err := c.SetOutputNarrowband([]int{1}, 60); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	if s := c.GetState(); !s.OutputLocked || s.Narrow[0].Closing {
		t.Fatal("等待开启应答时应锁定，但尚未发起关闭")
	}
	if err := c.StopOutputNarrowband(); err != nil {
		t.Fatal(err)
	}
	if s := c.GetState(); !s.OutputLocked || !s.Narrow[0].Closing || s.Narrow[1].Closing {
		t.Fatal("排队关闭应仅标记本次请求的窄带")
	}
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	expectNarrowOutput(t, device, "01 01 01 00")
	s := waitForState(t, c, func(s Snapshot) bool { return s.Narrow[0].Closing && s.Narrow[0].Status == "等待关闭应答" })
	if !s.OutputLocked || c.approveExit() {
		t.Fatal("关闭期间应保持保护")
	}
	confirmNarrowOutput(t, c, device)
	if s := c.GetState(); s.OutputLocked || s.Narrow[0].Closing {
		t.Fatal("关闭成功后应解锁")
	}
}

func TestOutputGuardReconnectKeepsOnlyUnconfirmedTargets(t *testing.T) {
	t.Parallel()
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accept := func() net.Conn {
		t.Helper()
		if err := listener.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
			t.Fatal(err)
		}
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if frame := readDeviceFrame(t, conn); frame.Function != 0x0A {
			t.Fatalf("只应自动发送心跳，实际为 %s", frame.Hex())
		}
		return conn
	}
	c := NewController()
	defer c.Disconnect()
	if err := c.Connect("127.0.0.1", listener.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	first := accept()
	if err := c.StartNoiseFM([]int{2, 3}, 60); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, first)
	writeDeviceFrame(t, first, 0xFF, 0x21, []byte{0, 2, 0, 3, 0})
	waitForState(t, c, func(s Snapshot) bool { return s.Legacy[2].EnableConfirmed })
	if err := c.BatchLegacyEnable([]int{2, 3}, false); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, first)
	writeDeviceFrame(t, first, 2, 0x21, []byte{0, 2, 0})
	waitForState(t, c, func(s Snapshot) bool { return !s.Legacy[1].Enabled })
	if err := c.StartSpecial(SpecialRequest{Source: 5, Mode: 0x33, CenterMHz: 7000, DurationSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, first)
	if err := c.SetOutputNarrowband([]int{2}, 60); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, first)
	confirmNarrowOutput(t, c, first)
	first.Close()
	s := waitForState(t, c, func(s Snapshot) bool { return s.Connection.Phase == "reconnecting" })
	if !s.OutputLocked || c.approveExit() || c.DisconnectIfIdle() == nil {
		t.Fatal("意外断线不能绕过退出保护")
	}
	next := accept()
	expectOutputQuiet(t, next, 50*time.Millisecond)
	s = c.GetState()
	if !s.OutputLocked || !slices.Equal(s.Special.Unconfirmed, []int{5}) ||
		s.Legacy[1].Enabled || !s.Legacy[2].Enabled || s.Legacy[2].EnableConfirmed || s.Legacy[2].Closing ||
		!s.Narrow[1].Enabled || s.Narrow[1].Confirmed || s.Narrow[1].AutoStopAt != "" {
		t.Fatal("重连后必须仅保留未确认关闭的目标，并清理原定时和待应答状态")
	}
	if err := c.BatchLegacyEnable([]int{3}, false); err != nil {
		t.Fatal(err)
	}
	expectNoiseFrame(t, next, 3, 0x21, "02 03 00")
	writeDeviceFrame(t, next, 3, 0x21, []byte{0, 3, 0})
	if err := c.StopSpecial(5); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, next)
	writeDeviceFrame(t, next, 5, 0x0D, nil)
	if err := c.StopOutputNarrowband(); err != nil {
		t.Fatal(err)
	}
	expectNarrowOutput(t, next, "01 01 02 00")
	confirmNarrowOutput(t, c, next)
	waitForState(t, c, func(s Snapshot) bool { return !s.OutputLocked })
}
