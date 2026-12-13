package main

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"dr500/protocol"
)

func expectNarrowOutput(t *testing.T, device net.Conn, params string) {
	t.Helper()
	frame := readDeviceFrame(t, device)
	if frame.Address != 0xFF || frame.Function != 0x2C || frame.Ack != 0 || protocol.Hex(frame.Params) != params {
		t.Fatalf("期望窄带控制参数 %s，实际 %s", params, frame.Hex())
	}
}

func confirmNarrowOutput(t *testing.T, c *Controller, device net.Conn) []NarrowState {
	t.Helper()
	// The loopback peer may read the write before the controller marks it pending.
	// Wait for this request so the previous confirmation cannot satisfy the check.
	waitForState(t, c, func(s Snapshot) bool {
		return s.Narrow[0].Pending || s.Narrow[1].Pending
	})
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	return waitForState(t, c, func(s Snapshot) bool {
		return !s.Narrow[0].Pending && !s.Narrow[1].Pending
	}).Narrow
}

func expectOutputQuiet(t *testing.T, device net.Conn, duration time.Duration) {
	t.Helper()
	if err := device.SetReadDeadline(time.Now().Add(duration)); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if n, err := device.Read(b[:]); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("不应发出额外命令，读取 %d 字节 % X，错误 %v", n, b[:n], err)
	}
}

func TestOutputNarrowbandSelectionAndValidation(t *testing.T) {
	c, device := localController(t)
	for _, addresses := range [][]int{{0}, {1, 3}, {2, 2}} {
		if err := c.SetOutputNarrowband(addresses, 60); err == nil {
			t.Fatalf("未拒绝无效的窄带设置 %+v", addresses)
		}
	}
	if err := c.SetOutputNarrowband(nil, 60); err != nil {
		t.Fatal(err)
	}
	if err := c.StopOutputNarrowband(); err != nil {
		t.Fatal(err)
	}
	expectOutputQuiet(t, device, 50*time.Millisecond)

	if err := c.SetOutputNarrowband([]int{1}, 120); err != nil {
		t.Fatal(err)
	}
	expectNarrowOutput(t, device, "01 01 01 01")
	if ch := confirmNarrowOutput(t, c, device)[0]; !ch.Enabled || !ch.Confirmed || ch.AutoStopAt == "" {
		t.Fatalf("未启动 PA1 定时：%+v", ch)
	}
	if err := c.SetOutputNarrowband([]int{2}, 10); err != nil {
		t.Fatal(err)
	}
	expectNarrowOutput(t, device, "01 02 01 00 02 01")
	ch := confirmNarrowOutput(t, c, device)
	if ch[0].Enabled || !ch[1].Enabled || ch[0].AutoStopAt != "" || ch[1].AutoStopAt == "" {
		t.Fatalf("切换后应只有 PA2 打开且定时：%+v", ch)
	}
	if err := c.SetOutputNarrowband(nil, 60); err != nil {
		t.Fatal(err)
	}
	expectNarrowOutput(t, device, "01 01 02 00")
	if ch := confirmNarrowOutput(t, c, device)[1]; ch.Enabled || !ch.Confirmed || ch.AutoStopAt != "" {
		t.Fatalf("取消选择后应关闭原通道：%+v", ch)
	}
}

func TestRollbackStartupNarrowband(t *testing.T) {
	c, device := localController(t)
	if err := c.BeginOutputStartup(); err != nil {
		t.Fatal(err)
	}
	if err := c.SetOutputNarrowband([]int{1, 2}, 60); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	channels := confirmNarrowOutput(t, c, device)
	deadline := channels[0].AutoStopAt
	if deadline == "" || channels[1].AutoStopAt != deadline {
		t.Fatal("同一批窄带必须共用关闭时刻")
	}
	for _, stale := range []string{"", "旧任务的定时"} {
		if sent, err := c.RollbackStartupNarrowband(stale); err != nil || sent {
			t.Fatalf("不应回退其他任务：%v %v", sent, err)
		}
	}
	if sent, err := c.RollbackStartupNarrowband(deadline); err != nil || !sent {
		t.Fatalf("未回退已确认的窄带：%v %v", sent, err)
	}
	expectNarrowOutput(t, device, "01 02 01 00 02 00")
	s := c.GetState()
	if !s.Narrow[0].Closing || !s.Narrow[1].Closing || !s.OutputLocked || c.approveExit() {
		t.Fatal("等待回退应答期间不可退出")
	}
	if last := s.Logs[len(s.Logs)-1]; last.Level != "TX" || !strings.Contains(last.Message, "组合启动失败，自动关闭窄带") {
		t.Fatalf("未在发送日志中注明回退原因：%+v", last)
	}
	if sent, err := c.RollbackStartupNarrowband(deadline); err != nil || sent {
		t.Fatalf("重复回退：%v %v", sent, err)
	}
	confirmNarrowOutput(t, c, device)
	c.EndOutputStartup()
	if c.GetState().OutputLocked {
		t.Fatal("回退已确认但仍处于锁定状态")
	}
	expectOutputQuiet(t, device, 50*time.Millisecond)
}

func TestRollbackStartupNarrowbandFailureAllowsRetry(t *testing.T) {
	c, device := localController(t)
	if err := c.BeginOutputStartup(); err != nil {
		t.Fatal(err)
	}
	if err := c.SetOutputNarrowband([]int{2}, 60); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	deadline := confirmNarrowOutput(t, c, device)[1].AutoStopAt
	if sent, err := c.RollbackStartupNarrowband(deadline); err != nil || !sent {
		t.Fatalf("未发出回退：%v %v", sent, err)
	}
	expectNarrowOutput(t, device, "01 01 02 00")
	c.mu.RLock()
	session := c.active
	c.mu.RUnlock()
	c.onFrame(session, protocol.Frame{Address: 0xFF, Function: 0x2C, Ack: 4})
	c.EndOutputStartup()
	if s := c.GetState(); !s.OutputLocked || !s.Narrow[1].Enabled || s.Narrow[1].Closing || s.Narrow[1].Confirmed || c.approveExit() {
		t.Fatalf("关闭失败后必须保留重试目标：%+v", s.Narrow)
	}
	if err := c.StopOutputNarrowband(); err != nil {
		t.Fatal(err)
	}
	expectNarrowOutput(t, device, "01 01 02 00")
	confirmNarrowOutput(t, c, device)
	if c.GetState().OutputLocked {
		t.Fatal("重试关闭成功后未解除锁定")
	}
}

func TestRollbackCannotStopLaterStartup(t *testing.T) {
	c, device := localController(t)
	start := func(seconds int) string {
		t.Helper()
		if err := c.BeginOutputStartup(); err != nil {
			t.Fatal(err)
		}
		if err := c.SetOutputNarrowband([]int{1}, seconds); err != nil {
			t.Fatal(err)
		}
		readDeviceFrame(t, device)
		return confirmNarrowOutput(t, c, device)[0].AutoStopAt
	}
	first := start(60)
	c.EndOutputStartup()
	if sent, err := c.RollbackStartupNarrowband(first); err != nil || sent {
		t.Fatal("启动已结束，不再接受回退请求")
	}
	if err := c.StopOutputNarrowband(); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	confirmNarrowOutput(t, c, device)
	second := start(120)
	if sent, err := c.RollbackStartupNarrowband(first); err != nil || sent || c.GetState().Narrow[0].AutoStopAt != second {
		t.Fatal("旧回退请求影响了下一次启动")
	}
	c.EndOutputStartup()
	expectOutputQuiet(t, device, 50*time.Millisecond)
}

func TestOutputNarrowbandTimerStartsOnConfirmation(t *testing.T) {
	t.Parallel()
	c, device := localController(t)
	if err := c.SetOutputNarrowband([]int{2}, 10); err != nil {
		t.Fatal(err)
	}
	expectNarrowOutput(t, device, "01 01 02 01")
	if ch := c.GetState().Narrow[1]; !ch.Pending || ch.AutoStopAt != "" {
		t.Fatalf("收到开启应答前不应计时：%+v", ch)
	}
	expectOutputQuiet(t, device, 200*time.Millisecond)
	ackAt := time.Now()
	ch := confirmNarrowOutput(t, c, device)
	if !ch[1].Enabled || !ch[1].Confirmed || ch[1].AutoStopAt == "" || ch[0].AutoStopAt != "" {
		t.Fatalf("只有已确认开启的 PA2 应计时：%+v", ch)
	}
	if err := c.Narrowband([]NarrowInput{{Address: 1, Enabled: true}}); err == nil {
		t.Fatal("PA2 定时期间，不应允许旧入口单独操作 PA1")
	}
	if after := c.GetState().Narrow; after[0] != ch[0] || after[1] != ch[1] {
		t.Fatalf("旧入口影响了已确认的定时：%+v", after)
	}
	expectOutputQuiet(t, device, 9*time.Second)
	expectNarrowOutput(t, device, "01 01 02 00")
	if elapsed := time.Since(ackAt); elapsed < 10*time.Second-50*time.Millisecond {
		t.Fatalf("收到开启应答仅 %v 就关闭", elapsed)
	}
	if ch := confirmNarrowOutput(t, c, device)[1]; ch.Enabled || !ch.Confirmed || ch.AutoStopAt != "" {
		t.Fatalf("到期确认后仍显示已开启或保留定时：%+v", ch)
	}
}

func TestOutputNarrowbandStopDuringStartup(t *testing.T) {
	c, device := localController(t)
	if err := c.SetOutputNarrowband([]int{1, 2}, 60); err != nil {
		t.Fatal(err)
	}
	expectNarrowOutput(t, device, "01 02 01 01 02 01")
	if err := c.StopOutputNarrowband(); err != nil {
		t.Fatal(err)
	}
	// 0x2C 应答不携带通道或开关值，不能让两个命令同时等待应答。
	writeDeviceFrame(t, device, 1, 0x2C, nil)
	writeDeviceFrame(t, device, 0xFF, 0x2C, []byte{1, 2, 1, 1, 2, 1})
	expectOutputQuiet(t, device, 75*time.Millisecond)
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	expectNarrowOutput(t, device, "01 02 01 00 02 00")
	for _, ch := range confirmNarrowOutput(t, c, device) {
		if ch.Enabled || !ch.Confirmed || ch.AutoStopAt != "" {
			t.Fatalf("等待开启应答时停止未生效：%+v", ch)
		}
	}
	expectOutputQuiet(t, device, 50*time.Millisecond)
}

func TestOutputNarrowbandStopOnStartupTimeout(t *testing.T) {
	c, device := localController(t)
	if err := c.SetOutputNarrowband([]int{1}, 60); err != nil {
		t.Fatal(err)
	}
	expectNarrowOutput(t, device, "01 01 01 01")
	if err := c.StopOutputNarrowband(); err != nil {
		t.Fatal(err)
	}
	c.mu.RLock()
	session := c.active
	c.mu.RUnlock()
	c.checkReplyTimeouts(session, time.Now().Add(replyTimeout+time.Second))
	expectNarrowOutput(t, device, "01 01 01 00")
	if ch := confirmNarrowOutput(t, c, device)[0]; ch.Enabled || !ch.Confirmed || ch.AutoStopAt != "" {
		t.Fatalf("开启应答超时后遗失了用户的关闭请求：%+v", ch)
	}
}

func TestOutputNarrowbandCancelOldTimer(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		name := "手动关闭"
		if restart {
			name = "重启为更长时间"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, device := localController(t)
			if err := c.SetOutputNarrowband([]int{1}, 10); err != nil {
				t.Fatal(err)
			}
			expectNarrowOutput(t, device, "01 01 01 01")
			if ch := confirmNarrowOutput(t, c, device)[0]; ch.AutoStopAt == "" {
				t.Fatalf("无初始定时：%+v", ch)
			}
			if restart {
				if err := c.SetOutputNarrowband([]int{1}, 60); err != nil {
					t.Fatal(err)
				}
				expectNarrowOutput(t, device, "01 01 01 01")
			} else {
				if err := c.StopOutputNarrowband(); err != nil {
					t.Fatal(err)
				}
				expectNarrowOutput(t, device, "01 01 01 00")
			}
			if ch := confirmNarrowOutput(t, c, device)[0]; ch.Enabled != restart || !ch.Confirmed || (ch.AutoStopAt != "") != restart {
				t.Fatalf("窄带状态或定时未更新：%+v", ch)
			}
			expectOutputQuiet(t, device, 10*time.Second+150*time.Millisecond)
		})
	}
}

func TestOutputNarrowbandFailureAndDisconnect(t *testing.T) {
	c, device := localController(t)
	if err := c.SetOutputNarrowband([]int{1}, 60); err != nil {
		t.Fatal(err)
	}
	expectNarrowOutput(t, device, "01 01 01 01")
	c.mu.RLock()
	session := c.active
	c.mu.RUnlock()
	c.onFrame(session, protocol.Frame{Address: 0xFF, Function: 0x2C, Ack: 4})
	if ch := c.GetState().Narrow[0]; ch.Confirmed || ch.Pending || ch.AutoStopAt != "" {
		t.Fatalf("开启失败后不应计时：%+v", ch)
	}
	if err := c.SetOutputNarrowband([]int{1}, 60); err != nil {
		t.Fatal(err)
	}
	expectNarrowOutput(t, device, "01 01 01 01")
	if ch := confirmNarrowOutput(t, c, device)[0]; ch.AutoStopAt == "" {
		t.Fatalf("重新开启后未计时：%+v", ch)
	}
	c.Disconnect()
	if ch := c.GetState().Narrow[0]; ch.Enabled || ch.Confirmed || ch.Pending || ch.AutoStopAt != "" {
		t.Fatalf("断线后残留旧窄带状态：%+v", ch)
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.narrowTimer != nil || c.narrowStopRequested || len(c.lastNarrowCommand) != 0 {
		t.Fatal("断线后未清除旧会话的窄带定时或待处理命令")
	}
}
