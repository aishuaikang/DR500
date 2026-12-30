//go:build integration

package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"
)

type interfaceUpstream struct {
	conn      net.Conn
	clientID  string
	sessionID string
	messages  chan APIMessage
	failures  chan error
	done      chan struct{}
	cancel    context.CancelFunc
	closeOnce sync.Once
}

func newInterfaceUpstream(t *testing.T, conn net.Conn) *interfaceUpstream {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	upstream := &interfaceUpstream{
		conn: conn, clientID: "integration-upstream", messages: make(chan APIMessage, 512),
		failures: make(chan error, 1), done: make(chan struct{}), cancel: cancel,
	}
	go func() {
		defer close(upstream.done)
		for {
			header := make([]byte, 4)
			if _, err := io.ReadFull(conn, header); err != nil {
				if ctx.Err() == nil {
					upstream.failures <- err
				}
				return
			}
			length := binary.BigEndian.Uint32(header)
			if length == 0 || length > maxAPIFrameBytes {
				upstream.failures <- fmt.Errorf("invalid upstream message length: %d", length)
				return
			}
			body := make([]byte, int(length))
			if _, err := io.ReadFull(conn, body); err != nil {
				if ctx.Err() == nil {
					upstream.failures <- err
				}
				return
			}
			var message APIMessage
			if err := json.Unmarshal(body, &message); err != nil {
				upstream.failures <- err
				return
			}
			select {
			case upstream.messages <- message:
			case <-ctx.Done():
				return
			}
		}
	}()
	t.Cleanup(func() {
		upstream.close()
		select {
		case <-upstream.done:
		case <-time.After(3 * time.Second):
			t.Error("模拟上级读取线程未退出")
		}
	})
	return upstream
}

func (upstream *interfaceUpstream) close() {
	upstream.closeOnce.Do(func() {
		upstream.cancel()
		_ = upstream.conn.Close()
	})
}

func (upstream *interfaceUpstream) wait(t *testing.T, match func(APIMessage) bool) APIMessage {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case message := <-upstream.messages:
			if match(message) {
				return message
			}
		case err := <-upstream.failures:
			t.Fatalf("DR500与模拟上级连接中断：%v", err)
		case <-timer.C:
			t.Fatal("未收到DR500对上级的应答或主动上报")
		}
	}
}

func (upstream *interfaceUpstream) request(t *testing.T, method string, params any) RemoteRequest {
	t.Helper()
	body, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return RemoteRequest{
		Version: 1, Type: "request", ID: interfaceID(), ClientID: upstream.clientID,
		SessionID: upstream.sessionID, Method: method, Params: body, ExpiresAt: time.Now().Add(4 * time.Second),
	}
}

func (upstream *interfaceUpstream) exchange(t *testing.T, request RemoteRequest) APIMessage {
	t.Helper()
	writeTCPTestBytes(t, upstream.conn, encodeTCPTestRequest(t, request))
	return upstream.wait(t, func(message APIMessage) bool { return message.ID == request.ID && message.Type != "event" })
}

func (upstream *interfaceUpstream) call(t *testing.T, method string, params any) APIMessage {
	t.Helper()
	return upstream.exchange(t, upstream.request(t, method, params))
}

func (upstream *interfaceUpstream) authenticate(t *testing.T) {
	t.Helper()
	opened := upstream.call(t, "session.open", map[string]string{"token": interfaceTestToken})
	if opened.Code != "OK" {
		t.Fatalf("上级无法认证：%+v", opened)
	}
	var data struct {
		SessionID string `json:"sessionId"`
	}
	body, _ := json.Marshal(opened.Data)
	if err := json.Unmarshal(body, &data); err != nil || data.SessionID == "" {
		t.Fatalf("认证未签发会话：%+v / %v", opened, err)
	}
	upstream.sessionID = data.SessionID
}

func decodeInterfaceUpstreamState(t *testing.T, message APIMessage) InterfaceState {
	t.Helper()
	body, err := json.Marshal(message.Data)
	if err != nil {
		t.Fatal(err)
	}
	var state InterfaceState
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func acceptInterfaceUpstream(t *testing.T, listener *net.TCPListener) *interfaceUpstream {
	t.Helper()
	if err := listener.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatalf("DR500未主动连接上级：%v", err)
	}
	upstream := newInterfaceUpstream(t, conn)
	hello := upstream.wait(t, func(message APIMessage) bool { return true })
	if hello.Version != 1 || hello.Type != "event" || hello.Event != "service.hello" {
		t.Fatalf("连接首帧不是hello：%+v", hello)
	}
	var info struct {
		DeviceID                 string `json:"deviceId"`
		InstanceID               string `json:"instanceId"`
		Role                     string `json:"role"`
		ProtocolVersion          int    `json:"protocolVersion"`
		AuthenticationMethod     string `json:"authenticationMethod"`
		HeartbeatMethod          string `json:"heartbeatMethod"`
		HeartbeatIntervalSeconds int    `json:"heartbeatIntervalSeconds"`
		HeartbeatTimeoutSeconds  int    `json:"heartbeatTimeoutSeconds"`
	}
	body, _ := json.Marshal(hello)
	if strings.Contains(string(body), interfaceTestToken) {
		t.Fatal("主动hello泄露了连接口令")
	}
	data, _ := json.Marshal(hello.Data)
	if err := json.Unmarshal(data, &info); err != nil || info.Role != "client" || info.ProtocolVersion != 1 || info.AuthenticationMethod != "session.open" || info.HeartbeatMethod != "session.heartbeat" || info.DeviceID == "" || info.InstanceID == "" || info.HeartbeatIntervalSeconds != 2 || info.HeartbeatTimeoutSeconds != 6 {
		t.Fatalf("hello未说明原会话/心跳协议：%s / %v", data, err)
	}
	snapshot := upstream.wait(t, func(message APIMessage) bool { return true })
	if snapshot.Type != "event" || snapshot.Event != "state.changed" || snapshot.InstanceID != info.InstanceID {
		t.Fatalf("hello之后未主动发送同实例快照：%+v", snapshot)
	}
	state := decodeInterfaceUpstreamState(t, snapshot)
	if state.Owner != nil || state.Settings.TCP.Token != "" || state.Settings.DeviceID != info.DeviceID || len(state.Device.PowerAmplifiers) != 4 || len(state.Device.SignalPowers) != 6 {
		t.Fatalf("自动快照状态/脱敏/功率结构错误：owner=%+v settings=%+v", state.Owner, state.Settings)
	}
	return upstream
}

func startInterfaceReportingTCP(t *testing.T) (*interfaceTestRig, *net.TCPListener, *interfaceUpstream) {
	t.Helper()
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	rig := newInterfaceTestRig(t, "")
	input := ConnectionSettings{
		TCP: TCPConnectionSettings{
			Enabled: true, Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Token: interfaceTestToken,
		},
	}
	if err := rig.service.SaveConnectionSettings(input); err != nil {
		t.Fatal(err)
	}
	return rig, listener, acceptInterfaceUpstream(t, listener)
}

func TestInterfaceTCPClientAuthenticatesOriginalHeartbeatAndReportsState(t *testing.T) {
	rig, _, upstream := startInterfaceReportingTCP(t)
	bad := upstream.call(t, "session.open", map[string]string{"token": "incorrect-token"})
	if bad.Code != "UNAUTHENTICATED" {
		t.Fatalf("主动TCP连接绕过了口令认证：%+v", bad)
	}
	upstream.authenticate(t)
	heartbeat := upstream.request(t, "session.heartbeat", map[string]int{"seq": 1})
	if reply := upstream.exchange(t, heartbeat); reply.Code != "OK" || reply.Method != "session.heartbeat" || reply.Message != "heartbeat.ack" {
		t.Fatalf("主动TCP没有使用原应用心跳：%+v", reply)
	}
	if reply := upstream.exchange(t, heartbeat); reply.Code != "EXPIRED" {
		t.Fatalf("重复心跳续期了会话：%+v", reply)
	}
	expired := upstream.request(t, "session.heartbeat", map[string]int{"seq": 2})
	expired.ExpiresAt = time.Now().Add(-time.Second)
	if reply := upstream.exchange(t, expired); reply.Code != "EXPIRED" {
		t.Fatalf("已过期心跳被接受：%+v", reply)
	}
	if reply := upstream.call(t, "session.heartbeat", map[string]int{"seq": 2}); reply.Code != "OK" {
		t.Fatalf("递增心跳被拒绝：%+v", reply)
	}
	queried := upstream.call(t, "state.get", struct{}{})
	if queried.Code != "OK" {
		t.Fatalf("上级同连接状态查询失败：%+v", queried)
	}
	state := decodeInterfaceUpstreamState(t, queried)
	if state.TCP.Phase != "connected" || len(state.Clients) != 1 || state.Owner != nil {
		t.Fatalf("只读会话被误当作控制者：%+v", state)
	}
	// A normal local audit changes the overview. No events.subscribe is sent.
	rig.service.record(InterfaceLogEntry{Source: "local", Meaning: "integration automatic state notification"})
	reported := upstream.wait(t, func(message APIMessage) bool {
		return message.Type == "event" && message.Event == "state.changed" && message.InstanceID == state.InstanceID && message.Seq > state.Seq
	})
	if got := decodeInterfaceUpstreamState(t, reported); len(got.Clients) != 1 || got.Settings.TCP.Token != "" {
		t.Fatalf("自动状态未反映会话或泄露凭据：%+v", got)
	}
	upstream.close()
	waitInterfaceState(t, rig.service, func(state InterfaceState) bool { return len(state.Clients) == 0 })
	expectOutputQuiet(t, rig.device, 30*time.Millisecond)
}

func TestInterfaceTCPClientOwnerDisconnectClosesAndReconnectDoesNotReplay(t *testing.T) {
	rig, listener, upstream := startInterfaceReportingTCP(t)
	upstream.authenticate(t)
	if reply := upstream.call(t, "session.heartbeat", map[string]int{"seq": 1}); reply.Code != "OK" {
		t.Fatalf("上级心跳失败：%+v", reply)
	}
	if reply := upstream.call(t, "control.acquire", struct{}{}); reply.Code != "OK" {
		t.Fatalf("上级未取得控制权：%+v", reply)
	}
	start := upstream.request(t, "output.start", interfaceTestNarrowRequest())
	accepted := upstream.exchange(t, start)
	if accepted.Type != "accepted" || accepted.Code != "OK" {
		t.Fatalf("同一连接未受理上级开启：%+v", accepted)
	}
	expectEngineFrame(t, rig.device, 0xFF, 0x2C, "01 01 01 01")
	writeDeviceFrame(t, rig.device, 0xFF, 0x2C, nil)
	result := upstream.wait(t, func(message APIMessage) bool { return message.Type == "result" && message.ID == start.ID })
	if result.Code != "OK" || result.OperationID != accepted.OperationID {
		t.Fatalf("同连接未返回设备开启确认：%+v", result)
	}
	acknowledgeInterfacePowerRefresh(t, rig, true)
	automatic := upstream.wait(t, func(message APIMessage) bool {
		if message.Type != "event" || message.Event != "state.changed" {
			return false
		}
		state := decodeInterfaceUpstreamState(t, message)
		return state.Run != nil && state.Run.Phase == "running" && len(state.Device.PowerAmplifiers) == 4 && state.Device.PowerAmplifiers[3].QueryState == "confirmed"
	})
	state := decodeInterfaceUpstreamState(t, automatic)
	if got := state.Device.PowerAmplifiers[3].ElectricalPowerW; got == nil || *got != 112 {
		t.Fatalf("上级未自动收到实际功率：%+v", state.Device.PowerAmplifiers[3])
	}
	if len(state.Device.SignalPowers) != 6 || state.Device.SignalPowers[4].Reading == nil || state.Device.SignalPowers[4].Reading.ElectricalPowerW == nil || *state.Device.SignalPowers[4].Reading.ElectricalPowerW != 112 {
		t.Fatal("自动上报遗漏Signal05共享的物理PA4实际功率")
	}
	oldSession := upstream.sessionID
	upstream.close()
	acknowledgeInterfaceStop(t, rig)
	if state := rig.service.GetInterfaceState(); state.Owner != nil || len(state.Clients) != 0 {
		t.Fatalf("主动连接的owner断开后未失效：%+v", state.Owner)
	}
	reconnected := acceptInterfaceUpstream(t, listener)
	stale := reconnected.request(t, "session.heartbeat", map[string]int{"seq": 99})
	stale.SessionID = oldSession
	if reply := reconnected.exchange(t, stale); reply.Code != "SESSION_EXPIRED" {
		t.Fatalf("旧会话在新TCP连接恢复了控制：%+v", reply)
	}
	stale = start
	stale.ExpiresAt = time.Now().Add(4 * time.Second)
	if reply := reconnected.exchange(t, stale); reply.Code != "SESSION_EXPIRED" {
		t.Fatalf("旧owner请求在重连后重新执行：%+v", reply)
	}
	reconnected.authenticate(t)
	if reconnected.sessionID == oldSession {
		t.Fatal("重连复用了旧会话编号")
	}
	start.SessionID, start.ExpiresAt = reconnected.sessionID, time.Now().Add(4*time.Second)
	history := reconnected.exchange(t, start)
	if history.Type != "result" || history.OperationID != accepted.OperationID || history.RunID != accepted.RunID {
		t.Fatalf("重新认证的重复请求未返回原记录：%+v", history)
	}
	if reply := reconnected.call(t, "output.start", interfaceTestNarrowRequest()); reply.Code != "NOT_OWNER" {
		t.Fatalf("新TCP会话自动恢复了旧owner：%+v", reply)
	}
	expectOutputQuiet(t, rig.device, 50*time.Millisecond)
	final := decodeInterfaceUpstreamState(t, reconnected.call(t, "state.get", struct{}{}))
	if final.Owner != nil || final.Run == nil || final.Run.Phase != "stopped" {
		t.Fatalf("重连或历史结果改变了已关闭状态：owner=%+v run=%+v", final.Owner, final.Run)
	}
}

func TestInterfaceTCPClientDisconnectDuringJournalCommitCancelsBeforeEnable(t *testing.T) {
	rig, _, upstream := startInterfaceReportingTCP(t)
	upstream.authenticate(t)
	if reply := upstream.call(t, "control.acquire", struct{}{}); reply.Code != "OK" {
		t.Fatalf("上级未取得控制权：%+v", reply)
	}
	entered := make(chan bool, 1)
	release, canceled := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	notifyCanceled := sync.OnceFunc(func() { close(canceled) })
	t.Cleanup(unblock)
	var firstCommit sync.Once
	rig.service.store.beforeWrite = func() {
		firstCommit.Do(func() {
			rig.service.mu.Lock()
			cancel := rig.service.runCancel
			if cancel != nil {
				rig.service.runCancel = func() {
					cancel()
					notifyCanceled()
				}
			}
			rig.service.mu.Unlock()
			entered <- cancel != nil
			<-release
		})
	}
	start := upstream.request(t, "output.start", interfaceTestNarrowRequest())
	writeTCPTestBytes(t, upstream.conn, encodeTCPTestRequest(t, start))
	select {
	case hasCancel := <-entered:
		if !hasCancel {
			t.Fatal("启动意图持久化前未发布可取消的任务")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("启动请求未进入持久化窗口")
	}
	expectOutputQuiet(t, rig.device, 20*time.Millisecond)
	upstream.close()
	deadline := time.NewTimer(900 * time.Millisecond)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		rig.service.mu.Lock()
		owner := rig.service.ownerID
		rig.service.mu.Unlock()
		cancellationObserved := false
		select {
		case <-canceled:
			cancellationObserved = true
		default:
		}
		if owner == "" && cancellationObserved {
			break
		}
		select {
		case <-deadline.C:
			t.Fatalf("磁盘提交仍阻塞时未及时处理上级EOF：owner=%q runCancelCalled=%t", owner, cancellationObserved)
		case <-ticker.C:
		}
	}
	// Releasing fsync must not allow the now-disconnected owner to send ON.
	// The shared stop helper accepts only OFF followed by four physical PA queries.
	unblock()
	acknowledgeInterfaceStop(t, rig)
	expectOutputQuiet(t, rig.device, 30*time.Millisecond)
}
