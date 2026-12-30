package main

import (
	"context"
	"errors"
	"io"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dr500/protocol"
)

func engineRequest() OutputRequest {
	return OutputRequest{Kind: "defense", Name: "barrage", DurationSeconds: 60, NarrowChannels: []int{}}
}

func enginePlan(t *testing.T, request OutputRequest) OutputPlan {
	t.Helper()
	plan, err := PlanOutput(request)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestPlanOutputDefensePresetAndAim(t *testing.T) {
	t.Parallel()
	want := []LegacyFrequencyInput{
		{Address: 1, StartMHz: 860, StopMHz: 915},
		{Address: 2, StartMHz: 1550, StopMHz: 1650},
		{Address: 3, StartMHz: 2400, StopMHz: 2485},
		{Address: 4, StartMHz: 5725, StopMHz: 5850},
	}
	for _, name := range []string{"barrage", "sweep"} {
		t.Run(name, func(t *testing.T) {
			request := engineRequest()
			request.Name = name
			plan := enginePlan(t, request)
			if !reflect.DeepEqual(plan.Noise, want) || len(plan.NarrowChannels) != 0 {
				t.Fatalf("固定参数或窄带选择不正确：%+v", plan)
			}
		})
	}
	for centerMHz := 70; centerMHz <= 8000; centerMHz++ {
		request := engineRequest()
		request.Name, request.CenterMHz = "aimed", centerMHz
		plan := enginePlan(t, request)
		address := 1
		switch {
		case centerMHz >= 4000:
			address = 4
		case centerMHz >= 2000:
			address = 3
		case centerMHz >= 1000:
			address = 2
		}
		bounds := [4][2]int{{70, 1000}, {1000, 2000}, {2000, 4000}, {4000, 8000}}
		changed := 0
		for index, entry := range plan.Noise {
			if entry.Address != address {
				if entry != want[index] {
					t.Fatalf("中心 %d 更改了其他信号源：%+v", centerMHz, entry)
				}
				continue
			}
			changed++
			lowMHz, highMHz := bounds[entry.Address-1][0], bounds[entry.Address-1][1]
			valid := entry.StartMHz >= lowMHz && entry.StopMHz <= highMHz
			contains := entry.StartMHz <= centerMHz && entry.StopMHz >= centerMHz
			if !valid || !contains || entry.StopMHz-entry.StartMHz != 80 {
				t.Fatalf("中心 %d 的带宽或边界错误：%+v", centerMHz, entry)
			}
			middle := centerMHz-lowMHz >= 40 && highMHz-centerMHz >= 40
			if middle && (centerMHz-entry.StartMHz != 40 || entry.StopMHz-centerMHz != 40) {
				t.Fatalf("普通中心没有取 ±40 MHz：%+v", entry)
			}
		}
		if changed != 1 {
			t.Fatalf("中心 %d 匹配了 %d 个信号源", centerMHz, changed)
		}
	}
}

func TestPlanOutputRejectsInvalidRequests(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*OutputRequest)
	}{
		{name: "未提交窄带列表", change: func(r *OutputRequest) { r.NarrowChannels = nil }},
		{name: "窄带重复", change: func(r *OutputRequest) { r.NarrowChannels = []int{2, 2} }},
		{name: "窄带越界", change: func(r *OutputRequest) { r.NarrowChannels = []int{3} }},
		{name: "时长越界", change: func(r *OutputRequest) { r.DurationSeconds = 9 }},
		{name: "无效类型", change: func(r *OutputRequest) { r.Kind = "invalid" }},
		{name: "波形与模式同时提交", change: func(r *OutputRequest) { r.Waveform = 52 }},
		{name: "覆盖固定源", change: func(r *OutputRequest) { r.Source = 6 }},
		{name: "覆盖固定频段", change: func(r *OutputRequest) {
			r.Noise = []LegacyFrequencyInput{{Address: 1, StartMHz: 500, StopMHz: 580}}
		}},
		{name: "定频下限", change: func(r *OutputRequest) { r.Name, r.CenterMHz = "aimed", 69 }},
		{name: "定频上限", change: func(r *OutputRequest) { r.Name, r.CenterMHz = "aimed", 8001 }},
		{name: "未知模式", change: func(r *OutputRequest) { r.Name = "invalid" }},
		{name: "空噪声选择", change: func(r *OutputRequest) {
			r.Kind, r.Name, r.Waveform = "waveform", "", 52
		}},
		{name: "普通噪声带宽不足", change: func(r *OutputRequest) {
			r.Kind, r.Name, r.Waveform = "waveform", "", 52
			r.Noise = []LegacyFrequencyInput{{Address: 1, StartMHz: 500, StopMHz: 519}}
		}},
		{name: "特殊源越界", change: func(r *OutputRequest) {
			r.Kind, r.Name, r.Waveform, r.Source, r.CenterMHz = "waveform", "", 49, 6, 6000
		}},
		{name: "双音频偏越界", change: func(r *OutputRequest) {
			r.Kind, r.Name, r.Waveform, r.CenterMHz, r.OffsetKHz = "waveform", "", 50, 500, 20001
		}},
		{name: "梳状旧带宽", change: func(r *OutputRequest) {
			r.Name, r.Source, r.FrequenciesText, r.BandwidthsText = "comb", 6, "500", "4"
		}},
		{name: "梳状重叠", change: func(r *OutputRequest) {
			r.Name, r.Source, r.FrequenciesText, r.BandwidthsText = "comb", 6, "500,501", "2,2"
		}},
		{name: "梳状跨功放", change: func(r *OutputRequest) {
			r.Name, r.Source, r.FrequenciesText, r.BandwidthsText = "comb", 6, "999,1000", "1,1"
		}},
		{name: "仅窄带为空", change: func(r *OutputRequest) { r.Kind, r.Name = "narrow", "" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := engineRequest()
			test.change(&request)
			if _, err := PlanOutput(request); err == nil {
				t.Fatalf("接受了无效请求：%+v", request)
			}
		})
	}
}

func TestPlanOutputAimedSharedBoundariesKeepNextSource(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ centerMHz, address, startMHz, stopMHz int }{
		{70, 1, 70, 150}, {300, 1, 260, 340}, {995, 1, 920, 1000}, {999, 1, 920, 1000},
		{1000, 2, 1000, 1080}, {1995, 2, 1920, 2000}, {1999, 2, 1920, 2000},
		{2000, 3, 2000, 2080}, {3995, 3, 3920, 4000}, {3999, 3, 3920, 4000},
		{4000, 4, 4000, 4080}, {8000, 4, 7920, 8000},
	} {
		request := engineRequest()
		request.Name, request.CenterMHz = "aimed", test.centerMHz
		plan := enginePlan(t, request)
		want := LegacyFrequencyInput{Address: test.address, StartMHz: test.startMHz, StopMHz: test.stopMHz}
		if got := plan.Noise[test.address-1]; got != want {
			t.Errorf("中心%dMHz应归Signal%02d且保持80MHz：%+v，预期%+v", test.centerMHz, test.address, got, want)
		}
	}
}

func TestPlanOutputNoiseMinimumAndUpdatedUpperBounds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ address, highMHz int }{{1, 1000}, {2, 2000}, {3, 4000}, {4, 8000}} {
		request := OutputRequest{Kind: "waveform", Waveform: 52, DurationSeconds: 60, NarrowChannels: []int{}}
		for _, width := range []int{20, 49} {
			entry := LegacyFrequencyInput{Address: test.address, StartMHz: test.highMHz - width, StopMHz: test.highMHz}
			request.Noise = []LegacyFrequencyInput{entry}
			plan := enginePlan(t, request)
			if len(plan.Noise) != 1 || plan.Noise[0] != entry || !slices.Equal(plan.Targets.Legacy, []int{test.address}) {
				t.Fatalf("合法噪声频段没有原样规划：%+v", plan)
			}
		}
		for _, entry := range []LegacyFrequencyInput{
			{Address: test.address, StartMHz: test.highMHz - 19, StopMHz: test.highMHz},
			{Address: test.address, StartMHz: test.highMHz - 19, StopMHz: test.highMHz + 1},
		} {
			request.Noise = []LegacyFrequencyInput{entry}
			if _, err := PlanOutput(request); err == nil {
				t.Errorf("接受不足20MHz或超过新上界的噪声频段：%+v", entry)
			}
		}
	}
}

func TestPlanOutputCopiesAndSpecialConversion(t *testing.T) {
	t.Parallel()
	request := OutputRequest{
		Kind: "waveform", Waveform: 52, DurationSeconds: 60,
		NarrowChannels: []int{2, 1}, Noise: []LegacyFrequencyInput{{Address: 1, StartMHz: 500, StopMHz: 600}},
	}
	plan := enginePlan(t, request)
	plan.Noise[0].StartMHz = 400
	plan.NarrowChannels[0] = 99
	if request.Noise[0].StartMHz != 500 || !slices.Equal(request.NarrowChannels, []int{2, 1}) {
		t.Fatal("规划改写了调用方草稿")
	}
	request = OutputRequest{
		Kind: "waveform", Waveform: 49, CenterMHz: 6500, OffsetKHz: 99999,
		DurationSeconds: 60, NarrowChannels: []int{},
	}
	plan = enginePlan(t, request)
	if plan.Special == nil || plan.Special.Source != 5 || plan.Special.CenterMHz != 6500 || plan.Special.OffsetKHz != 0 {
		t.Fatalf("单音应自动选源且忽略双音频偏草稿：%+v", plan.Special)
	}
	request = OutputRequest{
		Kind: "defense", Name: "comb", Source: 6, FrequenciesText: "500,510", BandwidthsText: "2,2",
		DurationSeconds: 60, NarrowChannels: []int{2},
	}
	plan = enginePlan(t, request)
	if plan.Label != "梳状防御" || plan.Special.Mode != 0x28 || !slices.Equal(plan.Targets.Special, []int{6}) {
		t.Fatalf("梳状防御规划错误：%+v", plan)
	}
}

func enginePipeController(t *testing.T, wrappers ...func(net.Conn) net.Conn) (*Controller, net.Conn) {
	t.Helper()
	local, peer := net.Pipe()
	connection := net.Conn(local)
	if len(wrappers) > 0 {
		connection = wrappers[0](local)
	}
	ctx, cancel := context.WithCancel(context.Background())
	controller := NewController()
	session := &connectionSession{
		ctx: ctx, cancel: cancel, conn: connection, connectedAt: time.Now(),
		heartbeatChanged: make(chan struct{}, 1), done: make(chan struct{}),
	}
	controller.intent = &connectionIntent{ctx: ctx, cancel: cancel}
	controller.active = session
	controller.state.Connection.Phase = "connected"
	controller.state.Connection.Status = "connected"
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		controller.readLoop(session)
	}()
	t.Cleanup(func() {
		cancel()
		controller.Disconnect()
		_ = local.Close()
		_ = peer.Close()
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Error("模拟设备读取线程未退出")
		}
	})
	return controller, peer
}

func startEngineTask(t *testing.T, engine *OutputEngine, plan OutputPlan) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	finished := make(chan error, 1)
	go func() { finished <- engine.Start(ctx, plan) }()
	return finished
}

func stopEngineTask(t *testing.T, engine *OutputEngine, targets OutputTargets) <-chan error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	finished := make(chan error, 1)
	go func() { finished <- engine.Stop(ctx, targets) }()
	return finished
}

func engineTaskResult(t *testing.T, finished <-chan error) error {
	t.Helper()
	select {
	case err := <-finished:
		return err
	case <-time.After(4 * time.Second):
		t.Fatal("输出引擎未完成")
		return nil
	}
}

func engineTaskPending(t *testing.T, finished <-chan error) {
	t.Helper()
	select {
	case err := <-finished:
		t.Fatalf("设备尚未确认时流程已经结束：%v", err)
	default:
	}
}

func engineNoisePlan(t *testing.T, narrow []int) OutputPlan {
	t.Helper()
	return enginePlan(t, OutputRequest{
		Kind: "waveform", Waveform: 52, DurationSeconds: 60, NarrowChannels: narrow,
		Noise: []LegacyFrequencyInput{{Address: 1, StartMHz: 860, StopMHz: 940}},
	})
}

func expectEngineFrame(t *testing.T, device net.Conn, address, function byte, params string) protocol.Frame {
	t.Helper()
	frame := readDeviceFrame(t, device)
	if frame.Address != address || frame.Function != function || protocol.Hex(frame.Params) != params {
		t.Fatalf("期望 %02X/%02X/%s，收到 %s", address, function, params, frame.Hex())
	}
	return frame
}

func TestOutputEngineNoiseWaitsForACKAndSettling(t *testing.T) {
	c, device := enginePipeController(t)
	engine := NewOutputEngine(c)
	plan := engineNoisePlan(t, []int{})
	started := startEngineTask(t, engine, plan)
	expectEngineFrame(
		t,
		device,
		1,
		0x28,
		"01 01 03 5C 03 AC",
	)
	engineTaskPending(t, started)
	expectOutputQuiet(t, device, 30*time.Millisecond)
	ackAt := time.Now()
	writeDeviceFrame(t, device, 1, 0x28, []byte{0, 1, 0})
	expectEngineFrame(
		t,
		device,
		1,
		0x21,
		"02 01 01",
	)
	if time.Since(ackAt) < outputSettleTime {
		t.Fatal("频段确认后没有等待满 500 毫秒")
	}
	engineTaskPending(t, started)
	writeDeviceFrame(t, device, 1, 0x21, nil)
	if err := engineTaskResult(t, started); err != nil {
		t.Fatal(err)
	}
	if !c.GetState().OutputLocked {
		t.Fatal("已确认输出没有保持锁定")
	}
	stopped := stopEngineTask(t, engine, plan.Targets)
	expectEngineFrame(
		t,
		device,
		1,
		0x21,
		"02 01 00",
	)
	engineTaskPending(t, stopped)
	writeDeviceFrame(t, device, 1, 0x21, nil)
	if err := engineTaskResult(t, stopped); err != nil {
		t.Fatal(err)
	}
	if c.GetState().OutputLocked {
		t.Fatal("关闭确认后未解锁")
	}
	if err := engine.Stop(context.Background(), plan.Targets); err != nil {
		t.Fatal(err)
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
}

func TestOutputEngineCombinedNarrowStartsFirst(t *testing.T) {
	c, device := enginePipeController(t)
	engine := NewOutputEngine(c)
	plan := engineNoisePlan(t, []int{2})
	started := startEngineTask(t, engine, plan)
	expectEngineFrame(
		t,
		device,
		0xFF,
		0x2C,
		"01 01 02 01",
	)
	expectOutputQuiet(t, device, 30*time.Millisecond)
	narrowACK := time.Now()
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	expectEngineFrame(
		t,
		device,
		1,
		0x28,
		"01 01 03 5C 03 AC",
	)
	if time.Since(narrowACK) < outputSettleTime {
		t.Fatal("窄带确认后未等待满 500 毫秒")
	}
	frequencyACK := time.Now()
	writeDeviceFrame(t, device, 1, 0x28, []byte{0, 1, 0})
	expectEngineFrame(
		t,
		device,
		1,
		0x21,
		"02 01 01",
	)
	if time.Since(frequencyACK) < outputSettleTime {
		t.Fatal("频段确认后未等待满 500 毫秒")
	}
	writeDeviceFrame(t, device, 1, 0x21, nil)
	if err := engineTaskResult(t, started); err != nil {
		t.Fatal(err)
	}
	state := c.GetState()
	if state.Narrow[0].Enabled || !state.Narrow[1].Enabled || !state.Narrow[1].Confirmed {
		t.Fatalf("窄带选择不正确：%+v", state.Narrow)
	}
	stopped := stopEngineTask(t, engine, OutputTargets{})
	expectEngineFrame(
		t,
		device,
		0xFF,
		0x2C,
		"01 01 02 00",
	)
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	expectEngineFrame(
		t,
		device,
		1,
		0x21,
		"02 01 00",
	)
	writeDeviceFrame(t, device, 1, 0x21, nil)
	if err := engineTaskResult(t, stopped); err != nil {
		t.Fatal(err)
	}
}

func TestOutputEngineSpecialConfirmationAndLateACK(t *testing.T) {
	c, device := enginePipeController(t)
	engine := NewOutputEngine(c)
	plan := enginePlan(t, OutputRequest{
		Kind: "waveform", Waveform: 49, CenterMHz: 6500,
		DurationSeconds: 60, NarrowChannels: []int{},
	})
	started := startEngineTask(t, engine, plan)
	expectEngineFrame(
		t,
		device,
		5,
		0x31,
		"00 05 DC 00 00",
	)
	engineTaskPending(t, started)
	writeDeviceFrame(t, device, 5, 0x31, nil)
	expectEngineFrame(
		t,
		device,
		5,
		0x13,
		"",
	)
	if err := engineTaskResult(t, started); err != nil {
		t.Fatal(err)
	}
	stopped := stopEngineTask(t, engine, plan.Targets)
	expectEngineFrame(
		t,
		device,
		5,
		0x0D,
		"01 00",
	)
	writeDeviceFrame(t, device, 5, 0x0D, nil)
	if err := engineTaskResult(t, stopped); err != nil {
		t.Fatal(err)
	}
	writeDeviceFrame(t, device, 5, 0x31, nil)
	waitForState(t, c, func(state Snapshot) bool { return strings.Contains(state.LastResponse, "已忽略") })
	if state := c.GetState(); len(state.Special.ActiveOutputs) != 0 || state.OutputLocked {
		t.Fatalf("迟到的开启确认恢复了已关闭输出：%+v", state.Special)
	}
}

func TestOutputEngineStopWhileNarrowACKPending(t *testing.T) {
	c, device := enginePipeController(t)
	engine := NewOutputEngine(c)
	plan := engineNoisePlan(t, []int{2})
	started := startEngineTask(t, engine, plan)
	expectEngineFrame(
		t,
		device,
		0xFF,
		0x2C,
		"01 01 02 01",
	)
	stopped := stopEngineTask(t, engine, plan.Targets)
	if err := engineTaskResult(t, started); !errors.Is(err, context.Canceled) {
		t.Fatalf("启动没有被取消：%v", err)
	}
	// Persisted targets must be closed even though no noise start was recorded.
	expectEngineFrame(
		t,
		device,
		1,
		0x21,
		"02 01 00",
	)
	writeDeviceFrame(t, device, 1, 0x21, nil)
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	expectEngineFrame(
		t,
		device,
		0xFF,
		0x2C,
		"01 01 02 00",
	)
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	if err := engineTaskResult(t, stopped); err != nil {
		t.Fatal(err)
	}
	expectOutputQuiet(t, device, 50*time.Millisecond)
	if state := c.GetState(); state.OutputLocked || state.Narrow[1].Enabled || state.Legacy[0].Enabled {
		t.Fatalf("取消后还有输出或锁定：%+v", state)
	}
}

func TestOutputEngineCancelDuringFrequencySettling(t *testing.T) {
	c, device := enginePipeController(t)
	engine := NewOutputEngine(c)
	plan := engineNoisePlan(t, []int{})
	priorClose := stopEngineTask(t, engine, plan.Targets)
	expectEngineFrame(
		t,
		device,
		1,
		0x21,
		"02 01 00",
	)
	writeDeviceFrame(t, device, 1, 0x21, nil)
	if err := engineTaskResult(t, priorClose); err != nil {
		t.Fatal(err)
	}
	started := startEngineTask(t, engine, plan)
	expectEngineFrame(
		t,
		device,
		1,
		0x28,
		"01 01 03 5C 03 AC",
	)
	writeDeviceFrame(t, device, 1, 0x28, []byte{0, 1, 0})
	waitForState(t, c, func(state Snapshot) bool { return state.Legacy[0].FrequencyResult == "success" })
	stopped := stopEngineTask(t, engine, plan.Targets)
	expectEngineFrame(
		t,
		device,
		1,
		0x21,
		"02 01 00",
	)
	writeDeviceFrame(t, device, 1, 0x21, nil)
	if err := engineTaskResult(t, started); !errors.Is(err, context.Canceled) {
		t.Fatalf("等待阶段没有取消：%v", err)
	}
	if err := engineTaskResult(t, stopped); err != nil {
		t.Fatal(err)
	}
	expectOutputQuiet(t, device, 550*time.Millisecond)
}

func TestOutputEngineFrequencyFailureRollsBackOnlyOwnNarrow(t *testing.T) {
	c, device := enginePipeController(t)
	engine := NewOutputEngine(c)
	plan := engineNoisePlan(t, []int{2})
	started := startEngineTask(t, engine, plan)
	expectEngineFrame(
		t,
		device,
		0xFF,
		0x2C,
		"01 01 02 01",
	)
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	expectEngineFrame(
		t,
		device,
		1,
		0x28,
		"01 01 03 5C 03 AC",
	)
	frame, err := protocol.BuildFrame(1, 0x28, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := device.Write(frame); err != nil {
		t.Fatal(err)
	}
	expectEngineFrame(
		t,
		device,
		0xFF,
		0x2C,
		"01 01 02 00",
	)
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	err = engineTaskResult(t, started)
	if err == nil || !strings.Contains(err.Error(), "本次窄带已关闭") {
		t.Fatalf("未等待本次窄带回退确认：%v", err)
	}
	if state := c.GetState(); state.Narrow[1].Enabled || !state.Narrow[1].Confirmed || state.Narrow[0].Confirmed {
		t.Fatalf("回退改写了未选择通道：%+v", state.Narrow)
	}
	// The OFF reply from this run's rollback remains valid; do not close PA2 twice.
	stopped := stopEngineTask(t, engine, plan.Targets)
	expectEngineFrame(
		t,
		device,
		1,
		0x21,
		"02 01 00",
	)
	writeDeviceFrame(t, device, 1, 0x21, nil)
	if err := engineTaskResult(t, stopped); err != nil {
		t.Fatal(err)
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
}

func TestOutputEngineRestoreAndCloseUnrecordedTargets(t *testing.T) {
	c, device := enginePipeController(t)
	engine := NewOutputEngine(c)
	targets := OutputTargets{Legacy: []int{1}, Narrow: []int{2}, Special: []int{5}}
	engine.RestoreTargets(targets)
	if state := c.GetState(); !state.OutputLocked || state.Legacy[0].EnableConfirmed || state.Narrow[1].Confirmed {
		t.Fatal("恢复目标没有保持为未知并锁定")
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
	stopped := stopEngineTask(t, engine, targets)
	expectEngineFrame(
		t,
		device,
		0xFF,
		0x2C,
		"01 01 02 00",
	)
	expectEngineFrame(
		t,
		device,
		1,
		0x21,
		"02 01 00",
	)
	expectEngineFrame(
		t,
		device,
		5,
		0x0D,
		"01 00",
	)
	writeDeviceFrame(t, device, 0xFF, 0x2C, nil)
	writeDeviceFrame(t, device, 1, 0x21, nil)
	writeDeviceFrame(t, device, 5, 0x0D, nil)
	if err := engineTaskResult(t, stopped); err != nil {
		t.Fatal(err)
	}
	if state := c.GetState(); state.OutputLocked || !ControllerOutputTargets(state).Empty() {
		t.Fatalf("关闭确认后仍有恢复目标：%+v", ControllerOutputTargets(state))
	}
}

func TestOutputEngineOfflineStopPreservesJournalTargets(t *testing.T) {
	t.Parallel()
	c := NewController()
	engine := NewOutputEngine(c)
	targets := OutputTargets{Legacy: []int{1}, Narrow: []int{2}, Special: []int{5, 6}}
	err := engine.Stop(context.Background(), targets)
	if !errors.Is(err, ErrOutputUnconfirmed) {
		t.Fatalf("离线时错误地报告关闭：%v", err)
	}
	if got := ControllerOutputTargets(c.GetState()); !reflect.DeepEqual(got, targets) {
		t.Fatalf("遗漏了日志中的可能开启目标：%+v", got)
	}
	if !c.GetState().OutputLocked {
		t.Fatal("离线恢复状态错误地解锁")
	}
}

func TestOutputEngineRejectedStopKeepsUnknownAndCanRetry(t *testing.T) {
	tests := []struct {
		name     string
		targets  OutputTargets
		address  byte
		function byte
		params   string
	}{
		{
			name:    "普通源",
			targets: OutputTargets{Legacy: []int{1}, Narrow: []int{}, Special: []int{}},
			address: 1, function: 0x21, params: "02 01 00",
		},
		{
			name:    "窄带",
			targets: OutputTargets{Legacy: []int{}, Narrow: []int{2}, Special: []int{}},
			address: 0xFF, function: 0x2C, params: "01 01 02 00",
		},
		{
			name:    "特殊源",
			targets: OutputTargets{Legacy: []int{}, Narrow: []int{}, Special: []int{5}},
			address: 5, function: 0x0D, params: "01 00",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c, device := enginePipeController(t)
			engine := NewOutputEngine(c)
			stopped := stopEngineTask(t, engine, test.targets)
			expectEngineFrame(
				t,
				device,
				test.address,
				test.function,
				test.params,
			)
			frame, err := protocol.BuildFrame(
				int(test.address),
				int(test.function),
				nil,
				1,
			)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := device.Write(frame); err != nil {
				t.Fatal(err)
			}
			if err := engineTaskResult(t, stopped); !errors.Is(err, ErrOutputUnconfirmed) {
				t.Fatalf("关闭失败没有报告未确认：%v", err)
			}
			if !c.GetState().OutputLocked || ControllerOutputTargets(c.GetState()).Empty() {
				t.Fatal("关闭拒绝后错误地清除了目标或解锁")
			}
			retried := stopEngineTask(t, engine, test.targets)
			expectEngineFrame(
				t,
				device,
				test.address,
				test.function,
				test.params,
			)
			writeDeviceFrame(
				t,
				device,
				int(test.address),
				int(test.function),
				nil,
			)
			if err := engineTaskResult(t, retried); err != nil {
				t.Fatal(err)
			}
			if c.GetState().OutputLocked {
				t.Fatal("重试关闭获得确认后仍被锁定")
			}
		})
	}
}

type engineWriteBarrierConn struct {
	net.Conn
	function  byte
	delivered chan<- struct{}
	release   <-chan struct{}
}

func (conn engineWriteBarrierConn) Write(data []byte) (int, error) {
	count, err := conn.Conn.Write(data)
	if err != nil || len(data) < 10 || data[3] != conn.function {
		return count, err
	}
	closingLegacy := conn.function == 0x21 && data[8] == 0
	closingNarrow := conn.function == 0x2C && data[9] == 0
	if closingLegacy || closingNarrow {
		return count, nil
	}
	conn.delivered <- struct{}{}
	<-conn.release
	return count, io.ErrUnexpectedEOF
}

func TestOutputEngineOldOFFCannotConfirmNewAmbiguousStart(t *testing.T) {
	tests := []struct {
		name          string
		request       OutputRequest
		address       byte
		startFunction byte
		startParams   string
		stopFunction  byte
		stopParams    string
		emptyTargets  bool
	}{
		{
			name: "普通源",
			request: OutputRequest{
				Kind: "waveform", Waveform: 52, DurationSeconds: 60, NarrowChannels: []int{},
				Noise: []LegacyFrequencyInput{{Address: 1, StartMHz: 860, StopMHz: 940}},
			},
			address: 1, startFunction: 0x21, startParams: "02 01 01",
			stopFunction: 0x21, stopParams: "02 01 00",
		},
		{
			name: "窄带",
			request: OutputRequest{
				Kind: "narrow", DurationSeconds: 60, NarrowChannels: []int{2},
			},
			address: 0xFF, startFunction: 0x2C, startParams: "01 01 02 01",
			stopFunction: 0x2C, stopParams: "01 01 02 00",
		},
		{
			name: "特殊源",
			request: OutputRequest{
				Kind: "waveform", Waveform: 49, CenterMHz: 6500,
				DurationSeconds: 60, NarrowChannels: []int{},
			},
			address: 5, startFunction: 0x31, startParams: "00 05 DC 00 00",
			stopFunction: 0x0D, stopParams: "01 00",
		},
		{
			name: "窄带默认关闭全部",
			request: OutputRequest{
				Kind: "narrow", DurationSeconds: 60, NarrowChannels: []int{2},
			},
			address: 0xFF, startFunction: 0x2C, startParams: "01 01 02 01",
			stopFunction: 0x2C, stopParams: "01 01 02 00", emptyTargets: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			delivered := make(chan struct{}, 1)
			release := make(chan struct{})
			c, device := enginePipeController(t, func(conn net.Conn) net.Conn {
				return engineWriteBarrierConn{
					Conn: conn, function: test.startFunction, delivered: delivered, release: release,
				}
			})
			releaseWrite := func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}
			t.Cleanup(releaseWrite)
			engine := NewOutputEngine(c)
			plan := enginePlan(t, test.request)
			priorClose := stopEngineTask(t, engine, plan.Targets)
			expectEngineFrame(
				t,
				device,
				test.address,
				test.stopFunction,
				test.stopParams,
			)
			writeDeviceFrame(
				t,
				device,
				int(test.address),
				int(test.stopFunction),
				nil,
			)
			if err := engineTaskResult(t, priorClose); err != nil {
				t.Fatal(err)
			}
			started := startEngineTask(t, engine, plan)
			if len(plan.Noise) > 0 {
				expectEngineFrame(
					t,
					device,
					1,
					0x28,
					"01 01 03 5C 03 AC",
				)
				writeDeviceFrame(t, device, 1, 0x28, []byte{0, 1, 0})
			}
			expectEngineFrame(
				t,
				device,
				test.address,
				test.startFunction,
				test.startParams,
			)
			select {
			case <-delivered:
			case <-time.After(time.Second):
				t.Fatal("没有到达整帧已发送但尚未登记的窗口")
			}
			state := c.GetState()
			if len(plan.Targets.Legacy) > 0 && state.Legacy[0].EnableConfirmed {
				t.Fatal("把上次普通源的关闭确认沿用到本次开启")
			}
			if len(plan.Targets.Narrow) > 0 && state.Narrow[1].Confirmed {
				t.Fatal("把上次窄带的关闭确认沿用到本次开启")
			}
			if len(plan.Targets.Special) > 0 && slices.Contains(state.RecentStops, "Signal05") {
				t.Fatal("把上次特殊源的关闭确认沿用到本次开启")
			}
			if !ControllerOutputTargets(state).Empty() {
				t.Fatal("首帧成功返回前不应伪造已登记开启状态")
			}
			stopTargets := plan.Targets
			if test.emptyTargets {
				stopTargets = emptyOutputTargets()
			}
			// Wait for Stop to capture the in-flight startup before releasing the
			// failed write. A nonblocking result check alone can run before Stop.
			canceled := make(chan struct{})
			engine.mu.Lock()
			cancel := engine.startup.cancel
			engine.startup.cancel = func() {
				cancel()
				close(canceled)
			}
			engine.mu.Unlock()
			stopped := stopEngineTask(t, engine, stopTargets)
			select {
			case <-canceled:
			case <-time.After(time.Second):
				t.Fatal("关闭流程未接管正在写入的启动任务")
			}
			engineTaskPending(t, stopped)
			releaseWrite()
			if err := engineTaskResult(t, started); err == nil {
				t.Fatal("没有报告被取消或写入未确认的开启")
			}
			if err := engineTaskResult(t, stopped); !errors.Is(err, ErrOutputUnconfirmed) {
				t.Fatalf("把上一次关闭应答当作本次已关闭：%v", err)
			}
			if got := ControllerOutputTargets(c.GetState()); !reflect.DeepEqual(got, plan.Targets) {
				t.Fatalf("未保留本次可能开启的目标：%+v", got)
			}
		})
	}
}

func TestOutputEngineRejectsMismatchedJournalTargets(t *testing.T) {
	t.Parallel()
	c := NewController()
	plan := engineNoisePlan(t, []int{})
	plan.Targets.Legacy = []int{2}
	err := NewOutputEngine(c).Start(context.Background(), plan)
	if err == nil || !strings.Contains(err.Error(), "持久化关闭目标不一致") {
		t.Fatalf("接受了与实际动作不一致的恢复日志：%v", err)
	}
	if c.GetState().Revision != 0 {
		t.Fatal("拒绝计划前产生了控制器副作用")
	}
}

type ambiguousEngineConn struct{ net.Conn }

func (conn ambiguousEngineConn) Write(data []byte) (int, error) {
	count, err := conn.Conn.Write(data)
	if err == nil && len(data) > 8 && data[3] == 0x21 && data[8] == 1 {
		return count, io.ErrUnexpectedEOF
	}
	return count, err
}

func TestOutputEngineAmbiguousWriteRetainsPossibleTargets(t *testing.T) {
	c, device := enginePipeController(t, func(conn net.Conn) net.Conn { return ambiguousEngineConn{Conn: conn} })
	engine := NewOutputEngine(c)
	plan := engineNoisePlan(t, []int{})
	started := startEngineTask(t, engine, plan)
	expectEngineFrame(
		t,
		device,
		1,
		0x28,
		"01 01 03 5C 03 AC",
	)
	writeDeviceFrame(t, device, 1, 0x28, []byte{0, 1, 0})
	// The whole enable frame reached the device, but the write reports an error.
	expectEngineFrame(
		t,
		device,
		1,
		0x21,
		"02 01 01",
	)
	if err := engineTaskResult(t, started); err == nil {
		t.Fatal("没有报告不确定的写入失败")
	}
	if !ControllerOutputTargets(c.GetState()).Empty() {
		t.Fatal("此场景应该尚未来得及登记普通开启目标")
	}
	err := engine.Stop(context.Background(), plan.Targets)
	if !errors.Is(err, ErrOutputUnconfirmed) || !slices.Equal(ControllerOutputTargets(c.GetState()).Legacy, []int{1}) {
		t.Fatalf("丢失了已可能到达设备的开启命令：%v，%+v", err, c.GetState())
	}
}
