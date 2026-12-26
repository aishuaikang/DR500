//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"
)

type tcpClientDisconnect struct {
	peerID string
	reason string
}

type tcpClientTestRig struct {
	adapter       *TCPClientAdapter
	listener      *net.TCPListener
	subscriptions chan chan APIMessage
	disconnected  chan tcpClientDisconnect
	statuses      chan TransportStatus
	records       chan InterfaceLogEntry
	statusCount   atomic.Int32
	unsubscribed  atomic.Int32
}

func newTCPClientTestRig(t *testing.T, timeout time.Duration, callbacks RemoteCallbacks) *tcpClientTestRig {
	t.Helper()
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	rig := &tcpClientTestRig{
		listener: listener, subscriptions: make(chan chan APIMessage, 8),
		disconnected: make(chan tcpClientDisconnect, 16), statuses: make(chan TransportStatus, 256),
		records: make(chan InterfaceLogEntry, 32),
	}
	if callbacks.Handle == nil {
		callbacks.Handle = func(_ RemotePeer, request RemoteRequest) APIMessage {
			return APIMessage{Version: 1, Type: "response", ID: request.ID, Method: request.Method, Code: "OK"}
		}
	}
	if callbacks.Snapshot == nil {
		callbacks.Snapshot = func() APIMessage { return tcpClientTestSnapshot(5) }
	}
	if callbacks.Subscribe == nil {
		callbacks.Subscribe = func() (<-chan APIMessage, func()) {
			events := make(chan APIMessage, 128)
			rig.subscriptions <- events
			return events, func() { rig.unsubscribed.Add(1) }
		}
	}
	disconnected, status, record := callbacks.Disconnected, callbacks.Status, callbacks.Record
	callbacks.Disconnected = func(transport, peerID, reason string) {
		rig.disconnected <- tcpClientDisconnect{peerID: peerID, reason: reason}
		if disconnected != nil {
			disconnected(transport, peerID, reason)
		}
	}
	callbacks.Status = func(transport string, state TransportStatus) {
		rig.statusCount.Add(1)
		// Calling back into the adapter must be safe: Status runs without its lock.
		rig.adapter.currentStatus()
		select {
		case rig.statuses <- state:
		default:
		}
		if status != nil {
			status(transport, state)
		}
	}
	callbacks.Record = func(entry InterfaceLogEntry) {
		select {
		case rig.records <- entry:
		default:
		}
		if record != nil {
			record(entry)
		}
	}
	if timeout == 0 {
		timeout = 3 * time.Second
	}
	rig.adapter = NewTCPClientAdapter(
		TCPSettings{Enabled: true, Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port},
		timeout,
		callbacks,
	)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		closeTCPClientTestAdapter(t, rig.adapter)
		listener.Close()
	})
	startedAt := time.Now()
	if err := rig.adapter.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if time.Since(startedAt) > 100*time.Millisecond {
		t.Fatal("Start同步等待了上级连接")
	}
	return rig
}

func closeTCPClientTestAdapter(t *testing.T, adapter *TCPClientAdapter) {
	t.Helper()
	closed := make(chan struct{})
	go func() { adapter.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Error("TCP主动连接没有回收全部工作线程")
	}
}

func acceptTCPClientTestConnection(t *testing.T, rig *tcpClientTestRig) *net.TCPConn {
	t.Helper()
	if err := rig.listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	connection, err := rig.listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	return connection
}

func readTCPClientTestHandshake(t *testing.T, connection net.Conn) {
	t.Helper()
	hello := readTCPTestMessage(t, connection)
	if hello.Type != "event" || hello.Event != "service.hello" || hello.InstanceID != "instance-test" {
		t.Fatalf("连接后首帧不是身份握手：%+v", hello)
	}
	metadata, ok := hello.Data.(map[string]any)
	if !ok || metadata["deviceId"] != "DR500-test" || metadata["role"] != "client" {
		t.Fatalf("身份握手字段错误：%+v", hello.Data)
	}
	if metadata["heartbeatMethod"] != "session.heartbeat" || metadata["authenticationMethod"] != "session.open" {
		t.Fatalf("握手没有说明原认证和心跳协议：%+v", metadata)
	}
	snapshot := readTCPTestMessage(t, connection)
	if snapshot.Type != "event" || snapshot.Event != "state.changed" || snapshot.Seq != 5 || snapshot.InstanceID != "instance-test" {
		t.Fatalf("握手后没有原始实例/序号快照：%+v", snapshot)
	}
}

func nextTCPClientDisconnect(t *testing.T, rig *tcpClientTestRig) tcpClientDisconnect {
	t.Helper()
	select {
	case event := <-rig.disconnected:
		if event.peerID == "" || event.reason == "" {
			t.Fatalf("断线回调缺少世代或原因：%+v", event)
		}
		return event
	case <-time.After(2 * time.Second):
		t.Fatal("没有及时回报上级连接断开")
		return tcpClientDisconnect{}
	}
}

func TestTCPClientActiveConnectionHandshakeFramingAndAutomaticState(t *testing.T) {
	var subscribed atomic.Bool
	events := make(chan APIMessage, 128)
	requests := make(chan RemoteRequest, 16)
	peers := make(chan string, 16)
	rig := newTCPClientTestRig(t, 0, RemoteCallbacks{
		Subscribe: func() (<-chan APIMessage, func()) {
			subscribed.Store(true)
			return events, func() {}
		},
		Snapshot: func() APIMessage {
			if !subscribed.Load() {
				t.Error("先取快照后订阅，存在状态缺口")
			}
			events <- tcpClientTestSnapshot(4)
			events <- tcpClientTestSnapshot(5)
			events <- tcpClientTestSnapshot(6)
			return tcpClientTestSnapshot(5)
		},
		Handle: func(peer RemotePeer, request RemoteRequest) APIMessage {
			requests <- request
			peers <- peer.ID
			reply := APIMessage{Version: 1, Type: "response", ID: request.ID, Method: request.Method, Code: "OK"}
			if request.Method == "direct" {
				if err := peer.Send(reply); err != nil {
					t.Error(err)
				}
				return APIMessage{}
			}
			return reply
		},
	})
	connection := acceptTCPClientTestConnection(t, rig)
	readTCPClientTestHandshake(t, connection)
	if state := readTCPTestMessage(t, connection); state.Event != "state.changed" || state.Seq != 6 {
		t.Fatalf("订阅与快照间的未来状态丢失，或旧状态没有去重：%+v", state)
	}
	open := tcpTestRequest("auth", "session.open")
	open.Params = json.RawMessage(`{"token":"test-upstream-token"}`)
	frame := encodeTCPTestRequest(t, open)
	insideUTF8 := bytes.Index(frame, []byte("平台")) + 1
	for _, part := range [][]byte{frame[:1], frame[1:4], frame[4:insideUTF8], frame[insideUTF8:]} {
		writeTCPTestBytes(t, connection, part)
	}
	if reply := readTCPTestMessage(t, connection); reply.ID != "auth" {
		t.Fatalf("同一主动连接没有接收认证并回应：%+v", reply)
	}
	heartbeat := tcpTestRequest("heartbeat", "session.heartbeat")
	heartbeat.SessionID = "session-test"
	stateGet := tcpTestRequest("get-1", "state.get")
	stateGet.SessionID = "session-test"
	secondGet := stateGet
	secondGet.ID = "get-2"
	glued := append(encodeTCPTestRequest(t, stateGet), encodeTCPTestRequest(t, secondGet)...)
	writeTCPTestBytes(t, connection, glued)
	for _, id := range []string{"get-1", "get-2"} {
		if reply := readTCPTestMessage(t, connection); reply.ID != id || reply.Code != "OK" {
			t.Fatalf("粘包的普通业务回应顺序错误：%+v", reply)
		}
	}
	writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, heartbeat))
	if reply := readTCPTestMessage(t, connection); reply.ID != "heartbeat" || reply.Code != "OK" {
		t.Fatalf("原会话心跳没有在同一连接回应：%+v", reply)
	}
	firstPeer := ""
	for _, method := range []string{"session.open", "state.get", "state.get", "session.heartbeat"} {
		request := <-requests
		if request.Method != method {
			t.Fatalf("没有透传原业务方法：%+v", request)
		}
		if method == "session.open" && string(request.Params) != string(open.Params) {
			t.Fatal("认证口令参数被改写")
		}
		peerID := <-peers
		if firstPeer == "" {
			firstPeer = peerID
		} else if peerID != firstPeer {
			t.Fatal("同一socket的认证/心跳/业务使用了不同peer")
		}
	}
	writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("direct", "direct")))
	if reply := readTCPTestMessage(t, connection); reply.ID != "direct" {
		t.Fatal("直接回应没有走原socket")
	}
	<-requests
	<-peers
	events <- APIMessage{Version: 1, Type: "event", Event: "log", Data: "must-not-report"}
	events <- tcpClientTestSnapshot(7)
	if message := readTCPTestMessage(t, connection); message.Event != "state.changed" || message.Seq != 7 {
		t.Fatalf("空返回被重复发送或日志被自动上报：%+v", message)
	}
	// RX status pulses may coalesce, but state TX alone must never pulse again.
	targetReceived := rig.adapter.currentStatus().LastReceivedAt
	if targetReceived == "" {
		t.Fatal("没有更新接收时间")
	}
	statusDeadline := time.NewTimer(time.Second)
	defer statusDeadline.Stop()
	for {
		select {
		case status := <-rig.statuses:
			if status.LastReceivedAt == targetReceived {
				goto trafficPublished
			}
		case <-statusDeadline.C:
			t.Fatal("没有向服务回报实际收发时间")
		}
	}
trafficPublished:
	before := rig.statusCount.Load()
	for seq := uint64(8); seq <= 15; seq++ {
		events <- tcpClientTestSnapshot(seq)
	}
	for seq := uint64(8); seq <= 15; seq++ {
		if message := readTCPTestMessage(t, connection); message.Seq != seq || message.Event != "state.changed" {
			t.Fatalf("状态顺序错误：%+v", message)
		}
	}
	if rig.statusCount.Load() != before {
		t.Fatal("自动状态发送触发了新的Status回调循环")
	}
	if status := rig.adapter.currentStatus(); status.LastSentAt == "" || status.LastReceivedAt == "" {
		t.Fatalf("实际收发时间没有保留：%+v", status)
	}
}

func TestTCPClientBlockedBusinessDoesNotDelayHeartbeatOrSocketEOF(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseBusiness := func() { releaseOnce.Do(func() { close(release) }) }
	var queuedCalls atomic.Int32
	rig := newTCPClientTestRig(t, 0, RemoteCallbacks{Handle: func(_ RemotePeer, request RemoteRequest) APIMessage {
		if request.ID == "blocked-start" {
			close(entered)
			<-release
		} else if request.ID == "queued-after-start" {
			queuedCalls.Add(1)
		}
		return APIMessage{Version: 1, Type: "response", ID: request.ID, Method: request.Method, Code: "OK"}
	}})
	t.Cleanup(releaseBusiness)
	connection := acceptTCPClientTestConnection(t, rig)
	readTCPClientTestHandshake(t, connection)
	writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("blocked-start", "output.start")))
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("没有进入阻塞的业务处理器")
	}
	rig.adapter.mu.Lock()
	peer := rig.adapter.peer
	rig.adapter.mu.Unlock()
	queued := encodeTCPTestRequest(t, tcpTestRequest("queued-after-start", "state.get"))
	heartbeat := encodeTCPTestRequest(t, tcpTestRequest("during-fsync", "session.heartbeat"))
	writeTCPTestBytes(t, connection, append(queued, heartbeat...))
	if reply := readTCPTestMessage(t, connection); reply.ID != "during-fsync" || reply.Method != "session.heartbeat" {
		t.Fatalf("业务阻塞时原心跳不能独立处理：%+v", reply)
	}
	connection.Close()
	select {
	case disconnected := <-rig.disconnected:
		if disconnected.peerID != peer.id {
			t.Fatal("阻塞期间EOF通知使用了错误peer")
		}
	case <-time.After(time.Second):
		t.Fatal("业务Handle阻塞导致socket EOF无法及时撤销控制会话")
	}
	select {
	case <-peer.ctx.Done():
	default:
		t.Fatal("EOF回调发生时旧peer上下文还未取消")
	}
	if queuedCalls.Load() != 0 {
		t.Fatal("断线前执行了排在阻塞命令后的业务")
	}
	closed := make(chan struct{})
	go func() { rig.adapter.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("Close没有等待已进入的业务Handle返回")
	case <-time.After(20 * time.Millisecond):
	}
	releaseBusiness()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("阻塞业务释放后Close没有回收全部worker")
	}
	if queuedCalls.Load() != 0 || len(peer.queue) != 0 {
		t.Fatal("断线后执行了旧排队请求或发送了旧业务结果")
	}
}

func TestTCPClientIncomingQueuesHaveBoundsAndDiscardCanceledWork(t *testing.T) {
	for _, method := range []string{"state.get", "session.heartbeat"} {
		t.Run(method, func(t *testing.T) {
			baseline := goleak.IgnoreCurrent()
			t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseBusiness := func() { releaseOnce.Do(func() { close(release) }) }
			var calls atomic.Int32
			rig := newTCPClientTestRig(t, 0, RemoteCallbacks{Handle: func(_ RemotePeer, request RemoteRequest) APIMessage {
				calls.Add(1)
				if request.ID == "blocked" {
					close(entered)
					<-release
				}
				return APIMessage{Version: 1, Type: "response", ID: request.ID}
			}})
			t.Cleanup(releaseBusiness)
			connection := acceptTCPClientTestConnection(t, rig)
			readTCPClientTestHandshake(t, connection)
			writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("blocked", method)))
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("请求worker没有进入阻塞窗口")
			}
			limit := tcpClientRequestQueueSize
			if method == "session.heartbeat" {
				limit = tcpClientHeartbeatQueueSize
			}
			var frames []byte
			for range limit + 1 {
				frames = append(frames, encodeTCPTestRequest(t, tcpTestRequest("queued", method))...)
			}
			writeTCPTestBytes(t, connection, frames)
			expectTCPTestEOF(t, connection)
			if disconnected := nextTCPClientDisconnect(t, rig); !strings.Contains(disconnected.reason, "请求处理队列已满") {
				t.Fatalf("请求背压没有及时断开：%+v", disconnected)
			}
			releaseBusiness()
			closeTCPClientTestAdapter(t, rig.adapter)
			if calls.Load() != 1 {
				t.Fatalf("上下文取消后仍执行旧排队请求：%d", calls.Load())
			}
		})
	}
}

func TestTCPClientRejectsInvalidIncomingAndOutgoingFrames(t *testing.T) {
	badUTF8 := []byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'}
	utf8Frame := make([]byte, len(badUTF8)+4)
	binary.BigEndian.PutUint32(utf8Frame, uint32(len(badUTF8)))
	copy(utf8Frame[4:], badUTF8)
	tests := []struct {
		name  string
		frame []byte
	}{
		{name: "零长度", frame: []byte{0, 0, 0, 0}},
		{name: "超长", frame: []byte{0, 4, 0, 1}},
		{name: "最大整数", frame: []byte{255, 255, 255, 255}},
		{name: "无效JSON", frame: []byte{0, 0, 0, 1, '{'}},
		{name: "非对象JSON", frame: []byte{0, 0, 0, 4, 'n', 'u', 'l', 'l'}},
		{name: "非UTF8", frame: utf8Frame},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			rig := newTCPClientTestRig(t, 0, RemoteCallbacks{Handle: func(_ RemotePeer, _ RemoteRequest) APIMessage {
				calls.Add(1)
				return APIMessage{}
			}})
			connection := acceptTCPClientTestConnection(t, rig)
			readTCPClientTestHandshake(t, connection)
			writeTCPTestBytes(t, connection, test.frame)
			expectTCPTestEOF(t, connection)
			nextTCPClientDisconnect(t, rig)
			if calls.Load() != 0 {
				t.Fatal("非法帧进入共享业务层")
			}
			select {
			case entry := <-rig.records:
				if entry.Source != "tcp" || entry.Level != "WARN" || entry.Meaning == "" {
					t.Fatalf("非法帧诊断错误：%+v", entry)
				}
			case <-time.After(time.Second):
				t.Fatal("缺少非法帧诊断")
			}
		})
	}
	for _, data := range []any{strings.Repeat("x", maxAPIFrameBytes), make(chan int)} {
		t.Run("拒绝过大或不可编码回应", func(t *testing.T) {
			rig := newTCPClientTestRig(t, 0, RemoteCallbacks{Handle: func(_ RemotePeer, request RemoteRequest) APIMessage {
				return APIMessage{Version: 1, Type: "response", ID: request.ID, Data: data}
			}})
			connection := acceptTCPClientTestConnection(t, rig)
			readTCPClientTestHandshake(t, connection)
			writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("bad-response", "state.get")))
			expectTCPTestEOF(t, connection)
			nextTCPClientDisconnect(t, rig)
		})
	}
}

func TestTCPClientReconnectUsesNewPeerAndDiscardsOldResults(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	peers := make(chan RemotePeer, 4)
	rig := newTCPClientTestRig(t, 0, RemoteCallbacks{Handle: func(peer RemotePeer, request RemoteRequest) APIMessage {
		peers <- peer
		if request.Method == "deferred" {
			return APIMessage{}
		}
		return APIMessage{Version: 1, Type: "response", ID: request.ID, Code: "OK"}
	}})
	first := acceptTCPClientTestConnection(t, rig)
	readTCPClientTestHandshake(t, first)
	oldEvents := <-rig.subscriptions
	writeTCPTestBytes(t, first, encodeTCPTestRequest(t, tcpTestRequest("old", "deferred")))
	oldPeer := <-peers
	for range 3 {
		if err := oldPeer.Send(APIMessage{Version: 1, Type: "result", ID: "old-queued"}); err != nil {
			t.Fatal(err)
		}
	}
	first.Close()
	disconnected := nextTCPClientDisconnect(t, rig)
	if disconnected.peerID != oldPeer.ID {
		t.Fatal("断线回调没有对应原peer")
	}
	second := acceptTCPClientTestConnection(t, rig)
	readTCPClientTestHandshake(t, second)
	newEvents := <-rig.subscriptions
	if err := oldPeer.Send(APIMessage{Version: 1, Type: "result", ID: "old-late"}); !errors.Is(err, errTCPClientClosed) {
		t.Fatalf("旧结果可以进入重连后的连接：%v", err)
	}
	oldEvents <- tcpClientTestSnapshot(100)
	newEvents <- tcpClientTestSnapshot(6)
	if message := readTCPTestMessage(t, second); message.Event != "state.changed" || message.Seq != 6 {
		t.Fatalf("新连接重放了旧队列或订阅：%+v", message)
	}
	writeTCPTestBytes(t, second, encodeTCPTestRequest(t, tcpTestRequest("new", "state.get")))
	if reply := readTCPTestMessage(t, second); reply.ID != "new" {
		t.Fatalf("新连接收到旧会话结果：%+v", reply)
	}
	if fresh := <-peers; fresh.ID == oldPeer.ID || fresh.ID == "" {
		t.Fatal("重连没有建立新的peer世代")
	}
	if rig.unsubscribed.Load() != 1 {
		t.Fatalf("旧连接订阅没有清理：%d", rig.unsubscribed.Load())
	}
}

func TestTCPClientSlowReceiverDisconnectsWithoutBlockingDevice(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	peers := make(chan RemotePeer, 1)
	rig := newTCPClientTestRig(t, 0, RemoteCallbacks{Handle: func(peer RemotePeer, _ RemoteRequest) APIMessage {
		peers <- peer
		return APIMessage{}
	}})
	connection := acceptTCPClientTestConnection(t, rig)
	readTCPClientTestHandshake(t, connection)
	if err := connection.SetReadBuffer(1024); err != nil {
		t.Fatal(err)
	}
	writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("capture", "state.get")))
	peer := <-peers
	data := strings.Repeat("x", 200*1024)
	startedAt := time.Now()
	var sendError error
	for range 500 {
		sendError = peer.Send(APIMessage{Version: 1, Type: "result", ID: "slow", Data: data})
		if sendError != nil {
			break
		}
	}
	if sendError == nil || time.Since(startedAt) > 500*time.Millisecond {
		t.Fatalf("慢上级阻塞发送者或队列没有边界：%v/%v", time.Since(startedAt), sendError)
	}
	if disconnected := nextTCPClientDisconnect(t, rig); disconnected.peerID != peer.ID || !strings.Contains(disconnected.reason, "接收过慢") {
		t.Fatalf("背压断线没有立即回报：%+v", disconnected)
	}
}

func TestTCPClientIdleAndPartialRequestReadTimeout(t *testing.T) {
	for _, frame := range [][]byte{{}, {0, 0, 0, 20, '{'}} {
		rig := newTCPClientTestRig(t, 60*time.Millisecond, RemoteCallbacks{})
		connection := acceptTCPClientTestConnection(t, rig)
		readTCPClientTestHandshake(t, connection)
		if len(frame) > 0 {
			writeTCPTestBytes(t, connection, frame)
		}
		expectTCPTestEOF(t, connection)
		nextTCPClientDisconnect(t, rig)
	}
}

func TestTCPClientParentCancellationAndConcurrentCloseJoinWorkers(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	rig := newTCPClientTestRig(t, 0, RemoteCallbacks{})
	connection := acceptTCPClientTestConnection(t, rig)
	readTCPClientTestHandshake(t, connection)
	var workers sync.WaitGroup
	for range 8 {
		workers.Add(1)
		go func() { defer workers.Done(); rig.adapter.Close() }()
	}
	joined := make(chan struct{})
	go func() { workers.Wait(); close(joined) }()
	select {
	case <-joined:
	case <-time.After(2 * time.Second):
		t.Fatal("并发Close没有回收客户端全部工作")
	}
	expectTCPTestEOF(t, connection)
	nextTCPClientDisconnect(t, rig)
	select {
	case event := <-rig.disconnected:
		t.Fatalf("同一连接重复回报断开：%+v", event)
	default:
	}
	if rig.unsubscribed.Load() != 1 || rig.adapter.currentStatus().Phase != "disabled" {
		t.Fatal("关闭未清理订阅或最终状态")
	}
}

func TestTCPClientInitialFailureRetriesAndParentCancellationInterruptsBackoff(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reservation.Addr().(*net.TCPAddr)
	reservation.Close()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	events := make(chan APIMessage)
	statuses := make(chan TransportStatus, 16)
	adapter := NewTCPClientAdapter(
		TCPSettings{Enabled: true, Host: "127.0.0.1", Port: address.Port},
		time.Second,
		RemoteCallbacks{
			Handle:    func(_ RemotePeer, _ RemoteRequest) APIMessage { return APIMessage{} },
			Snapshot:  func() APIMessage { return tcpClientTestSnapshot(5) },
			Subscribe: func() (<-chan APIMessage, func()) { return events, func() {} },
			Status:    func(_ string, status TransportStatus) { statuses <- status },
		},
	)
	t.Cleanup(func() { closeTCPClientTestAdapter(t, adapter) })
	if err := adapter.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case status := <-statuses:
			if status.Phase == "reconnecting" {
				goto retrying
			}
		case <-time.After(2 * time.Second):
			t.Fatal("初始拨号失败后没有进入重连")
		}
	}
retrying:
	listener, err := net.ListenTCP("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	if err := listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	connection, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	readTCPClientTestHandshake(t, connection)
	connection.Close()
	for {
		select {
		case status := <-statuses:
			if status.Phase == "reconnecting" {
				goto cancelBackoff
			}
		case <-time.After(2 * time.Second):
			t.Fatal("上级断开后没有进入重连")
		}
	}
cancelBackoff:
	startedAt := time.Now()
	cancel()
	closeTCPClientTestAdapter(t, adapter)
	if time.Since(startedAt) > 300*time.Millisecond {
		t.Fatal("父上下文取消没有中断退避等待")
	}
}
