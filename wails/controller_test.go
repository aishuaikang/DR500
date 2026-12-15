package main

import (
	"encoding/binary"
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

func expectSignal6Attenuation(t *testing.T, device net.Conn, wantDB int) {
	t.Helper()
	frame := readDeviceFrame(t, device)
	if frame.Address != 6 || frame.Function != 0x90 || frame.Ack != 0 ||
		len(frame.Params) != 4 || binary.BigEndian.Uint32(frame.Params) != uint32(wantDB*1000) {
		t.Fatalf("Signal06 启动前应先设置 %d dB 衰减，实际收到 %s", wantDB, frame.Hex())
	}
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

func TestOutputDurationLimits(t *testing.T) {
	for _, seconds := range []int{-1, 0, 1, 9, 10, 60, 120, 121, 255, 256} {
		t.Run(strconv.Itoa(seconds), func(t *testing.T) {
			c, device := localController(t)
			for _, start := range []func() error{
				func() error { return c.StartNoiseFM([]int{1}, seconds) },
				func() error { return c.SetOutputNarrowband([]int{1}, seconds) },
				func() error {
					err := c.StartSpecial(SpecialRequest{Source: 6, Mode: 0x33, CenterMHz: 4500, DurationSeconds: seconds})
					if err == nil {
						expectSignal6Attenuation(t, device, 5)
					}
					return err
				},
			} {
				err := start()
				if seconds < 10 || seconds > 120 {
					if err == nil || !strings.Contains(err.Error(), "10～120") {
						t.Fatalf("未拒绝越界持续时间 %d 秒：%v", seconds, err)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				readDeviceFrame(t, device)
			}
			expectOutputQuiet(t, device, 30*time.Millisecond)
		})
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
		return state.Legacy[0].Status == "已开启" && state.Legacy[0].Tone == "success"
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
	if err := controller.BatchLegacyFrequency([]LegacyFrequencyInput{{Address: 1, StartMHz: 750, StopMHz: 950}, {Address: 3, StartMHz: 2400, StopMHz: 2600}}); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 0xFF || command.Function != 0x28 || protocol.Hex(command.Params) != "01 01 02 EE 03 B6 03 09 60 0A 28" {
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
		Source: 5, Mode: 0x28, FrequenciesText: "6500, 7000", BandwidthsText: "10, 20", DurationSeconds: 60,
	}); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 5 || command.Function != 0x28 || protocol.Hex(command.Params) != "01 00 02 05 DC 0A 07 D0 14" {
		t.Fatalf("Signal05 多频报文错误: %s", command.Hex())
	}
	if err := controller.StartSpecial(SpecialRequest{
		Source: 6, Mode: 0x28, FrequenciesText: "4100, 4200", Bandwidth: 10, DurationSeconds: 60,
	}); err != nil {
		t.Fatal(err)
	}
	expectSignal6Attenuation(t, device, 1)
	command = readDeviceFrame(t, device)
	if command.Address != 6 || command.Function != 0x28 || protocol.Hex(command.Params) != "01 00 02 10 04 0A 10 68 0A" {
		t.Fatalf("Signal06 多频报文错误: %s", command.Hex())
	}

	request := SpecialRequest{Source: 0, Mode: 0x31, DurationSeconds: 60, CenterMHz: 6500, OffsetKHz: 1000}
	if err := controller.StartSpecial(request); err != nil {
		t.Fatal(err)
	}
	command = readDeviceFrame(t, device)
	if command.Address != 5 || command.Function != 0x31 || protocol.Hex(command.Params) != "00 05 DC 00 00" {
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

func TestToneOffsetByMode(t *testing.T) {
	controller, device := localController(t)
	for _, tc := range []struct {
		mode       int
		wantParams string
		wantLog    string
	}{
		{0x32, "00 11 94 03 E8", "双音 中心=4500MHz 频偏=1000kHz"},
		{0x31, "00 11 94 00 00", "单音 中心=4500MHz 频偏=0kHz"},
	} {
		request := SpecialRequest{Source: 6, Mode: tc.mode, CenterMHz: 4500, OffsetKHz: 1000, DurationSeconds: 60}
		if err := controller.StartSpecial(request); err != nil {
			t.Fatal(err)
		}
		expectSignal6Attenuation(t, device, 5)
		frame := readDeviceFrame(t, device)
		if int(frame.Function) != tc.mode || protocol.Hex(frame.Params) != tc.wantParams {
			t.Fatalf("频偏与波形不符：%s", frame.Hex())
		}
		logs := controller.GetState().Logs
		if len(logs) == 0 || !strings.Contains(logs[len(logs)-1].Message, tc.wantLog) {
			t.Fatalf("日志未记录实际频偏，期望 %q，得到 %+v", tc.wantLog, logs)
		}
	}
}

func TestSignal06StartupAttenuationBoundaries(t *testing.T) {
	c, device := localController(t)
	for _, tc := range []struct {
		lowMHz, highMHz, toneDB, combDB int
	}{
		{300, 999, 20, 5},
		{1000, 1999, 20, 10},
		{2000, 3999, 20, 10},
		{4000, 5999, 5, 1},
	} {
		for _, mhz := range []int{tc.lowMHz, tc.highMHz} {
			// 同一频段切换波形，覆盖自动选源和手动指定 Signal06。
			for _, mode := range []int{0x31, 0x28, 0x32, 0x33} {
				req := SpecialRequest{Mode: mode, CenterMHz: mhz, DurationSeconds: 60}
				if mhz == tc.lowMHz {
					req.Source = 6
				}
				wantDB, frequencyIndex := tc.toneDB, 1
				if mode == 0x28 {
					req.FrequenciesText, req.BandwidthsText = strconv.Itoa(mhz), "1"
					req.CenterMHz = 0
					wantDB, frequencyIndex = tc.combDB, 3
				}
				preview := c.PreviewSpecial(req)
				wantNote := mode == 0x28 && mhz < 1000
				if preview.Error != "" || !strings.Contains(preview.RouteHint, "衰减为 "+strconv.Itoa(wantDB)+" dB") ||
					strings.Contains(preview.RouteHint, "110 W") != wantNote {
					t.Fatalf("%d MHz 模式 %02X 预览不符：%+v", mhz, mode, preview)
				}
				if err := c.StartSpecial(req); err != nil {
					t.Fatal(err)
				}
				expectSignal6Attenuation(t, device, wantDB)
				start := readDeviceFrame(t, device)
				if start.Address != 6 || int(start.Function) != mode || len(start.Params) < frequencyIndex+2 ||
					int(binary.BigEndian.Uint16(start.Params[frequencyIndex:])) != mhz {
					t.Fatalf("%d MHz 衰减设置后的启动命令错误：%s", mhz, start.Hex())
				}
			}
		}
	}
	// 新分段只针对 Signal06。6000 MHz 自动选到 Signal05，仍直接启动。
	if err := c.StartSpecial(SpecialRequest{Mode: 0x33, CenterMHz: 6000, DurationSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	if f := readDeviceFrame(t, device); f.Address != 5 || f.Function != 0x33 || protocol.Hex(f.Params) != "00 03 E8" {
		t.Fatalf("6000 MHz 启动命令错误：%s", f.Hex())
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
}

func TestInvalidSignal06RequestDoesNotChangeAttenuation(t *testing.T) {
	c, device := localController(t)
	for _, req := range []SpecialRequest{
		{Mode: 0x31, CenterMHz: 299},
		{Mode: 0x33, CenterMHz: 6000},
		{Mode: 0x32, CenterMHz: 4000, OffsetKHz: 20001},
		{Mode: 0x28, FrequenciesText: "3995,4005", BandwidthsText: "1,1"},
	} {
		req.Source, req.DurationSeconds = 6, 60
		if err := c.StartSpecial(req); err == nil {
			t.Fatalf("应拒绝无效参数：%+v", req)
		}
	}
	if err := c.SetAttenuation(AttenuationRequest{Source: 6, Mode: 0x31, CenterMHz: 4500, DB: 5}); err == nil {
		t.Fatal("5 dB 启动预设不应放宽手动衰减范围")
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
}

func TestSignal06AttenuationWriteFailureAbortsStart(t *testing.T) {
	c := NewController()
	local, peer := net.Pipe()
	defer local.Close()
	defer peer.Close()
	c.active = &connectionSession{conn: local, cancel: func() {}, done: make(chan struct{})}
	c.state.Connection.Phase = "connected"
	done := make(chan error, 1)
	go func() {
		done <- c.StartSpecial(SpecialRequest{Source: 6, Mode: 0x33, CenterMHz: 4000, DurationSeconds: 60})
	}()
	// 只读帧头便断开，使第一次写入失败。
	var header [6]byte
	if err := peer.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(peer, header[:]); err != nil {
		t.Fatal(err)
	}
	peer.Close()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "发送失败") {
		t.Fatalf("未返回衰减设置的写入错误：%v", err)
	}
	if header != [6]byte{0x7E, 0x15, 6, 0x90, 0, 4} {
		t.Fatalf("写入的首帧不是 Signal06 的衰减设置：% X", header)
	}
	if state := c.GetState(); state.OutputLocked || state.Special.LastSource != 0 || len(state.Special.PendingStarts) != 0 {
		t.Fatalf("衰减设置失败后不应登记启动：%+v", state.Special)
	}
}

func TestSignal05AndSignal06CanRunTogetherAndStopIndependently(t *testing.T) {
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
		{Source: 6, Mode: 0x31, DurationSeconds: 60, CenterMHz: 4500, OffsetKHz: 1000},
		{Source: 5, Mode: 0x31, DurationSeconds: 60, CenterMHz: 6500, OffsetKHz: 1000},
	} {
		if err := controller.StartSpecial(request); err != nil {
			t.Fatal(err)
		}
		if request.Source == 6 {
			expectSignal6Attenuation(t, device, 5)
		}
		frame := readDeviceFrame(t, device)
		if int(frame.Address) != request.Source || frame.Function != 0x31 {
			t.Fatalf("特殊信号命令地址错误：%s", frame.Hex())
		}
	}

	for _, source := range []int{6, 5} {
		writeDeviceFrame(t, device, source, 0x31, nil)
		query := readDeviceFrame(t, device)
		if int(query.Address) != source || query.Function != 0x13 {
			t.Fatalf("Signal%02d 启动后未查询功放状态：%s", source, query.Hex())
		}
	}
	state := waitForState(t, controller, func(state Snapshot) bool { return len(state.Special.ActiveOutputs) == 2 })
	if state.Special.ActiveSource != 5 || !strings.Contains(state.Special.Status, "Signal06") || !strings.Contains(state.Special.Status, "Signal05") {
		t.Fatalf("两路活动状态未同时保留：%+v", state.Special)
	}

	if err := controller.StopSpecial(6); err != nil {
		t.Fatal(err)
	}
	closeSignal06 := readDeviceFrame(t, device)
	if closeSignal06.Address != 6 || closeSignal06.Function != 0x0D {
		t.Fatalf("Signal06 关闭命令错误：%s", closeSignal06.Hex())
	}
	writeDeviceFrame(t, device, 6, 0x0D, nil)
	state = waitForState(t, controller, func(state Snapshot) bool {
		return len(state.Special.ActiveOutputs) == 1 && state.Special.ActiveOutputs[0].Source == 5 && state.Special.ActiveSource == 5
	})
	if !strings.Contains(state.Special.Status, "Signal05") {
		t.Fatalf("关闭 Signal06 后 Signal05 状态丢失：%+v", state.Special)
	}

	if err := controller.StopSpecial(5); err != nil {
		t.Fatal(err)
	}
	closeSignal05 := readDeviceFrame(t, device)
	if closeSignal05.Address != 5 || closeSignal05.Function != 0x0D {
		t.Fatalf("Signal05 关闭命令错误：%s", closeSignal05.Hex())
	}
	writeDeviceFrame(t, device, 5, 0x0D, nil)
	waitForState(t, controller, func(state Snapshot) bool {
		return len(state.Special.ActiveOutputs) == 0 && state.Special.ActiveSource == 0
	})
}

func TestNoiseFMMultiSelectionTracksChannels(t *testing.T) {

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

	entries := []LegacyFrequencyInput{{Address: 1, StartMHz: 750, StopMHz: 800}, {Address: 4, StartMHz: 7000, StopMHz: 7201}}
	if err := controller.LegacyFrequency(1, 750, 799); err == nil || !strings.Contains(err.Error(), "带宽至少 50 MHz") {
		t.Fatalf("单路不足 50 MHz 时应拒绝设置: %v", err)
	}
	for _, stop := range []int{7049, 8001} {
		if err := controller.BatchLegacyFrequency([]LegacyFrequencyInput{entries[0], {Address: 4, StartMHz: 7000, StopMHz: stop}}); err == nil || !strings.Contains(err.Error(), "Signal04") {
			t.Fatalf("多路中 Signal04 频段 7000～%d MHz 无效时应拒绝整批: %v", stop, err)
		}
	}
	if err := controller.BatchLegacyFrequency(entries); err != nil {
		t.Fatal(err)
	}
	frame := readDeviceFrame(t, device)
	if frame.Address != 0xFF || frame.Function != 0x28 || protocol.Hex(frame.Params) != "01 01 02 EE 03 20 04 1B 58 1C 21" {
		t.Fatalf("多选频段设置报文错误: %s", frame.Hex())
	}
	if controller.GetState().Legacy[0].Status != "频段设置：等待应答" {
		t.Fatal("频段设置报文发送后应等待设备确认")
	}
	writeDeviceFrame(t, device, 0xFF, 0x28, []byte{0, 1, 0, 4, 0})
	waitForState(t, controller, func(state Snapshot) bool {
		return state.Legacy[0].Status == "频段设置：成功" && state.Legacy[3].Status == "频段设置：成功"
	})
	if err := controller.BatchLegacyEnable([]int{1, 4}, true); err != nil {
		t.Fatal(err)
	}
	frame = readDeviceFrame(t, device)
	if frame.Address != 0xFF || frame.Function != 0x21 || protocol.Hex(frame.Params) != "02 01 01 04 01" {
		t.Fatalf("多选频段开启报文错误: %s", frame.Hex())
	}
	state := controller.GetState()
	if !state.Legacy[0].Enabled || !state.Legacy[3].Enabled || state.Legacy[0].EnableConfirmed || state.Legacy[3].EnableConfirmed {
		t.Fatalf("开启命令已发送时应保留待确认通道: %+v %+v", state.Legacy[0], state.Legacy[3])
	}
	writeDeviceFrame(t, device, 0xFF, 0x21, []byte{0, 1, 0})
	waitForState(t, controller, func(state Snapshot) bool {
		return state.Legacy[0].EnableConfirmed && !state.Legacy[3].EnableConfirmed
	})
	writeDeviceFrame(t, device, 4, 0x21, []byte{0, 4, 0})
	waitForState(t, controller, func(state Snapshot) bool {
		return state.Legacy[0].EnableConfirmed && state.Legacy[3].EnableConfirmed
	})

	if err := controller.BatchLegacyEnable([]int{1}, false); err != nil {
		t.Fatal(err)
	}
	frame = readDeviceFrame(t, device)
	if frame.Address != 1 || protocol.Hex(frame.Params) != "02 01 00" {
		t.Fatalf("取消前一频段的报文错误: %s", frame.Hex())
	}
	if !controller.GetState().Legacy[0].Enabled {
		t.Fatal("关闭应答前应继续把此前通道视为可能开启")
	}
	writeDeviceFrame(t, device, 1, 0x21, []byte{0, 1, 0})
	waitForState(t, controller, func(state Snapshot) bool {
		return !state.Legacy[0].Enabled && state.Legacy[3].Enabled
	})

	if err := controller.BatchLegacyEnable([]int{4}, false); err != nil {
		t.Fatal(err)
	}
	frame = readDeviceFrame(t, device)
	if frame.Address != 4 || protocol.Hex(frame.Params) != "02 04 00" {
		t.Fatalf("关闭剩余频段的报文错误: %s", frame.Hex())
	}
	writeDeviceFrame(t, device, 4, 0x21, []byte{0, 4, 1})
	waitForState(t, controller, func(state Snapshot) bool {
		return state.Legacy[3].Enabled && state.Legacy[3].Tone == "error"
	})
	if err := controller.BatchLegacyEnable([]int{4}, false); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, device)
	writeDeviceFrame(t, device, 4, 0x21, []byte{0, 4, 0})
	waitForState(t, controller, func(state Snapshot) bool {
		return !state.Legacy[0].Enabled && !state.Legacy[3].Enabled && state.Legacy[3].EnableConfirmed
	})
}

func TestLogRevisionOnRolloverAndClear(t *testing.T) {
	controller := NewController()
	controller.logLocked("INFO", "first")
	for i := 1; i < maxLogEntries; i++ {
		controller.logLocked("INFO", "repeat")
	}
	full := controller.GetState()
	controller.logLocked("INFO", "repeat")
	next := controller.GetState()
	if len(next.Logs) != maxLogEntries || next.Logs[0].Message != "repeat" || full.Logs[0].Message != "first" {
		t.Fatal("日志满时应仅淘汰最早的记录，且不影响已有快照")
	}
	if next.LogRevision <= full.LogRevision {
		t.Fatal("日志满后追加相同内容也应更新日志版本号")
	}
	controller.ClearLog()
	cleared := controller.GetState()
	if len(cleared.Logs) != 0 || cleared.LogRevision <= next.LogRevision {
		t.Fatal("清空日志后应更新日志版本号")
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
	// 读到首帧时，发送协程可能还没发布新连接的日志和版本号。
	controller.commandMu.Lock()
	before := controller.GetState()
	controller.commandMu.Unlock()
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
	// 默认超时阈值为 60 秒，测试需要明确越过边界，不依赖时钟精度。
	session.connectedAt = time.Now().Add(-61 * time.Second)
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
	controller.lastHeartbeatAck = time.Now().Add(-61 * time.Second)
	controller.mu.Unlock()
	controller.refreshHeartbeatAge(session)
	if phase := controller.GetState().Connection.Phase; phase != "connected" {
		t.Fatalf("关闭自动心跳后不应因旧应答重连: %s", phase)
	}
	controller.mu.Lock()
	session.connectedAt = time.Now().Add(-2 * time.Minute)
	controller.mu.Unlock()
	if err := controller.SetHeartbeat(HeartbeatSettings{Auto: true, IntervalSeconds: 2}); err != nil {
		t.Fatal(err)
	}
	controller.refreshHeartbeatAge(session)
	if phase := controller.GetState().Connection.Phase; phase != "connected" {
		t.Fatalf("重新启用心跳时应允许等待新应答: %s", phase)
	}
}

func TestTimedOutputWaitsForStopAck(t *testing.T) {
	t.Parallel()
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
	if err := controller.StartSpecial(SpecialRequest{Source: 6, Mode: 0x33, DurationSeconds: 10, CenterMHz: 4500}); err != nil {
		t.Fatal(err)
	}
	expectSignal6Attenuation(t, device, 5)
	command := readDeviceFrame(t, device)
	if command.Address != 6 || command.Function != 0x33 || protocol.Hex(command.Params) != "00 11 94" {
		t.Fatalf("定时输出报文错误: %s", command.Hex())
	}
	writeDeviceFrame(t, device, 6, 0x33, nil)
	query := readDeviceFrame(t, device)
	if query.Address != 6 || query.Function != 0x13 {
		t.Fatalf("启动后应自动查询功放: %s", query.Hex())
	}
	expectOutputQuiet(t, device, 9*time.Second)
	stop := readDeviceFrame(t, device)
	if stop.Address != 6 || stop.Function != 0x0D || protocol.Hex(stop.Params) != "01 00" {
		t.Fatalf("本机定时到期未发送关闭: %s", stop.Hex())
	}
	state := waitForState(t, controller, func(state Snapshot) bool { return strings.Contains(state.Special.Status, "等待关闭应答") })
	if state.Special.ActiveSource != 6 {
		t.Fatalf("未收到关闭应答就提前释放了状态: %+v", state.Special)
	}
	writeDeviceFrame(t, device, 6, 0x0D, nil)
	waitForState(t, controller, func(s Snapshot) bool {
		return s.Special.ActiveSource == 0 && s.Special.ActivePA == 0 && s.Special.LastSource == 0
	})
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
	for _, tc := range []struct {
		centerMHz, seconds, wantDB int
	}{
		{1500, 60, 20},
		{4500, 10, 5},
	} {
		request := SpecialRequest{Source: 6, Mode: 0x33, DurationSeconds: tc.seconds, CenterMHz: tc.centerMHz}
		if err := controller.StartSpecial(request); err != nil {
			t.Fatal(err)
		}
		expectSignal6Attenuation(t, device, tc.wantDB)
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
