package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"
)

const interfaceTestToken = "test-only-access-token"

type interfaceTestRig struct {
	service    *InterfaceService
	controller *Controller
	device     net.Conn
	dir        string
	close      func()
}

func newInterfaceTestRig(t *testing.T, dir string) *interfaceTestRig {
	t.Helper()
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	if dir == "" {
		dir = t.TempDir()
	}
	path := filepath.Join(dir, "interfaces.json")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		settings := defaultInterfaceSettings()
		settings.TCP.Token = interfaceTestToken
		settings.PollIntervalSeconds = 300
		if err := writeInterfaceJSON(path, settings); err != nil {
			t.Fatal(err)
		}
	}
	controller, device := enginePipeController(t)
	service := newInterfaceService(controller, dir)
	if service.store == nil || service.configError != "" {
		t.Fatalf("协调层初始化失败：%s / %s", service.storageError, service.configError)
	}
	rig := &interfaceTestRig{service: service, controller: controller, device: device, dir: dir}
	rig.close = sync.OnceFunc(func() {
		_ = device.Close()
		service.close()
	})
	t.Cleanup(rig.close)
	service.start()
	return rig
}

type interfaceTestClient struct {
	service   *InterfaceService
	peer      RemotePeer
	sessionID string
	messages  chan APIMessage
	sequence  atomic.Uint64
}

func newInterfaceTestClient(t *testing.T, service *InterfaceService, transport, clientID string, own bool) *interfaceTestClient {
	t.Helper()
	client := &interfaceTestClient{service: service, messages: make(chan APIMessage, 256)}
	client.peer = RemotePeer{Transport: transport, ID: transport + "/" + clientID, ClientID: clientID}
	client.peer.Send = func(message APIMessage) error {
		select {
		case client.messages <- message:
			return nil
		default:
			return errors.New("test client queue is full")
		}
	}
	reply := client.call(t, "session.open", map[string]string{"token": interfaceTestToken})
	if reply.Code != "OK" {
		t.Fatalf("会话建立失败：%+v", reply)
	}
	data, ok := reply.Data.(map[string]any)
	if !ok {
		t.Fatalf("会话应答无效：%+v", reply)
	}
	client.sessionID, ok = data["sessionId"].(string)
	if !ok || client.sessionID == "" {
		t.Fatalf("会话标识无效：%+v", reply)
	}
	if own {
		if reply := client.call(t, "control.acquire", struct{}{}); reply.Code != "OK" {
			t.Fatalf("申请控制权失败：%+v", reply)
		}
	}
	return client
}

func (client *interfaceTestClient) request(t *testing.T, method string, params any) RemoteRequest {
	t.Helper()
	encoded, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return RemoteRequest{
		Version: 1, Type: "request", ID: fmt.Sprintf("request-%d", client.sequence.Add(1)),
		ClientID: client.peer.ClientID, SessionID: client.sessionID, Method: method,
		ExpiresAt: time.Now().Add(4 * time.Second), Params: encoded,
	}
}

func (client *interfaceTestClient) call(t *testing.T, method string, params any) APIMessage {
	t.Helper()
	return client.service.handleRemote(client.peer, client.request(t, method, params))
}

func interfaceTestNarrowRequest() OutputRequest {
	return OutputRequest{Kind: "narrow", DurationSeconds: 60, NarrowChannels: []int{1}}
}

func waitInterfaceState(t *testing.T, service *InterfaceService, match func(InterfaceState) bool) InterfaceState {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		state := service.GetInterfaceState()
		if match(state) {
			return state
		}
		select {
		case <-timer.C:
			t.Fatalf("协调层状态未达到预期：run=%+v owner=%+v storage=%s", state.Run, state.Owner, state.StorageError)
		case <-ticker.C:
		}
	}
}

func waitInterfaceMessage(t *testing.T, messages <-chan APIMessage, match func(APIMessage) bool) APIMessage {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case message := <-messages:
			if match(message) {
				return message
			}
		case <-timer.C:
			t.Fatal("未收到协调层应答")
		}
	}
}

func startInterfaceNarrow(t *testing.T, rig *interfaceTestRig, client *interfaceTestClient) (RemoteRequest, APIMessage) {
	t.Helper()
	request := client.request(t, "output.start", interfaceTestNarrowRequest())
	reply := rig.service.handleRemote(client.peer, request)
	if reply.Type != "accepted" || reply.Code != "OK" {
		t.Fatalf("未受理启动：%+v", reply)
	}
	// No ACK is possible yet: the device side of net.Pipe has not read ON.
	pending := rig.service.handleRemote(client.peer, request)
	if pending.Type != "accepted" || pending.OperationID != reply.OperationID || pending.RunID != reply.RunID {
		t.Fatalf("执行中的重复请求另建了输出任务：%+v", pending)
	}
	expectEngineFrame(t, rig.device, 0xFF, 0x2C, "01 01 01 01")
	// The intent must already exist on disk when the first ON reaches hardware.
	data, err := os.ReadFile(filepath.Join(rig.dir, "interface-tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var journal interfaceJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatal(err)
	}
	operation, exists := journal.Operations[operationKey(request.ClientID, request.ID)]
	if !exists || journal.Run == nil || journal.Run.ID != reply.RunID || operation.RunID != reply.RunID {
		t.Fatalf("ON先于完整启动意图落盘：%s", data)
	}
	if rig.service.GetInterfaceState().Run.Phase != "starting" {
		t.Fatal("设备未应答就报告启动成功")
	}
	writeDeviceFrame(t, rig.device, 0xFF, 0x2C, nil)
	result := waitInterfaceMessage(t, client.messages, func(message APIMessage) bool {
		return message.Type == "result" && message.ID == request.ID
	})
	if result.Code != "OK" || result.OperationID != reply.OperationID {
		t.Fatalf("启动未得到设备确认：%+v", result)
	}
	waitInterfaceState(t, rig.service, func(state InterfaceState) bool { return state.Run != nil && state.Run.Phase == "running" })
	acknowledgeInterfacePowerRefresh(t, rig, true)
	return request, reply
}

func acknowledgeInterfaceStop(t *testing.T, rig *interfaceTestRig) {
	t.Helper()
	expectEngineFrame(t, rig.device, 0xFF, 0x2C, "01 01 01 00")
	if state := rig.service.GetInterfaceState(); state.Run == nil || state.Run.Phase != "stopping" {
		t.Fatalf("关闭尚未确认时状态错误：%+v", state.Run)
	}
	writeDeviceFrame(t, rig.device, 0xFF, 0x2C, nil)
	waitInterfaceState(t, rig.service, func(state InterfaceState) bool {
		return state.Run != nil && state.Run.Phase == "stopped" && !state.Device.OutputLocked
	})
	state := rig.controller.GetState()
	if state.Narrow[0].Enabled || !state.Narrow[0].Confirmed {
		t.Fatalf("未取得真实关闭确认：%+v", state.Narrow[0])
	}
	acknowledgeInterfacePowerRefresh(t, rig, false)
}

func acknowledgeInterfacePowerRefresh(t *testing.T, rig *interfaceTestRig, enabled bool) {
	t.Helper()
	seen := map[byte]bool{}
	for range 4 {
		frame := readDeviceFrame(t, rig.device)
		if frame.Function != 0x13 || frame.Address < 1 || frame.Address > 4 || frame.Ack != 0 || len(frame.Params) != 0 || seen[frame.Address] {
			t.Fatalf("预期四路宽带功放查询，收到其他命令或重复地址：%s", frame.Hex())
		}
		seen[frame.Address] = true
		currentMA := 100 // A closed amplifier can still draw standby current.
		params := make([]byte, 20)
		params[0], params[3] = byte(10+frame.Address), 30
		if enabled {
			params[1] = 1
			currentMA = 1000 * int(frame.Address)
		}
		binary.BigEndian.PutUint16(params[4:6], 28000)
		binary.BigEndian.PutUint16(params[6:8], uint16(currentMA))
		binary.BigEndian.PutUint16(params[8:10], 300) // Independent RF value: 30.0 dBm.
		writeDeviceFrame(t, rig.device, int(frame.Address), 0x13, params)
	}
	waitInterfaceState(t, rig.service, func(state InterfaceState) bool {
		if len(state.Device.PowerAmplifiers) != 4 {
			return false
		}
		for _, amplifier := range state.Device.PowerAmplifiers {
			if amplifier.QueryState != "confirmed" || amplifier.UpdatedAt == "" || amplifier.ElectricalPowerW == nil {
				return false
			}
		}
		return true
	})
}

type interfaceWirePower struct {
	ID               string   `json:"id"`
	Kind             string   `json:"kind"`
	Address          int      `json:"address"`
	VoltageMV        *int     `json:"voltageMV"`
	CurrentMA        *int     `json:"currentMA"`
	ElectricalPowerW *float64 `json:"electricalPowerW"`
	RFPowerDBM       *float64 `json:"rfPowerDBM"`
	OutputEnabled    *bool    `json:"outputEnabled"`
	TemperatureC     *int     `json:"temperatureC"`
	FaultFlags       *int     `json:"faultFlags"`
	FaultText        string   `json:"faultText"`
	HeartbeatCount   *int     `json:"heartbeatCount"`
	UpdatedAt        string   `json:"updatedAt"`
	QueryState       string   `json:"queryState"`
	QueryError       string   `json:"queryError"`
	Source           string   `json:"source"`
}

func interfaceReportedPower(t *testing.T, client *interfaceTestClient) []interfaceWirePower {
	t.Helper()
	reply := client.call(t, "state.get", struct{}{})
	if reply.Code != "OK" {
		t.Fatalf("状态查询失败：%+v", reply)
	}
	encoded, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	// Decode literal wire field names independently of the production DTO.
	var wire struct {
		Data struct {
			Device struct {
				PowerAmplifiers []interfaceWirePower `json:"powerAmplifiers"`
			} `json:"device"`
		} `json:"data"`
	}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	assertInterfacePowerIdentities(t, wire.Data.Device.PowerAmplifiers)
	return wire.Data.Device.PowerAmplifiers
}

func assertInterfacePowerIdentities(t *testing.T, amplifiers []interfaceWirePower) {
	t.Helper()
	if len(amplifiers) != 4 {
		t.Fatalf("对外状态未包含4路物理功放：%+v", amplifiers)
	}
	for index, amplifier := range amplifiers {
		kind, address := "wideband", index+1
		if amplifier.ID != fmt.Sprintf("%s-%d", kind, address) || amplifier.Kind != kind || amplifier.Address != address {
			t.Fatalf("功放跨类型身份混淆：%+v", amplifier)
		}
	}
}

type interfaceWireSignalPower struct {
	Source         int                 `json:"source"`
	Name           string              `json:"name"`
	PowerAmplifier *int                `json:"powerAmplifier"`
	RouteState     string              `json:"routeState"`
	Reading        *interfaceWirePower `json:"reading"`
}

func interfaceReportedSignalPower(t *testing.T, client *interfaceTestClient, amplifiers []interfaceWirePower) []interfaceWireSignalPower {
	t.Helper()
	reply := client.call(t, "state.get", struct{}{})
	encoded, err := json.Marshal(reply)
	if err != nil || reply.Code != "OK" {
		t.Fatalf("查询六源功率视图失败：%+v / %v", reply, err)
	}
	var wire struct {
		Data struct {
			Device struct {
				SignalPowers []interfaceWireSignalPower `json:"signalPowers"`
			} `json:"device"`
		} `json:"data"`
	}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	signals := wire.Data.Device.SignalPowers
	if len(signals) != 6 {
		t.Fatalf("未返回六个数字信号源功率视图：%s", encoded)
	}
	for index, signal := range signals {
		if signal.Source != index+1 || signal.Name != fmt.Sprintf("Signal%02d", index+1) {
			t.Fatalf("信号源视图身份错误：%+v", signal)
		}
		if index >= 5 {
			continue
		}
		pa := min(index+1, 4)
		if signal.RouteState != "fixed" || signal.PowerAmplifier == nil || *signal.PowerAmplifier != pa || signal.Reading == nil {
			t.Fatalf("固定信号源功放映射错误：%+v", signal)
		}
		got, _ := json.Marshal(signal.Reading)
		want, _ := json.Marshal(amplifiers[pa-1])
		if string(got) != string(want) {
			t.Fatalf("信号源视图未使用对应物理PA的同一次实际读数：source=%d got=%s want=%s", signal.Source, got, want)
		}
	}
	return signals
}

func TestInterfaceSessionHeartbeatAndControlOwnership(t *testing.T) {
	for _, transport := range []string{"tcp", "mqtt"} {
		t.Run(transport, func(t *testing.T) {
			rig := newInterfaceTestRig(t, "")
			owner := newInterfaceTestClient(t, rig.service, transport, "owner", true)
			observer := newInterfaceTestClient(t, rig.service, transport, "observer", false)
			if transport == "tcp" {
				if reply := owner.call(t, "session.open", map[string]string{"token": "incorrect-token"}); reply.Code != "UNAUTHENTICATED" {
					t.Fatalf("TCP接受了错误访问口令：%+v", reply)
				}
			}
			if reply := observer.call(t, "control.acquire", struct{}{}); reply.Code != "NOT_OWNER" {
				t.Fatalf("另一个会话夺取了控制权：%+v", reply)
			}
			heartbeat := owner.request(t, "session.heartbeat", map[string]int{"seq": 1})
			if reply := rig.service.handleRemote(owner.peer, heartbeat); reply.Code != "OK" {
				t.Fatalf("有效心跳被拒绝：%+v", reply)
			}
			before := rig.service.GetInterfaceState().Owner.LastHeartbeatAt
			for _, test := range []struct {
				name   string
				seq    int
				expiry time.Time
			}{
				{name: "duplicate", seq: 1, expiry: time.Now().Add(time.Second)},
				{name: "old-sequence", seq: 0, expiry: time.Now().Add(time.Second)},
				{name: "expired", seq: 2, expiry: time.Now().Add(-time.Second)},
				{name: "excessive-validity", seq: 2, expiry: time.Now().Add(time.Hour)},
			} {
				t.Run(test.name, func(t *testing.T) {
					request := owner.request(t, "session.heartbeat", map[string]int{"seq": test.seq})
					request.ExpiresAt = test.expiry
					if reply := rig.service.handleRemote(owner.peer, request); reply.Code != "EXPIRED" {
						t.Fatalf("无效心跳延长了控制租约：%+v", reply)
					}
					if after := rig.service.GetInterfaceState().Owner.LastHeartbeatAt; after != before {
						t.Fatalf("拒绝的心跳仍改变续期时间：%s -> %s", before, after)
					}
				})
			}
			if reply := owner.call(t, "session.heartbeat", map[string]int{"seq": 2}); reply.Code != "OK" {
				t.Fatalf("后续递增心跳被拒绝：%+v", reply)
			}
			forged := owner.peer
			forged.ID = "different-connection"
			if reply := rig.service.handleRemote(forged, owner.request(t, "state.get", struct{}{})); reply.Code != "SESSION_EXPIRED" {
				t.Fatalf("会话可从另一连接复用：%+v", reply)
			}
			if reply := owner.call(t, "control.release", struct{}{}); reply.Code != "OK" {
				t.Fatalf("空闲控制权无法释放：%+v", reply)
			}
			if reply := observer.call(t, "control.acquire", struct{}{}); reply.Code != "OK" {
				t.Fatalf("释放后无法取得控制权：%+v", reply)
			}
			rig.service.expireSessions(time.Now().Add(7 * time.Second))
			if reply := observer.call(t, "session.heartbeat", map[string]int{"seq": 99}); reply.Code != "SESSION_EXPIRED" {
				t.Fatalf("过期会话被心跳恢复：%+v", reply)
			}
			if state := rig.service.GetInterfaceState(); state.Owner != nil || len(state.Clients) != 0 {
				t.Fatalf("过期会话仍保留控制资格：%+v", state.Clients)
			}
		})
	}
}

func TestInterfaceObserverDisconnectAndLocalStop(t *testing.T) {
	rig := newInterfaceTestRig(t, "")
	owner := newInterfaceTestClient(t, rig.service, "tcp", "owner", true)
	observer := newInterfaceTestClient(t, rig.service, "mqtt", "observer", false)
	startInterfaceNarrow(t, rig, owner)
	rig.service.peerDisconnected(observer.peer.Transport, observer.peer.ID, "观察端断开")
	expectOutputQuiet(t, rig.device, 30*time.Millisecond)
	if state := rig.service.GetInterfaceState(); state.Owner == nil || state.Owner.ClientID != "owner" || state.Run.Phase != "running" {
		t.Fatalf("观察端断开影响了控制者输出：owner=%+v run=%+v", state.Owner, state.Run)
	}
	if reply, err := rig.service.StopOutput(); err != nil || reply.Type != "accepted" {
		t.Fatalf("本地关闭被上级控制权阻止：%+v / %v", reply, err)
	}
	acknowledgeInterfaceStop(t, rig)
	if rig.service.GetInterfaceState().Owner != nil {
		t.Fatal("本地接管关闭后仍保留远程控制权")
	}
}

func TestInterfaceOwnerLossAutomaticallyClosesOutput(t *testing.T) {
	for _, test := range []struct {
		name      string
		transport string
		timeout   bool
	}{
		{name: "tcp-disconnected", transport: "tcp"},
		{name: "mqtt-disconnected", transport: "mqtt"},
		{name: "tcp-heartbeat-timeout", transport: "tcp", timeout: true},
		{name: "mqtt-heartbeat-timeout", transport: "mqtt", timeout: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newInterfaceTestRig(t, "")
			owner := newInterfaceTestClient(t, rig.service, test.transport, "owner", true)
			startInterfaceNarrow(t, rig, owner)
			if test.timeout {
				rig.service.expireSessions(time.Now().Add(7 * time.Second))
			} else {
				rig.service.peerDisconnected(owner.peer.Transport, owner.peer.ID, "上级控制链路中断")
			}
			acknowledgeInterfaceStop(t, rig)
			if state := rig.service.GetInterfaceState(); state.Owner != nil || len(state.Clients) != 0 {
				t.Fatalf("失联会话仍有控制权：%+v", state.Owner)
			}
			if reply := owner.call(t, "output.start", interfaceTestNarrowRequest()); reply.Code != "SESSION_EXPIRED" {
				t.Fatalf("失联的旧会话重新开启了输出：%+v", reply)
			}
			expectOutputQuiet(t, rig.device, 20*time.Millisecond)
		})
	}
}

func TestInterfaceOwnerLossDuringCommitCannotEnable(t *testing.T) {
	for _, transport := range []string{"tcp", "mqtt"} {
		t.Run(transport, func(t *testing.T) {
			rig := newInterfaceTestRig(t, "")
			owner := newInterfaceTestClient(t, rig.service, transport, "owner", true)
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(unblock)
			once := sync.Once{}
			rig.service.store.beforeWrite = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			request := owner.request(t, "output.start", interfaceTestNarrowRequest())
			finished := make(chan APIMessage, 1)
			go func() { finished <- rig.service.handleRemote(owner.peer, request) }()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("未进入启动意图持久化")
			}
			expectOutputQuiet(t, rig.device, 20*time.Millisecond)
			rig.service.peerDisconnected(owner.peer.Transport, owner.peer.ID, "持久化期间上级断开")
			unblock()
			reply := waitInterfaceMessage(t, finished, func(message APIMessage) bool { return true })
			if reply.Type != "accepted" {
				t.Fatalf("持久化后的启动意图应留作取消和关闭记录：%+v", reply)
			}
			// Even a never-confirmed ON must be followed by a defensive OFF.
			acknowledgeInterfaceStop(t, rig)
			expectOutputQuiet(t, rig.device, 30*time.Millisecond)
		})
	}
}

func TestInterfaceStorageFailureDoesNotEnable(t *testing.T) {
	rig := newInterfaceTestRig(t, "")
	owner := newInterfaceTestClient(t, rig.service, "tcp", "owner", true)
	blocker := filepath.Join(rig.dir, "regular-file")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	rig.service.store.path = filepath.Join(blocker, "interface-tasks.json")
	reply := owner.call(t, "output.start", interfaceTestNarrowRequest())
	if reply.Code != "STORAGE_ERROR" || reply.Type != "response" {
		t.Fatalf("存储失败仍受理开启：%+v", reply)
	}
	expectOutputQuiet(t, rig.device, 30*time.Millisecond)
	if state := rig.service.GetInterfaceState(); state.Run != nil || state.StorageError == "" || state.Device.OutputLocked {
		t.Fatalf("存储失败后残留虚假的输出任务：run=%+v error=%s", state.Run, state.StorageError)
	}
}

func TestInterfacePowerReadbackInBothProtocols(t *testing.T) {
	for _, transport := range []string{"tcp", "mqtt"} {
		t.Run(transport, func(t *testing.T) {
			rig := newInterfaceTestRig(t, "")
			client := newInterfaceTestClient(t, rig.service, transport, "owner", true)
			initial := interfaceReportedPower(t, client)
			signals := interfaceReportedSignalPower(t, client, initial)
			if signal6 := signals[5]; signal6.RouteState != "unknown" || signal6.PowerAmplifier != nil || signal6.Reading != nil {
				t.Fatalf("从未确认开启的Signal06猜测了路由或电功率：%+v", signal6)
			}
			for index, amplifier := range initial {
				if amplifier.Address != index+1 || amplifier.VoltageMV != nil || amplifier.CurrentMA != nil || amplifier.ElectricalPowerW != nil || amplifier.RFPowerDBM != nil || amplifier.OutputEnabled != nil || amplifier.UpdatedAt != "" || amplifier.Source != "" || amplifier.QueryState != "stale" {
					t.Fatalf("未查询的功放伪报了有效零值：%+v", amplifier)
				}
			}
			startInterfaceNarrow(t, rig, client)
			on := interfaceReportedPower(t, client)
			signals = interfaceReportedSignalPower(t, client, on)
			if signal6 := signals[5]; signal6.RouteState != "unknown" || signal6.PowerAmplifier != nil || signal6.Reading != nil {
				t.Fatalf("窄带开关或其他PA读回错误建立了Signal06路由：%+v", signal6)
			}
			for index, amplifier := range on {
				if amplifier.Address != index+1 || amplifier.VoltageMV == nil || *amplifier.VoltageMV != 28000 || amplifier.CurrentMA == nil || *amplifier.CurrentMA != 1000*(index+1) || amplifier.ElectricalPowerW == nil || math.Abs(*amplifier.ElectricalPowerW-28*float64(index+1)) > 1e-9 {
					t.Fatalf("功放电压、电流、电功率未独立按地址上报：%+v", amplifier)
				}
				if amplifier.RFPowerDBM == nil || *amplifier.RFPowerDBM != 30 || amplifier.OutputEnabled == nil || !*amplifier.OutputEnabled || amplifier.QueryState != "confirmed" || amplifier.Source != "actual" {
					t.Fatalf("RF功率与电功率混淆，或缺失读回依据：%+v", amplifier)
				}
				if _, err := time.Parse(time.RFC3339Nano, amplifier.UpdatedAt); err != nil {
					t.Fatalf("功放读回时间无效：%+v / %v", amplifier, err)
				}
			}
			stop := client.call(t, "output.stop", struct{}{})
			if stop.Type != "accepted" || stop.Code != "OK" {
				t.Fatalf("远程关闭没有受理：%+v", stop)
			}
			acknowledgeInterfaceStop(t, rig)
			off := interfaceReportedPower(t, client)
			interfaceReportedSignalPower(t, client, off)
			for index, amplifier := range off {
				if amplifier.Address != index+1 || amplifier.VoltageMV == nil || *amplifier.VoltageMV != 28000 || amplifier.CurrentMA == nil || *amplifier.CurrentMA != 100 || amplifier.ElectricalPowerW == nil || math.Abs(*amplifier.ElectricalPowerW-2.8) > 1e-9 || amplifier.OutputEnabled == nil || *amplifier.OutputEnabled {
					t.Fatalf("OFF后未上报真实2.8W待机电功率：%+v", amplifier)
				}
				oldTime, _ := time.Parse(time.RFC3339Nano, on[index].UpdatedAt)
				newTime, err := time.Parse(time.RFC3339Nano, amplifier.UpdatedAt)
				if err != nil || !newTime.After(oldTime) || amplifier.QueryState != "confirmed" || amplifier.Source != "actual" {
					t.Fatalf("OFF后沿用了旧的ON读回：old=%+v new=%+v", on[index], amplifier)
				}
			}
			capabilities := client.call(t, "capabilities.get", struct{}{})
			encoded, err := json.Marshal(capabilities)
			if err != nil || capabilities.Code != "OK" {
				t.Fatalf("查询功放能力失败：%+v / %v", capabilities, err)
			}
			var wire struct {
				Data struct {
					PowerAmplifiers struct {
						Addresses           []int  `json:"addresses"`
						SignalSources       []int  `json:"signalSources"`
						VoltageUnit         string `json:"voltageUnit"`
						CurrentUnit         string `json:"currentUnit"`
						ElectricalPowerUnit string `json:"electricalPowerUnit"`
						RFPowerUnit         string `json:"rfPowerUnit"`
					} `json:"powerAmplifiers"`
				} `json:"data"`
			}
			if err := json.Unmarshal(encoded, &wire); err != nil {
				t.Fatal(err)
			}
			metadata := wire.Data.PowerAmplifiers
			addresses, _ := json.Marshal(metadata.Addresses)
			sources, _ := json.Marshal(metadata.SignalSources)
			if string(addresses) != "[1,2,3,4]" || string(sources) != "[1,2,3,4,5,6]" || metadata.VoltageUnit != "mV" || metadata.CurrentUnit != "mA" || metadata.ElectricalPowerUnit != "W" || metadata.RFPowerUnit != "dBm" {
				t.Fatalf("功放/信号源能力元数据错误：%s", encoded)
			}
			expectOutputQuiet(t, rig.device, 30*time.Millisecond)
		})
	}
}

func TestInterfaceOutputDurationBoundariesInBothProtocols(t *testing.T) {
	for _, transport := range []string{"tcp", "mqtt"} {
		t.Run(transport, func(t *testing.T) {
			rig := newInterfaceTestRig(t, "")
			client := newInterfaceTestClient(t, rig.service, transport, "owner", true)
			for _, seconds := range []int{10, 120} {
				t.Run(fmt.Sprintf("preview-%d", seconds), func(t *testing.T) {
					request := interfaceTestNarrowRequest()
					request.DurationSeconds = seconds
					reply := client.call(t, "output.preview", request)
					if reply.Code != "OK" {
						t.Fatalf("合法边界时长未通过预览：%+v", reply)
					}
				})
			}
			for _, seconds := range []int{9, 121} {
				t.Run(fmt.Sprintf("reject-start-%d", seconds), func(t *testing.T) {
					request := interfaceTestNarrowRequest()
					request.DurationSeconds = seconds
					reply := client.call(t, "output.start", request)
					if reply.Code != "INVALID_ARGUMENT" || reply.Type != "response" {
						t.Fatalf("越界时长被受理为真实输出：%+v", reply)
					}
				})
			}
			expectOutputQuiet(t, rig.device, 30*time.Millisecond)
			if state := rig.service.GetInterfaceState(); state.Run != nil || state.Device.OutputLocked {
				t.Fatalf("只读预览或拒绝的请求产生了输出：%+v", state.Run)
			}
		})
	}
}

func TestInterfaceRejectsRetiredNarrowChannels(t *testing.T) {
	for _, transport := range []string{"tcp", "mqtt"} {
		t.Run(transport, func(t *testing.T) {
			rig := newInterfaceTestRig(t, "")
			owner := newInterfaceTestClient(t, rig.service, transport, "owner", true)
			for _, channels := range [][]int{{2}, {1, 2}} {
				request := interfaceTestNarrowRequest()
				request.NarrowChannels = channels
				for _, method := range []string{"output.preview", "output.start"} {
					if reply := owner.call(t, method, request); reply.Code != "INVALID_ARGUMENT" {
						t.Fatalf("%s 未拒绝旧窄带选择 %v：%+v", method, channels, reply)
					}
				}
			}
			expectOutputQuiet(t, rig.device, 30*time.Millisecond)
		})
	}
}

func TestInterfaceDuplicateRequestsSurviveRestart(t *testing.T) {
	rig := newInterfaceTestRig(t, "")
	owner := newInterfaceTestClient(t, rig.service, "tcp", "owner", true)
	request, accepted := startInterfaceNarrow(t, rig, owner)
	duplicate := rig.service.handleRemote(owner.peer, request)
	if duplicate.Type != "result" || duplicate.OperationID != accepted.OperationID || duplicate.RunID != accepted.RunID {
		t.Fatalf("重复启动没有返回原任务结果：%+v", duplicate)
	}
	conflict := request
	conflict.Params = json.RawMessage(`{"kind":"narrow","durationSeconds":30,"narrowChannels":[1]}`)
	if reply := rig.service.handleRemote(owner.peer, conflict); reply.Code != "ID_CONFLICT" {
		t.Fatalf("相同请求编号接受了不同参数：%+v", reply)
	}
	expectOutputQuiet(t, rig.device, 20*time.Millisecond)
	if _, err := rig.service.StopOutput(); err != nil {
		t.Fatal(err)
	}
	acknowledgeInterfaceStop(t, rig)
	rig.close()

	restarted := newInterfaceTestRig(t, rig.dir)
	reconnected := newInterfaceTestClient(t, restarted.service, "tcp", "owner", true)
	request.SessionID, request.ExpiresAt = reconnected.sessionID, time.Now().Add(4*time.Second)
	replayed := restarted.service.handleRemote(reconnected.peer, request)
	if replayed.Type != "result" || replayed.OperationID != accepted.OperationID || replayed.RunID != accepted.RunID {
		t.Fatalf("重启后没有返回持久化的原结果：%+v", replayed)
	}
	expectOutputQuiet(t, restarted.device, 30*time.Millisecond)
	if state := restarted.service.GetInterfaceState(); state.Run == nil || state.Run.Phase != "stopped" {
		t.Fatalf("重启后重复请求改变了已关闭任务：%+v", state.Run)
	}
}

func TestInterfaceRecoveryOnlyClosesUnfinishedJournal(t *testing.T) {
	rig := newInterfaceTestRig(t, "")
	owner := newInterfaceTestClient(t, rig.service, "mqtt", "owner", true)
	_, accepted := startInterfaceNarrow(t, rig, owner)
	rig.close()

	restarted := newInterfaceTestRig(t, rig.dir)
	acknowledgeInterfaceStop(t, restarted)
	if state := restarted.service.GetInterfaceState(); state.Run.ID != accepted.RunID || state.Owner != nil {
		t.Fatalf("恢复任务身份或控制权错误：run=%+v owner=%+v", state.Run, state.Owner)
	}
	expectOutputQuiet(t, restarted.device, 30*time.Millisecond)
}

func TestInterfaceRecoveryClosesLegacyNarrowOnPA1(t *testing.T) {
	for _, channels := range [][]int{{2}, {1, 2}} {
		t.Run(fmt.Sprint(channels), func(t *testing.T) {
			dir := t.TempDir()
			run := &ControlRun{ID: "previous", Phase: "running",
				Request: OutputRequest{Kind: "narrow", NarrowChannels: channels, DurationSeconds: 60},
				Plan:    OutputPlan{Label: "窄带", NarrowChannels: channels, Targets: OutputTargets{Narrow: channels}},
			}
			if err := writeInterfaceJSON(filepath.Join(dir, "interface-tasks.json"), interfaceJournal{Version: 1, Run: run}); err != nil {
				t.Fatal(err)
			}
			rig := newInterfaceTestRig(t, dir)
			acknowledgeInterfaceStop(t, rig)
			expectOutputQuiet(t, rig.device, 30*time.Millisecond)
		})
	}
}

func TestInterfaceSubscriptionSnapshotPrecedesContiguousEvents(t *testing.T) {
	rig := newInterfaceTestRig(t, "")
	client := newInterfaceTestClient(t, rig.service, "tcp", "observer", false)
	request := client.request(t, "events.subscribe", map[string]bool{"includeLogs": false})
	if reply := rig.service.handleRemote(client.peer, request); reply.Type != "" {
		t.Fatalf("快照订阅返回了第二份即时应答：%+v", reply)
	}
	for range 16 {
		rig.service.publishOverview()
	}
	snapshot := waitInterfaceMessage(t, client.messages, func(message APIMessage) bool { return true })
	if snapshot.Type != "response" || snapshot.ID != request.ID || snapshot.Method != "events.subscribe" {
		t.Fatalf("后续事件先于订阅快照：%+v", snapshot)
	}
	last := snapshot.Seq
	for range 16 {
		event := waitInterfaceMessage(t, client.messages, func(message APIMessage) bool { return true })
		if event.Type != "event" || event.Event != "state.changed" || event.InstanceID != snapshot.InstanceID || event.Seq != last+1 {
			t.Fatalf("快照后的事件出现空档或乱序：last=%d event=%+v", last, event)
		}
		last = event.Seq
	}
}

func TestInterfaceSaveSettingsDoesNotWaitHoldingCommandLock(t *testing.T) {
	rig := newInterfaceTestRig(t, "")
	client := newInterfaceTestClient(t, rig.service, "tcp", "owner", true)
	request := client.request(t, "control.acquire", struct{}{})
	if !rig.service.validSession(client.peer, request) {
		t.Fatal("测试请求没有通过会话校验")
	}
	// Reproduce a transport worker that has validated a request and reaches
	// command dispatch exactly while configuration shuts down that transport.
	adapter := NewTCPAdapter(rig.service.settings.TCP, 6*time.Second, rig.service.callbacks())
	adapter.ctx, adapter.cancel = context.WithCancel(rig.service.ctx)
	rig.service.tcp = adapter
	finished := make(chan APIMessage, 1)
	adapter.wg.Add(1)
	go func() {
		defer adapter.wg.Done()
		<-adapter.ctx.Done()
		finished <- rig.service.dispatchRemote(client.peer, request)
	}()
	saved := make(chan error, 1)
	settings := rig.service.GetInterfaceState().Settings
	go func() { saved <- rig.service.SaveInterfaceSettings(settings) }()
	select {
	case err := <-saved:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("应用配置与已接收命令相互等待")
	}
	reply := waitInterfaceMessage(t, finished, func(message APIMessage) bool { return true })
	if reply.Code != "SESSION_EXPIRED" && reply.Code != "BUSY" {
		t.Fatalf("配置切换期间旧请求仍修改控制权：%+v", reply)
	}
}
