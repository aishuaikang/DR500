package main

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dr500/protocol"
)

func waitForState(t *testing.T, controller *Controller, match func(Snapshot) bool) Snapshot {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		state := controller.GetState()
		if match(state) {
			return state
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("等待设备状态更新超时")
	return Snapshot{}
}

func readDeviceFrame(t *testing.T, conn net.Conn) protocol.Frame {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 6)
	if _, err := io.ReadFull(conn, header); err != nil {
		t.Fatal(err)
	}
	raw := append(header, make([]byte, int(header[5])+2)...)
	if _, err := io.ReadFull(conn, raw[6:]); err != nil {
		t.Fatal(err)
	}
	frame, err := protocol.DecodeFrame(raw)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func writeDeviceFrame(t *testing.T, conn net.Conn, address, function int, params []byte) {
	t.Helper()
	frame, err := protocol.BuildFrame(address, function, params, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(frame); err != nil {
		t.Fatal(err)
	}
}

func TestControllerAgainstDeviceSocket(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			accepted <- conn
		}
	}()

	controller := NewController()
	if err := controller.SetHeartbeat(HeartbeatSettings{Auto: false, IntervalSeconds: 30}); err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := controller.Connect("127.0.0.1", port); err != nil {
		t.Fatal(err)
	}
	var device net.Conn
	select {
	case device = <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("设备连接超时")
	}
	defer device.Close()
	defer controller.Disconnect()
	waitForState(t, controller, func(state Snapshot) bool { return state.Connection.Phase == "connected" })

	heartbeat := readDeviceFrame(t, device)
	if heartbeat.Address != 0 || heartbeat.Function != 0x0A || heartbeat.Ack != 0xFF {
		t.Fatalf("连接后心跳报文错误: %s", heartbeat.Hex())
	}
	writeDeviceFrame(t, device, 0, 0x0A, nil)
	waitForState(t, controller, func(state Snapshot) bool { return state.Connection.DeviceStatus == "● 设备正常" })

	if err := controller.LegacyEnable(1, true); err != nil {
		t.Fatal(err)
	}
	command := readDeviceFrame(t, device)
	if command.Address != 1 || command.Function != 0x21 || protocol.Hex(command.Params) != "02 01 01" {
		t.Fatalf("普通信号开启报文错误: %s", command.Hex())
	}
	writeDeviceFrame(t, device, 1, 0x21, []byte{0, 1, 0})
	waitForState(t, controller, func(state Snapshot) bool {
		return state.Legacy[0].Status == "链路控制：成功" && state.Legacy[0].Tone == "success"
	})

	if err := controller.LegacyFrequencyQuery(1); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Function != 0x28 || protocol.Hex(command.Params) != "00 01 00 00 00 00" {
		t.Fatalf("频段查询报文错误: %s", command.Hex())
	}
	writeDeviceFrame(t, device, 1, 0x28, []byte{0, 1, 0x03, 0x84, 0x03, 0xB6})
	waitForState(t, controller, func(state Snapshot) bool {
		return state.Legacy[0].StartMHz == 900 && state.Legacy[0].StopMHz == 950 &&
			state.Legacy[0].FrequencyQueryRevision == 1 && strings.HasPrefix(state.Legacy[0].Status, "频段查询：")
	})
	if err := controller.BatchLegacyEnable([]int{1, 3}, false); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 0xFF || command.Function != 0x21 || protocol.Hex(command.Params) != "02 01 00 03 00" {
		t.Fatalf("批量链路控制报文错误: %s", command.Hex())
	}
	if err := controller.BatchLegacyFrequency([]LegacyFrequencyInput{{Address: 1, StartMHz: 900, StopMHz: 950}, {Address: 3, StartMHz: 2400, StopMHz: 2440}}); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 0xFF || command.Function != 0x28 || protocol.Hex(command.Params) != "01 01 03 84 03 B6 03 09 60 09 88" {
		t.Fatalf("批量频段设置报文错误: %s", command.Hex())
	}

	if err := controller.Narrowband([]NarrowInput{{Address: 1, Enabled: true}, {Address: 2, Enabled: false}}); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 0xFF || command.Function != 0x2C || protocol.Hex(command.Params) != "01 02 01 01 02 00" {
		t.Fatalf("窄带控制报文错误: %s", command.Hex())
	}
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	waitForState(t, controller, func(state Snapshot) bool {
		return state.Narrow[0].Status == "打开" && state.Narrow[1].Status == "关闭"
	})
	if err := controller.StartSpecial(SpecialRequest{
		Source: 5, Mode: 0x28, FrequenciesText: "6500, 7000", BandwidthsText: "10, 20",
	}); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 5 || command.Function != 0x28 || protocol.Hex(command.Params) != "01 00 02 05 DC 0A 07 D0 14" {
		t.Fatalf("Signal05 多频报文错误: %s", command.Hex())
	}
	if err := controller.StartSpecial(SpecialRequest{
		Source: 6, Mode: 0x28, FrequenciesText: "4100, 4200", Bandwidth: 10,
	}); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 6 || command.Function != 0x28 || protocol.Hex(command.Params) != "01 00 02 10 04 0A 10 68 0A" {
		t.Fatalf("Signal06 多频报文错误: %s", command.Hex())
	}

	request := SpecialRequest{Source: 0, Mode: 0x31, DurationSeconds: 60, CenterMHz: 6500, OffsetKHz: 1000}
	if err := controller.StartSpecial(request); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 5 || command.Function != 0x31 || protocol.Hex(command.Params) != "3C 05 DC 03 E8" {
		t.Fatalf("Signal05 单音报文错误: %s", command.Hex())
	}
	writeDeviceFrame(t, device, 5, 0x31, nil)
	command = readDeviceFrame(t, device)
	if command.Address != 5 || command.Function != 0x13 || len(command.Params) != 0 {
		t.Fatalf("自动功放状态查询报文错误: %s", command.Hex())
	}
	paStatus := make([]byte, 20)
	paStatus[0], paStatus[1], paStatus[3] = 7, 1, 25
	writeDeviceFrame(t, device, 4, 0x13, paStatus)
	waitForState(t, controller, func(state Snapshot) bool {
		return state.Special.ActiveSource == 5 && state.Special.ActivePA == 4 &&
			strings.HasPrefix(state.Special.PAStatus, "Signal05 → 功放4：")
	})

	if err := controller.SetAttenuation(AttenuationRequest{Source: 0, Mode: 0x31, CenterMHz: 6500, DB: 40}); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 5 || command.Function != 0x90 || protocol.Hex(command.Params) != "00 00 9C 40" {
		t.Fatalf("衰减报文错误: %s", command.Hex())
	}

	if err := controller.StopSpecial(0); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 5 || command.Function != 0x0D || protocol.Hex(command.Params) != "01 00" {
		t.Fatalf("关闭输出报文错误: %s", command.Hex())
	}
	writeDeviceFrame(t, device, 5, 0x0D, nil)
	waitForState(t, controller, func(state Snapshot) bool { return state.Special.ActiveSource == 0 && state.Special.LastSource == 0 })

	filename := filepath.Join(t.TempDir(), "通信日志.txt")
	controller.setSavePath(func() (string, error) { return filename, nil })
	if _, err := controller.SaveLog(); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filename)
	if err != nil || !strings.Contains(string(contents), "Signal05") {
		t.Fatalf("日志保存失败: %v", err)
	}
	controller.ClearLog()
	if len(controller.GetState().Logs) != 0 {
		t.Fatal("清空日志后仍有条目")
	}
}

func TestHeartbeatIntervalCanChangeWhileConnected(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	controller := NewController()
	if err := controller.Connect("127.0.0.1", listener.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	device, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	defer controller.Disconnect()
	readDeviceFrame(t, device)
	if err := controller.SetHeartbeat(HeartbeatSettings{Auto: true, IntervalSeconds: 2}); err != nil {
		t.Fatal(err)
	}
	heartbeat := readDeviceFrame(t, device)
	if heartbeat.Function != 0x0A || heartbeat.Ack != 0xFF {
		t.Fatalf("修改间隔后未收到自动心跳: %s", heartbeat.Hex())
	}
}

func TestValidationErrorLeavesStatusMessageUnchanged(t *testing.T) {
	controller := NewController()
	if err := controller.LegacyEnable(0, true); err == nil {
		t.Fatal("无效地址应返回错误")
	}
	state := controller.GetState()
	if state.StatusMessage != "就绪" {
		t.Fatalf("参数错误不应常驻页脚: %q", state.StatusMessage)
	}
	if len(state.Logs) != 1 || state.Logs[0].Level != "ERROR" {
		t.Fatal("参数错误应保留在排查日志中")
	}
}

func TestAutoReconnectAfterDialFailureAndConnectionDrop(t *testing.T) {
	placeholder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := placeholder.Addr().(*net.TCPAddr).Port
	if err := placeholder.Close(); err != nil {
		t.Fatal(err)
	}

	controller := NewController()
	defer controller.Disconnect()
	if err := controller.Connect("127.0.0.1", port); err != nil {
		t.Fatal(err)
	}
	waitForState(t, controller, func(state Snapshot) bool { return state.Connection.Phase == "reconnecting" })
	if err := controller.LegacyEnable(1, true); err == nil || !strings.Contains(err.Error(), "尚未连接设备") {
		t.Fatalf("重连期间不应发送设备命令: %v", err)
	}

	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	firstDevice, err := listener.Accept()
	if err != nil {
		t.Fatalf("首次连接失败后未自动恢复: %v", err)
	}
	if frame := readDeviceFrame(t, firstDevice); frame.Function != 0x0A || frame.Ack != 0xFF {
		t.Fatalf("首次重连未发送心跳: %s", frame.Hex())
	}
	waitForState(t, controller, func(state Snapshot) bool { return state.Connection.Phase == "connected" })
	controller.mu.RLock()
	oldSession := controller.active
	controller.mu.RUnlock()
	if err := firstDevice.Close(); err != nil {
		t.Fatal(err)
	}
	disconnected := waitForState(t, controller, func(state Snapshot) bool { return state.Connection.Phase == "reconnecting" })
	if disconnected.Special.Status != "当前输出：连接已断开，状态未知" || disconnected.Special.ActiveSource != 0 {
		t.Fatalf("断线后输出状态不应保留旧值: %+v", disconnected.Special)
	}

	secondDevice, err := listener.Accept()
	if err != nil {
		t.Fatalf("掉线后未自动重连: %v", err)
	}
	defer secondDevice.Close()
	if frame := readDeviceFrame(t, secondDevice); frame.Function != 0x0A || frame.Ack != 0xFF {
		t.Fatalf("再次连接未发送心跳: %s", frame.Hex())
	}
	reconnected := waitForState(t, controller, func(state Snapshot) bool { return state.Connection.Phase == "connected" })
	if reconnected.Special.Status != "当前输出：状态未知" {
		t.Fatalf("重连后输出状态应为未知: %+v", reconnected.Special)
	}

	raw, err := protocol.BuildFrame(1, 0x21, []byte{0, 1, 0}, 0)
	if err != nil {
		t.Fatal(err)
	}
	staleFrame, err := protocol.DecodeFrame(raw)
	if err != nil {
		t.Fatal(err)
	}
	before := controller.GetState()
	controller.onFrame(oldSession, staleFrame)
	after := controller.GetState()
	if after.Revision != before.Revision || after.Legacy[0].Status != before.Legacy[0].Status {
		t.Fatal("旧连接应答覆盖了新连接状态")
	}
}

func TestManualDisconnectCancelsReconnect(t *testing.T) {
	placeholder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := placeholder.Addr().(*net.TCPAddr).Port
	if err := placeholder.Close(); err != nil {
		t.Fatal(err)
	}
	controller := NewController()
	if err := controller.Connect("127.0.0.1", port); err != nil {
		t.Fatal(err)
	}
	waitForState(t, controller, func(state Snapshot) bool { return state.Connection.Phase == "reconnecting" })
	controller.Disconnect()
	if phase := controller.GetState().Connection.Phase; phase != "disconnected" {
		t.Fatalf("手动断开后状态错误: %s", phase)
	}

	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(1500 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if conn, err := listener.Accept(); err == nil {
		conn.Close()
		t.Fatal("手动断开后仍在自动重连")
	} else if netError, ok := err.(net.Error); !ok || !netError.Timeout() {
		t.Fatalf("等待重连取消时发生意外错误: %v", err)
	}
}

func TestMissingInitialHeartbeatReconnects(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	controller := NewController()
	defer controller.Disconnect()
	if err := controller.Connect("127.0.0.1", listener.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	device, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	readDeviceFrame(t, device)
	waitForState(t, controller, func(state Snapshot) bool { return state.Connection.Phase == "connected" })
	controller.mu.Lock()
	session := controller.active
	session.connectedAt = time.Now().Add(-time.Minute)
	controller.mu.Unlock()
	controller.refreshHeartbeatAge(session)
	state := controller.GetState()
	if state.Connection.Phase != "reconnecting" || state.Connection.DeviceStatus != "● 心跳应答超时" {
		t.Fatalf("首次心跳无应答后应重连: %+v", state.Connection)
	}
}

func TestDisabledAutoHeartbeatDoesNotReconnectOnOldAck(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	controller := NewController()
	defer controller.Disconnect()
	if err := controller.SetHeartbeat(HeartbeatSettings{Auto: false, IntervalSeconds: 30}); err != nil {
		t.Fatal(err)
	}
	if err := controller.Connect("127.0.0.1", listener.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	device, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	readDeviceFrame(t, device)
	waitForState(t, controller, func(state Snapshot) bool { return state.Connection.Phase == "connected" })
	controller.mu.Lock()
	session := controller.active
	controller.lastHeartbeatAck = time.Now().Add(-time.Minute)
	controller.mu.Unlock()
	controller.refreshHeartbeatAge(session)
	if phase := controller.GetState().Connection.Phase; phase != "connected" {
		t.Fatalf("关闭自动心跳后不应因旧应答重连: %s", phase)
	}
}

func TestTimedOutputStatusExpires(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	controller := NewController()
	defer controller.Disconnect()
	if err := controller.Connect("127.0.0.1", listener.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	device, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	readDeviceFrame(t, device)
	waitForState(t, controller, func(state Snapshot) bool { return state.Connection.Phase == "connected" })
	if err := controller.StartSpecial(SpecialRequest{Source: 6, Mode: 0x33, DurationSeconds: 1, CenterMHz: 4500}); err != nil {
		t.Fatal(err)
	}
	command := readDeviceFrame(t, device)
	if command.Address != 6 || command.Function != 0x33 || protocol.Hex(command.Params) != "01 11 94" {
		t.Fatalf("定时输出报文错误: %s", command.Hex())
	}
	writeDeviceFrame(t, device, 6, 0x33, nil)
	query := readDeviceFrame(t, device)
	if query.Address != 6 || query.Function != 0x13 {
		t.Fatalf("启动后应自动查询功放: %s", query.Hex())
	}
	state := waitForState(t, controller, func(state Snapshot) bool {
		return strings.Contains(state.Special.Status, "设定的1秒已到")
	})
	if state.Special.ActiveSource != 0 || state.Special.ActivePA != 0 || state.Special.LastSource != 6 {
		t.Fatalf("输出到时后链路状态错误: %+v", state.Special)
	}
	if err := controller.QuerySpecialPAStatus(5); err != nil {
		t.Fatal(err)
	}
	query = readDeviceFrame(t, device)
	if query.Address != 5 || query.Function != 0x13 {
		t.Fatalf("到时后应查询用户选择的信号源: %s", query.Hex())
	}
}

func TestRapidSpecialStartsKeepTheirOwnDurationAndPA(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	controller := NewController()
	defer controller.Disconnect()
	if err := controller.Connect("127.0.0.1", listener.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	device, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	readDeviceFrame(t, device)
	waitForState(t, controller, func(state Snapshot) bool { return state.Connection.Phase == "connected" })
	for _, request := range []SpecialRequest{
		{Source: 6, Mode: 0x33, DurationSeconds: 60, CenterMHz: 1500},
		{Source: 6, Mode: 0x33, DurationSeconds: 10, CenterMHz: 4500},
	} {
		if err := controller.StartSpecial(request); err != nil {
			t.Fatal(err)
		}
		readDeviceFrame(t, device)
	}
	writeDeviceFrame(t, device, 6, 0x33, nil)
	readDeviceFrame(t, device)
	waitForState(t, controller, func(state Snapshot) bool {
		return state.Special.ActivePA == 2 && strings.Contains(state.Special.Status, "60秒")
	})
	writeDeviceFrame(t, device, 6, 0x33, nil)
	readDeviceFrame(t, device)
	waitForState(t, controller, func(state Snapshot) bool {
		return state.Special.ActivePA == 4 && strings.Contains(state.Special.Status, "10秒")
	})
}
