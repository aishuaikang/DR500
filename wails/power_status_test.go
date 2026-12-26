package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dr500/protocol"
)

func powerStatusPayload(enabled bool, voltageMV, currentMA int) []byte {
	output := byte(0)
	if enabled {
		output = 1
	}
	return []byte{
		7, output, 0, 25,
		byte(voltageMV >> 8), byte(voltageMV), byte(currentMA >> 8), byte(currentMA),
		0x01, 0x2C, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
	}
}

func writePowerStatusAck(
	t *testing.T,
	device net.Conn,
	address int,
	ack byte,
	params []byte,
) {
	t.Helper()
	frame, err := protocol.BuildFrame(address, 0x13, params, int(ack))
	if err != nil {
		t.Fatal(err)
	}
	if err := device.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for len(frame) > 0 {
		count, err := device.Write(frame)
		if err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			t.Fatal("模拟功放应答写入没有进展")
		}
		frame = frame[count:]
	}
}

func beginPowerStatusQuery(t *testing.T, controller *Controller, device net.Conn, source int) {
	t.Helper()
	finished := make(chan error, 1)
	go func() {
		if source <= 4 {
			finished <- controller.LegacyStatusQuery(source)
		} else {
			finished <- controller.QuerySpecialPAStatus(source)
		}
	}()
	query := readDeviceFrame(t, device)
	if int(query.Address) != source || query.Function != 0x13 || len(query.Params) != 0 {
		t.Fatalf("功放查询报文错误：%s", query.Hex())
	}
	if err := engineTaskResult(t, finished); err != nil {
		t.Fatal(err)
	}
}

func confirmPowerStatus(
	t *testing.T,
	controller *Controller,
	device net.Conn,
	address int,
	payload []byte,
) PowerAmplifierState {
	t.Helper()
	beginPowerStatusQuery(t, controller, device, address)
	writePowerStatusAck(t, device, address, 0, payload)
	state := waitForState(t, controller, func(state Snapshot) bool {
		return state.PowerAmplifiers[address-1].QueryState == PowerQueryConfirmed
	})
	return state.PowerAmplifiers[address-1]
}

func assertPowerReading(t *testing.T, actual, previous PowerAmplifierState) {
	t.Helper()
	actual.QueryState, actual.QueryError = previous.QueryState, previous.QueryError
	if !reflect.DeepEqual(actual, previous) {
		t.Fatalf("历史实际测量被覆盖：当前 %+v，上次 %+v", actual, previous)
	}
}

func TestPowerStatusInitiallyUnknownAndSnapshotsAreOwned(t *testing.T) {
	c, device := enginePipeController(t)
	initial := c.GetState()
	if len(initial.PowerAmplifiers) != 4 {
		t.Fatalf("物理功放数量错误：%d", len(initial.PowerAmplifiers))
	}
	for index, state := range initial.PowerAmplifiers {
		address, kind, queryState := index+1, PowerKindWideband, PowerQueryStale
		noMeasurements := state.VoltageMV == nil && state.CurrentMA == nil && state.ElectricalPowerW == nil
		noRFStatus := state.RFPowerDBM == nil && state.OutputEnabled == nil && state.TemperatureC == nil
		noFaultStatus := state.FaultFlags == nil && state.HeartbeatCount == nil
		wantID := kind + "-" + string(rune('0'+address))
		identityMatches := state.Address == address && state.Kind == kind && state.ID == wantID
		if !identityMatches || !noMeasurements || !noRFStatus || !noFaultStatus {
			t.Fatalf("未收到实际应答就伪造了读数：%+v", state)
		}
		if state.QueryState != queryState || state.UpdatedAt != "" || state.Source != "" {
			t.Fatalf("初始化被当作实际测量：%+v", state)
		}
	}
	body, err := json.Marshal(initial.PowerAmplifiers[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"voltageMV":null`) || !strings.Contains(string(body), `"electricalPowerW":null`) {
		t.Fatalf("JSON没有明确区分未知与实际零值：%s", body)
	}
	actual := confirmPowerStatus(t, c, device, 1, powerStatusPayload(true, 5000, 250))
	snapshot := c.GetState()
	snapshot.PowerAmplifiers[0].Address = 99
	*snapshot.PowerAmplifiers[0].VoltageMV = 1
	*snapshot.PowerAmplifiers[0].CurrentMA = 1
	*snapshot.PowerAmplifiers[0].ElectricalPowerW = 999
	*snapshot.PowerAmplifiers[0].RFPowerDBM = 999
	*snapshot.PowerAmplifiers[0].OutputEnabled = false
	*snapshot.PowerAmplifiers[0].TemperatureC = -100
	*snapshot.PowerAmplifiers[0].FaultFlags = 99
	*snapshot.PowerAmplifiers[0].HeartbeatCount = 99
	if latest := c.GetState().PowerAmplifiers[0]; !reflect.DeepEqual(latest, actual) {
		t.Fatalf("读取方修改快照影响了控制器实际数据：%+v", latest)
	}
}

func TestPowerStatusMeasuresAfterOutputSwitch(t *testing.T) {
	c, device := enginePipeController(t)
	var previous PowerAmplifierState
	for _, enabled := range []bool{true, false} {
		c.InvalidatePowerReadings()
		if previous.Source == "actual" {
			stale := c.GetState().PowerAmplifiers[0]
			if stale.QueryState != PowerQueryStale {
				t.Fatalf("输出切换前读数没有失效：%+v", stale)
			}
			assertPowerReading(t, stale, previous)
		}
		finished := make(chan error, 1)
		go func() { finished <- c.BatchLegacyEnable([]int{1}, enabled) }()
		command := readDeviceFrame(t, device)
		if command.Address != 1 || command.Function != 0x21 {
			t.Fatalf("开关命令错误：%s", command.Hex())
		}
		if err := engineTaskResult(t, finished); err != nil {
			t.Fatal(err)
		}
		writeDeviceFrame(t, device, 1, 0x21, nil)
		waitForState(t, c, func(state Snapshot) bool {
			return state.Legacy[0].EnableConfirmed && state.Legacy[0].Enabled == enabled
		})
		beginPowerStatusQuery(t, c, device, 1)
		pending := c.GetState().PowerAmplifiers[0]
		if pending.QueryState != PowerQueryPending {
			t.Fatalf("查询开始没有标为pending：%+v", pending)
		}
		if previous.Source == "actual" {
			assertPowerReading(t, pending, previous)
		}
		voltageMV, currentMA := 5000, 250
		if !enabled {
			voltageMV, currentMA = 4800, 50
		}
		receivedAfter := time.Now()
		writePowerStatusAck(t, device, 1, 0, powerStatusPayload(enabled, voltageMV, currentMA))
		state := waitForState(t, c, func(state Snapshot) bool {
			return state.PowerAmplifiers[0].QueryState == PowerQueryConfirmed
		}).PowerAmplifiers[0]
		if *state.VoltageMV != voltageMV || *state.CurrentMA != currentMA || *state.OutputEnabled != enabled {
			t.Fatalf("新开关后的测量值错误：%+v", state)
		}
		wantW := float64(voltageMV) * float64(currentMA) / 1_000_000
		if math.Abs(*state.ElectricalPowerW-wantW) > 1e-12 || *state.RFPowerDBM != 30 {
			t.Fatalf("电功率与RF功率混淆或单位错误：%+v", state)
		}
		updatedAt, err := time.Parse(time.RFC3339Nano, state.UpdatedAt)
		if err != nil || updatedAt.Before(receivedAfter) || updatedAt.After(time.Now()) {
			t.Fatalf("更新时间不是当前匹配应答接收时间：%s/%v", state.UpdatedAt, err)
		}
		if state.Source != "actual" || state.QueryError != "" || *state.TemperatureC != 25 {
			t.Fatalf("新测量的来源或状态错误：%+v", state)
		}
		if !enabled && *state.ElectricalPowerW == 0 {
			t.Fatal("关闭后的非零实际耗电被伪造成了零")
		}
		previous = state
	}
}

type powerReplyBarrierConn struct {
	net.Conn
	delivered chan<- struct{}
	release   <-chan struct{}
}

func (conn powerReplyBarrierConn) Write(data []byte) (int, error) {
	count, err := conn.Conn.Write(data)
	if err == nil && len(data) >= 4 && data[3] == 0x13 {
		conn.delivered <- struct{}{}
		<-conn.release
	}
	return count, err
}

func TestPowerStatusFastReplyCannotMissPendingRegistration(t *testing.T) {
	delivered := make(chan struct{}, 1)
	release := make(chan struct{})
	c, device := enginePipeController(t, func(conn net.Conn) net.Conn {
		return powerReplyBarrierConn{Conn: conn, delivered: delivered, release: release}
	})
	releaseWrite := func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}
	t.Cleanup(releaseWrite)
	finished := make(chan error, 1)
	go func() { finished <- c.LegacyStatusQuery(2) }()
	query := readDeviceFrame(t, device)
	if query.Address != 2 || query.Function != 0x13 {
		t.Fatalf("查询报文错误：%s", query.Hex())
	}
	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("没有进入查询写入尚未返回的窗口")
	}
	if state := c.GetState().PowerAmplifiers[1]; state.QueryState != PowerQueryPending {
		t.Fatalf("查询写入前没有登记pending：%+v", state)
	}
	writePowerStatusAck(t, device, 2, 0, powerStatusPayload(true, 28000, 1500))
	releaseWrite()
	if err := engineTaskResult(t, finished); err != nil {
		t.Fatal(err)
	}
	state := waitForState(t, c, func(state Snapshot) bool {
		return state.PowerAmplifiers[1].QueryState == PowerQueryConfirmed
	}).PowerAmplifiers[1]
	if *state.ElectricalPowerW != 42 {
		t.Fatalf("快速应答被漏掉或换算错误：%+v", state)
	}
}

func TestPowerStatusErrorsTimeoutAndDisconnectRetainHistory(t *testing.T) {
	c, device := enginePipeController(t)
	actual := confirmPowerStatus(t, c, device, 1, powerStatusPayload(true, 5000, 250))
	for _, malformed := range []bool{false, true} {
		beginPowerStatusQuery(t, c, device, 1)
		ack, payload := byte(3), []byte(nil)
		if malformed {
			ack, payload = 0, make([]byte, 19)
		}
		writePowerStatusAck(t, device, 1, ack, payload)
		state := waitForState(t, c, func(state Snapshot) bool {
			return state.PowerAmplifiers[0].QueryState == PowerQueryError
		}).PowerAmplifiers[0]
		if state.QueryError == "" {
			t.Fatal("失败没有保留错误含义")
		}
		assertPowerReading(t, state, actual)
	}
	beginPowerStatusQuery(t, c, device, 1)
	writePowerStatusAck(t, device, 1, 0, nil)
	if state := c.GetState().PowerAmplifiers[0]; state.QueryState != PowerQueryPending {
		t.Fatalf("空回显消耗了查询：%+v", state)
	}
	c.mu.RLock()
	session := c.active
	c.mu.RUnlock()
	c.checkReplyTimeouts(session, time.Now().Add(replyTimeout+time.Second))
	timedOut := c.GetState().PowerAmplifiers[0]
	if timedOut.QueryState != PowerQueryError || !strings.Contains(timedOut.QueryError, "超时") {
		t.Fatalf("查询超时没有标error：%+v", timedOut)
	}
	assertPowerReading(t, timedOut, actual)
	c.onFrame(session, protocol.Frame{Address: 1, Function: 0x13, Params: powerStatusPayload(false, 1, 1)})
	if late := c.GetState().PowerAmplifiers[0]; !reflect.DeepEqual(late, timedOut) {
		t.Fatalf("超时后的旧应答覆盖了历史：%+v", late)
	}
	c.Disconnect()
	stale := c.GetState().PowerAmplifiers[0]
	if stale.QueryState != PowerQueryStale || stale.QueryError == "" {
		t.Fatalf("断线没有标为stale：%+v", stale)
	}
	assertPowerReading(t, stale, actual)
	c.onFrame(session, protocol.Frame{Address: 1, Function: 0x13, Params: powerStatusPayload(false, 1, 1)})
	if late := c.GetState().PowerAmplifiers[0]; !reflect.DeepEqual(late, stale) {
		t.Fatalf("旧会话改变了断线后的功放数据：%+v", late)
	}
}

func TestPowerStatusOnlyMatchingPhysicalRoutesUpdate(t *testing.T) {
	tests := []struct {
		source int
		pa     int
	}{
		{source: 5, pa: 4},
		{source: 6, pa: 1},
		{source: 6, pa: 2},
		{source: 6, pa: 3},
		{source: 6, pa: 4},
	}
	for _, test := range tests {
		t.Run(string(rune('0'+test.source))+"→"+string(rune('0'+test.pa)), func(t *testing.T) {
			c, device := enginePipeController(t)
			c.mu.Lock()
			c.addActiveOutputLocked(test.source, test.pa, 60)
			c.mu.Unlock()
			beginPowerStatusQuery(t, c, device, test.source)
			wrong := test.pa%4 + 1
			before := c.GetState()
			writePowerStatusAck(t, device, wrong, 0, powerStatusPayload(true, 9999, 9999))
			waitForState(t, c, func(state Snapshot) bool { return state.Revision > before.Revision })
			if got := c.GetState().PowerAmplifiers; !reflect.DeepEqual(got, before.PowerAmplifiers) {
				t.Fatalf("错误物理地址的应答更新了测量：%+v", got)
			}
			c.mu.RLock()
			session := c.active
			c.mu.RUnlock()
			c.onFrame(&connectionSession{}, protocol.Frame{
				Address: byte(test.pa), Function: 0x13, Params: powerStatusPayload(true, 9999, 9999),
			})
			if c.GetState().Revision != before.Revision+1 {
				t.Fatal("旧会话应答改变了当前pending查询")
			}
			writePowerStatusAck(t, device, test.pa, 0, powerStatusPayload(true, 5000, 250))
			state := waitForState(t, c, func(state Snapshot) bool {
				return state.PowerAmplifiers[test.pa-1].QueryState == PowerQueryConfirmed
			})
			if *state.PowerAmplifiers[test.pa-1].ElectricalPowerW != 1.25 {
				t.Fatalf("路由回来的测量值错误：%+v", state.PowerAmplifiers)
			}
			if !reflect.DeepEqual(state.Narrow, before.Narrow) || c.active != session {
				t.Fatal("物理功放测量伪造了窄带通道状态或替换了会话")
			}
		})
	}
}

func TestPowerStatusPhysicalPollingDeduplicatesPending(t *testing.T) {
	c, device := enginePipeController(t)
	beginPowerStatusQuery(t, c, device, 1)
	if err := c.LegacyStatusQuery(1); err != nil {
		t.Fatal(err)
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
	writePowerStatusAck(t, device, 1, 0, powerStatusPayload(false, 0, 0))
	zero := waitForState(t, c, func(state Snapshot) bool {
		return state.PowerAmplifiers[0].QueryState == PowerQueryConfirmed
	}).PowerAmplifiers[0]
	if zero.Source != "actual" || zero.UpdatedAt == "" || *zero.ElectricalPowerW != 0 {
		t.Fatalf("实际零值被当作未测量：%+v", zero)
	}
	beginPowerStatusQuery(t, c, device, 5)
	if err := c.LegacyStatusQuery(4); err != nil {
		t.Fatal(err)
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
	beginPowerStatusQuery(t, c, device, 5)
	writePowerStatusAck(t, device, 4, 0, powerStatusPayload(true, 5000, 250))
	state := waitForState(t, c, func(state Snapshot) bool {
		return state.PowerAmplifiers[3].Source == "actual"
	}).PowerAmplifiers[3]
	if state.QueryState != PowerQueryPending {
		t.Fatalf("仍有待确认查询时提前显示confirmed：%+v", state)
	}
	writePowerStatusAck(t, device, 4, 0, powerStatusPayload(true, 5000, 500))
	state = waitForState(t, c, func(state Snapshot) bool {
		return state.PowerAmplifiers[3].QueryState == PowerQueryConfirmed
	}).PowerAmplifiers[3]
	if *state.ElectricalPowerW != 2.5 {
		t.Fatalf("后续实际采样没有更新：%+v", state)
	}
}

func TestPowerStatusTransitionRetiresEarlierQuery(t *testing.T) {
	c, device := enginePipeController(t)
	actual := confirmPowerStatus(t, c, device, 2, powerStatusPayload(true, 28000, 1500))
	beginPowerStatusQuery(t, c, device, 2)
	c.InvalidatePowerReadings()
	stale := c.GetState().PowerAmplifiers[1]
	if stale.QueryState != PowerQueryStale {
		t.Fatalf("开始起停时旧测量没有标stale：%+v", stale)
	}
	assertPowerReading(t, stale, actual)
	c.mu.RLock()
	session := c.active
	c.mu.RUnlock()
	c.onFrame(session, protocol.Frame{Address: 2, Function: 0x13, Params: powerStatusPayload(false, 1, 1)})
	if late := c.GetState().PowerAmplifiers[1]; !reflect.DeepEqual(late, stale) {
		t.Fatalf("切换前的查询仍可覆盖测量：%+v", late)
	}
	fresh := confirmPowerStatus(t, c, device, 2, powerStatusPayload(false, 28000, 25))
	if *fresh.ElectricalPowerW != 0.7 || fresh.UpdatedAt == actual.UpdatedAt {
		t.Fatalf("切换后的新查询没有刷新：%+v", fresh)
	}
}

type powerStatusFailConn struct {
	net.Conn
	fail *atomic.Bool
}

func (conn powerStatusFailConn) Write(data []byte) (int, error) {
	if conn.fail.Load() && len(data) >= 4 && data[3] == 0x13 {
		return 0, io.ErrClosedPipe
	}
	return conn.Conn.Write(data)
}

func TestPowerStatusSendFailureAndOfflineQueryStayStale(t *testing.T) {
	var fail atomic.Bool
	c, device := enginePipeController(t, func(conn net.Conn) net.Conn {
		return powerStatusFailConn{Conn: conn, fail: &fail}
	})
	actual := confirmPowerStatus(t, c, device, 1, powerStatusPayload(true, 5000, 250))
	fail.Store(true)
	if err := c.LegacyStatusQuery(1); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("发送失败未向调用方报告：%v", err)
	}
	stale := c.GetState().PowerAmplifiers[0]
	if stale.QueryState != PowerQueryStale {
		t.Fatalf("发送失败后连接已断开，却仍显示有效测量：%+v", stale)
	}
	assertPowerReading(t, stale, actual)
	if err := c.LegacyStatusQuery(1); err == nil {
		t.Fatal("离线查询被当成成功")
	}
	stale = c.GetState().PowerAmplifiers[0]
	if stale.QueryState != PowerQueryStale {
		t.Fatalf("离线查询残留pending状态：%+v", stale)
	}
	assertPowerReading(t, stale, actual)
	c.mu.RLock()
	pending := len(c.pendingSpecialStatuses)
	c.mu.RUnlock()
	if pending != 0 {
		t.Fatalf("失败查询没有回收pending：%d", pending)
	}
}

func TestPowerStatusSignalViewsSharePhysicalReadingsAndOwnSnapshots(t *testing.T) {
	c, device := enginePipeController(t)
	initial := c.GetState()
	if len(initial.SignalPowers) != 6 {
		t.Fatalf("信号源功率视图数量错误：%d", len(initial.SignalPowers))
	}
	for index, signal := range initial.SignalPowers {
		if signal.Source != index+1 || signal.Name != "Signal0"+string(rune('1'+index)) {
			t.Fatalf("信号源身份错误：%+v", signal)
		}
		if index < 5 {
			pa := min(index+1, 4)
			if signal.PowerAmplifier == nil || *signal.PowerAmplifier != pa || signal.RouteState != "fixed" {
				t.Fatalf("固定信号源的功放映射错误：%+v", signal)
			}
			if signal.Reading == nil || !reflect.DeepEqual(*signal.Reading, initial.PowerAmplifiers[pa-1]) {
				t.Fatalf("固定源没有引用真实物理功放快照：%+v", signal)
			}
		} else if signal.PowerAmplifier != nil || signal.Reading != nil || signal.RouteState != "unknown" {
			t.Fatalf("未确认Signal06开启就推断了功放路由：%+v", signal)
		}
	}
	body, err := json.Marshal(initial.SignalPowers[5])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"powerAmplifier":null`) || !strings.Contains(string(body), `"reading":null`) {
		t.Fatalf("未知路由没有明确输出null：%s", body)
	}
	actual := confirmPowerStatus(t, c, device, 4, powerStatusPayload(true, 5000, 250))
	snapshot := c.GetState()
	for _, index := range []int{3, 4} {
		if !reflect.DeepEqual(*snapshot.SignalPowers[index].Reading, actual) {
			t.Fatalf("Signal04/05没有共享PA4的同一实际读数：%+v", snapshot.SignalPowers[index])
		}
	}
	*snapshot.SignalPowers[3].Reading.ElectricalPowerW = 999
	*snapshot.SignalPowers[3].PowerAmplifier = 1
	if *snapshot.SignalPowers[4].Reading.ElectricalPowerW != 1.25 || *snapshot.PowerAmplifiers[3].ElectricalPowerW != 1.25 {
		t.Fatal("Signal04与Signal05或物理缓存共享可修改指针")
	}
	*snapshot.SignalPowers[4].Reading.OutputEnabled = false
	if !*snapshot.PowerAmplifiers[3].OutputEnabled {
		t.Fatal("源视图修改了同一快照内的物理缓存")
	}
	latest := c.GetState()
	if !reflect.DeepEqual(*latest.SignalPowers[3].Reading, actual) || !reflect.DeepEqual(*latest.SignalPowers[4].Reading, actual) {
		t.Fatal("修改源视图影响了控制器实际读数")
	}
}

func beginSignal6PowerOutput(
	t *testing.T,
	c *Controller,
	device net.Conn,
	centerMHz int,
) {
	t.Helper()
	finished := make(chan error, 1)
	go func() {
		finished <- c.StartSpecial(SpecialRequest{
			Source: 6, Mode: 49, CenterMHz: centerMHz, DurationSeconds: 60,
		})
	}()
	for _, function := range []byte{0x90, 0x31} {
		command := readDeviceFrame(t, device)
		if command.Address != 6 || command.Function != function {
			t.Fatalf("Signal06开启序列错误：%s", command.Hex())
		}
	}
	if err := engineTaskResult(t, finished); err != nil {
		t.Fatal(err)
	}
}

func confirmSignal6PowerOutput(
	t *testing.T,
	c *Controller,
	device net.Conn,
	pa int,
) SignalPowerState {
	t.Helper()
	writeDeviceFrame(t, device, 6, 0x31, nil)
	query := readDeviceFrame(t, device)
	if query.Address != 6 || query.Function != 0x13 {
		t.Fatalf("Signal06开启ACK后未沿用自动功放查询：%s", query.Hex())
	}
	writePowerStatusAck(t, device, pa, 0, powerStatusPayload(true, 5000, 250))
	state := waitForState(t, c, func(state Snapshot) bool {
		signal := state.SignalPowers[5]
		return signal.RouteState == "active" && signal.PowerAmplifier != nil &&
			*signal.PowerAmplifier == pa && signal.Reading != nil && signal.Reading.QueryState == PowerQueryConfirmed
	})
	return state.SignalPowers[5]
}

func reconnectPowerTestPipe(t *testing.T, c *Controller) net.Conn {
	t.Helper()
	local, peer := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	session := &connectionSession{
		ctx: ctx, cancel: cancel, conn: local, connectedAt: time.Now(),
		heartbeatChanged: make(chan struct{}, 1), done: make(chan struct{}),
	}
	c.mu.Lock()
	c.active, c.intent = session, &connectionIntent{ctx: ctx, cancel: cancel}
	c.state.Connection.Phase, c.state.Connection.Status = "connected", "connected"
	c.mu.Unlock()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		c.readLoop(session)
	}()
	t.Cleanup(func() {
		c.Disconnect()
		cancel()
		local.Close()
		peer.Close()
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Error("重连模拟设备读取线程没有退出")
		}
	})
	return peer
}

func TestPowerStatusSignal6ConfirmedRouteSurvivesStopAndConnectionLoss(t *testing.T) {
	c, device := enginePipeController(t)
	beginSignal6PowerOutput(t, c, device, 1500)
	if pending := c.GetState().SignalPowers[5]; pending.RouteState != "unknown" || pending.Reading != nil {
		t.Fatalf("开启应答前推断了Signal06路由：%+v", pending)
	}
	active := confirmSignal6PowerOutput(t, c, device, 2)
	if *active.Reading.ElectricalPowerW != 1.25 {
		t.Fatalf("Signal06没有展示已确认PA2读数：%+v", active)
	}
	c.InvalidatePowerReadings()
	finished := make(chan error, 1)
	go func() { finished <- c.StopSpecial(6) }()
	command := readDeviceFrame(t, device)
	if command.Address != 6 || command.Function != 0x0D {
		t.Fatalf("Signal06关闭帧错误：%s", command.Hex())
	}
	if err := engineTaskResult(t, finished); err != nil {
		t.Fatal(err)
	}
	writeDeviceFrame(t, device, 6, 0x0D, nil)
	closed := waitForState(t, c, func(state Snapshot) bool {
		return state.SignalPowers[5].RouteState == "last-known"
	}).SignalPowers[5]
	if *closed.PowerAmplifier != 2 || closed.Reading.QueryState != PowerQueryStale {
		t.Fatalf("关闭后未保留最后确认路由和历史测量：%+v", closed)
	}
	beginSignal6PowerOutput(t, c, device, 3500)
	if pending := c.GetState().SignalPowers[5]; pending.RouteState != "last-known" || *pending.PowerAmplifier != 2 {
		t.Fatalf("新开启ACK前用草稿替换了最后确认路由：%+v", pending)
	}
	confirmSignal6PowerOutput(t, c, device, 3)
	c.mu.RLock()
	oldSession := c.active
	c.mu.RUnlock()
	c.Disconnect()
	disconnected := c.GetState().SignalPowers[5]
	if disconnected.RouteState != "last-known" || *disconnected.PowerAmplifier != 3 || disconnected.Reading.QueryState != PowerQueryStale {
		t.Fatalf("断线没有保留最后确认的PA3历史：%+v", disconnected)
	}
	freshDevice := reconnectPowerTestPipe(t, c)
	beginPowerStatusQuery(t, c, freshDevice, 3)
	before := c.GetState()
	c.onFrame(oldSession, protocol.Frame{Address: 6, Function: 0x31})
	c.onFrame(oldSession, protocol.Frame{Address: 3, Function: 0x13, Params: powerStatusPayload(true, 9999, 9999)})
	if after := c.GetState(); after.Revision != before.Revision || !reflect.DeepEqual(after.SignalPowers, before.SignalPowers) {
		t.Fatal("旧连接应答改变了新连接的源路由或测量")
	}
	writePowerStatusAck(t, freshDevice, 3, 0, powerStatusPayload(false, 4800, 50))
	fresh := waitForState(t, c, func(state Snapshot) bool {
		return state.SignalPowers[5].Reading.QueryState == PowerQueryConfirmed
	}).SignalPowers[5]
	if fresh.RouteState != "last-known" || *fresh.PowerAmplifier != 3 || *fresh.Reading.ElectricalPowerW != 0.24 {
		t.Fatalf("新物理读数没有同步到最后确认路由视图：%+v", fresh)
	}
}

func TestPowerStatusRejectedSignal6StartDoesNotInventRoute(t *testing.T) {
	c, device := enginePipeController(t)
	beginSignal6PowerOutput(t, c, device, 4500)
	c.mu.RLock()
	session := c.active
	c.mu.RUnlock()
	c.onFrame(session, protocol.Frame{Address: 6, Function: 0x31, Ack: 3})
	state := c.GetState().SignalPowers[5]
	if state.RouteState != "unknown" || state.PowerAmplifier != nil || state.Reading != nil {
		t.Fatalf("设备拒绝开启仍记住了未确认的路由：%+v", state)
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
}

func TestPowerStatusPhysicalAddressGuardsRejectSignalSourceNumbers(t *testing.T) {
	c, device := enginePipeController(t)
	before := c.GetState().PowerAmplifiers
	for _, address := range []int{0, 5, 6} {
		if err := c.LegacyStatusQuery(address); err == nil {
			t.Fatalf("宽带查询接受了非宽带地址：%d", address)
		}
		c.commandMu.Lock()
		err := c.sendPAStatusQueryLocked(powerQueryRequest{source: 5, pa: address, description: "非法功放地址"})
		c.commandMu.Unlock()
		if err == nil {
			t.Fatalf("宽带查询内部接受了非物理功放地址：%d", address)
		}
	}
	expectOutputQuiet(t, device, 30*time.Millisecond)
	status, err := protocol.ParsePAStatusPayload(powerStatusPayload(true, 5000, 250))
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	for _, address := range []int{-1, 0, 5, 6, 7} {
		c.acceptPowerStatusLocked(address, status)
		c.failPowerQueryLocked(pendingPAQuery{source: 5, pa: address}, "非法地址应答")
	}
	c.pendingSpecialStatuses = []pendingPAQuery{{source: 5, pa: 5}, {source: 6, pa: 6}}
	c.removePendingSpecialStatusLocked(5)
	c.removePendingSpecialStatusLocked(6)
	c.mu.Unlock()
	if states := c.GetState().PowerAmplifiers; !reflect.DeepEqual(states, before) {
		t.Fatalf("非物理地址越界影响了实际功放状态：%+v", states)
	}
}

func TestPowerStatusPlanDurationBounds(t *testing.T) {
	t.Parallel()
	requests := []OutputRequest{{Kind: "narrow", NarrowChannels: []int{2}}}
	for _, waveform := range []int{49, 50, 51, 40, 52} {
		requests = append(requests, OutputRequest{
			Kind: "waveform", Waveform: waveform, CenterMHz: 500, OffsetKHz: 200,
			NarrowChannels: []int{}, FrequenciesText: "500,510", BandwidthsText: "2,2",
			Noise: []LegacyFrequencyInput{{Address: 1, StartMHz: 860, StopMHz: 940}},
		})
	}
	for _, name := range []string{"aimed", "barrage", "sweep", "comb"} {
		requests = append(requests, OutputRequest{
			Kind: "defense", Name: name, CenterMHz: 500, NarrowChannels: []int{},
			FrequenciesText: "500,510", BandwidthsText: "2,2",
		})
	}
	for _, request := range requests {
		for _, duration := range []int{9, 10, 120, 121} {
			request.DurationSeconds = duration
			_, err := PlanOutput(request)
			valid := duration >= 10 && duration <= 120
			if valid != (err == nil) {
				t.Errorf("%s/%s/%d 时长%d边界错误：%v", request.Kind, request.Name, request.Waveform, duration, err)
			}
		}
	}
}
