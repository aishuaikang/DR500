package main

import (
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"

	"dr500/protocol"
)

func checkLogFields(t *testing.T, c *Controller, id uint64, frame protocol.Frame, tx, query bool) {
	t.Helper()
	before := c.GetState()
	got, err := c.ExplainLogFrame(id)
	if err != nil || !slices.Equal(got, protocol.LogFields(frame, tx, query)) {
		t.Fatalf("日志 %d 解析与原始上下文不符：%v，%v", id, got, err)
	}
	if !reflect.DeepEqual(before, c.GetState()) {
		t.Fatalf("查看日志 %d 改变了控制器状态", id)
	}
}

func checkLogFieldError(t *testing.T, c *Controller, id uint64, reason string) {
	t.Helper()
	before := c.GetState()
	got, err := c.ExplainLogFrame(id)
	if len(got) != 0 || err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("日志 %d 应提示 %q，实际为 %v，%v", id, reason, got, err)
	}
	if !reflect.DeepEqual(before, c.GetState()) {
		t.Fatalf("解析日志 %d 失败后改变了控制器状态", id)
	}
}

func TestExplainLogFrameRetainedIDs(t *testing.T) {
	c := NewController()
	frame, err := protocol.DecodeFrame(protocol.HeartbeatFrame())
	if err != nil {
		t.Fatal(err)
	}
	add := func(level string) uint64 {
		c.logHeartbeatLocked(level, "测试记录\n    "+frame.Hex())
		return c.state.LogRevision
	}
	const missing = "已清空或已移出"
	checkLogFieldError(t, c, 0, missing)
	first := add("TX")
	second := add("RX")
	for i := 2; i < maxLogEntries; i++ {
		c.logLocked("INFO", "普通记录")
	}
	checkLogFields(t, c, first, frame, true, false)
	last := add("TX")
	checkLogFieldError(t, c, first, missing)
	checkLogFields(t, c, second, frame, false, false)
	checkLogFields(t, c, last, frame, true, false)
	checkLogFieldError(t, c, last+1, missing)

	c.ClearLog()
	cleared := c.state.LogRevision
	checkLogFieldError(t, c, last, missing)
	next := add("RX")
	if cleared != last+1 || next != cleared+1 {
		t.Fatalf("清空前后的日志编号未继续递增：%d、%d、%d", last, cleared, next)
	}
	checkLogFieldError(t, c, first, missing)
	checkLogFieldError(t, c, last, missing)
	checkLogFieldError(t, c, cleared, missing)
	checkLogFields(t, c, next, frame, false, false)
}

func TestExplainLogFrameInvalidRecord(t *testing.T) {
	c := NewController()
	damaged := protocol.HeartbeatFrame()
	damaged[len(damaged)-2] ^= 1
	for _, tc := range []struct{ message, reason string }{
		{"连接已断开", "没有报文"},
		{"异常\n    7E GG", "无效的十六进制"},
		{"异常\n    7E 15", "长度不足"},
		{"异常\n    " + protocol.Hex(damaged), "校验错误"},
	} {
		c.logLocked("WARN", tc.message)
		checkLogFieldError(t, c, c.state.LogRevision, tc.reason)
	}
}

func TestExplainLogFrameVersionEcho(t *testing.T) {
	c := NewController()
	c.active = &connectionSession{}
	c.state.Connection.VersionPending = true
	receive := func(params []byte) uint64 {
		t.Helper()
		raw, err := protocol.BuildFrame(0, 0x0B, params, 0)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := protocol.DecodeFrame(raw)
		if err != nil {
			t.Fatal(err)
		}
		c.onFrame(c.active, frame)
		return c.GetState().LogRevision
	}
	echoID := receive(nil)
	if s := c.GetState(); !s.Connection.VersionPending || s.Logs[len(s.Logs)-1].Level != "WARN" {
		t.Fatal("请求回显应保留待查询状态并产生警告")
	}
	replyID := receive([]byte{3, 1})
	before := c.GetState()
	echo, err := c.ExplainLogFrame(echoID)
	if err != nil || !strings.Contains(echo[4].Value, "回显") {
		t.Fatalf("应识别版本查询回显：%v，%v", echo, err)
	}
	reply, err := c.ExplainLogFrame(replyID)
	if err != nil || reply[4].Value != "成功" {
		t.Fatalf("应保留版本查询成功应答：%v，%v", reply, err)
	}
	if !reflect.DeepEqual(before, c.GetState()) {
		t.Fatal("查看回显不应影响控制器状态")
	}
}

func TestStatusEchoLogMatchesExplanation(t *testing.T) {
	c := NewController()
	c.active = &connectionSession{}
	raw, err := protocol.BuildFrame(1, 0x13, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := protocol.DecodeFrame(raw)
	if err != nil {
		t.Fatal(err)
	}
	c.onFrame(c.active, frame)
	state := c.GetState()
	entry := state.Logs[len(state.Logs)-1]
	fields, err := c.ExplainLogFrame(state.LogRevision)
	if err != nil || len(fields) < 5 || fields[4].Value != protocol.LogEchoText ||
		entry.Level != "WARN" || !strings.Contains(entry.Message, fields[4].Value) ||
		strings.Contains(entry.Message, "成功") || !strings.HasSuffix(entry.Message, frame.Hex()) {
		t.Fatalf("回显的正文和字段应一致，原始字节不变：%+v，%v，%v", entry, fields, err)
	}
}

func TestExplainLogFrameKeepsQueryContext(t *testing.T) {
	c := NewController()
	local, peer := net.Pipe()
	defer local.Close()
	defer peer.Close()
	c.active = &connectionSession{conn: local}
	c.state.Connection.Phase = "connected"

	// 只在内存管道中捕获发送记录，收到应答后控制器会移除待查询项。
	done := make(chan error, 1)
	go func() { done <- c.LegacyFrequencyQuery(4) }()
	request := readDeviceFrame(t, peer)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	txID := c.GetState().LogRevision
	raw, err := protocol.BuildFrame(4, 0x28, []byte{0, 22, 160, 22, 176}, 0)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := protocol.DecodeFrame(raw)
	if err != nil {
		t.Fatal(err)
	}
	c.onFrame(c.active, reply)
	rxID := c.GetState().LogRevision
	if _, ok := c.pendingFrequency[4]; ok {
		t.Fatal("应答后仍有待查询项")
	}
	checkLogFields(t, c, txID, request, true, true)
	checkLogFields(t, c, rxID, reply, false, true)

	// 相同字节在没有待查询项时收到，不能继承旧记录的标志或被后来的查询改变。
	c.onFrame(c.active, reply)
	otherID := c.GetState().LogRevision
	c.pendingFrequency[4] = pendingFrequency{address: 4, query: true}
	checkLogFields(t, c, otherID, reply, false, false)
	checkLogFields(t, c, rxID, reply, false, true)
}
