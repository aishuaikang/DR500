package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	tcpClientQueueSize          = 64
	tcpClientRequestQueueSize   = 64
	tcpClientHeartbeatQueueSize = 16
)

var errTCPClientClosed = errors.New("TCP上报连接已关闭")

// TCPClientAdapter connects to one upstream controller. Each socket owns its
// peer, subscription, and queue; a reconnect never reuses an old session.
type TCPClientAdapter struct {
	settings  TCPSettings
	timeout   time.Duration
	callbacks RemoteCallbacks

	mu        sync.Mutex
	started   bool
	closed    bool
	ctx       context.Context
	cancel    context.CancelFunc
	peer      *tcpClientPeer
	status    TransportStatus
	wg        sync.WaitGroup
	closeDone chan struct{}
}

type tcpClientPeer struct {
	adapter       *TCPClientAdapter
	id            string
	conn          net.Conn
	ctx           context.Context
	cancel        context.CancelFunc
	queue         chan APIMessage
	requests      chan RemoteRequest
	heartbeats    chan RemoteRequest
	statusChanged chan struct{}

	sendMu        sync.Mutex
	stateInstance string
	stateSeq      uint64
	hasState      bool
	stopOnce      sync.Once
	reasonMu      sync.Mutex
	reason        string
}

type tcpClientHello struct {
	DeviceID                 string `json:"deviceId"`
	InstanceID               string `json:"instanceId"`
	Role                     string `json:"role"`
	ProtocolVersion          int    `json:"protocolVersion"`
	AuthenticationMethod     string `json:"authenticationMethod"`
	HeartbeatMethod          string `json:"heartbeatMethod"`
	HeartbeatIntervalSeconds int    `json:"heartbeatIntervalSeconds"`
	HeartbeatTimeoutSeconds  int    `json:"heartbeatTimeoutSeconds"`
}

func NewTCPClientAdapter(settings TCPSettings, timeout time.Duration, callbacks RemoteCallbacks) *TCPClientAdapter {
	settings.Host = strings.TrimSpace(settings.Host)
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	return &TCPClientAdapter{
		settings: settings, timeout: timeout, callbacks: callbacks,
		closeDone: make(chan struct{}),
		status: TransportStatus{
			Phase: "disabled", Address: net.JoinHostPort(settings.Host, strconv.Itoa(settings.Port)),
			Message: "TCP主动连接未启用",
		},
	}
}

func (adapter *TCPClientAdapter) Start(parent context.Context) error {
	adapter.mu.Lock()
	if adapter.started || adapter.closed {
		adapter.mu.Unlock()
		return errors.New("TCP主动连接已启动或已关闭，请创建新实例")
	}
	if err := parent.Err(); err != nil {
		adapter.mu.Unlock()
		return err
	}
	if err := adapter.validate(); err != nil {
		adapter.mu.Unlock()
		return err
	}
	adapter.started = true
	adapter.ctx, adapter.cancel = context.WithCancel(parent)
	if !adapter.settings.Enabled {
		adapter.mu.Unlock()
		adapter.reportPhase("disabled", "TCP主动连接未启用")
		return nil
	}
	adapter.wg.Add(1)
	adapter.mu.Unlock()
	go adapter.connectionLoop()
	return nil
}

func (adapter *TCPClientAdapter) validate() error {
	if !adapter.settings.Enabled {
		return nil
	}
	if adapter.settings.Host == "" || adapter.settings.Port < 1 || adapter.settings.Port > 65535 {
		return errors.New("请设置有效的上级TCP地址和端口")
	}
	if adapter.settings.TLS {
		return errors.New("TCP主动连接暂不支持TLS")
	}
	missingBusiness := adapter.callbacks.Handle == nil
	missingState := adapter.callbacks.Snapshot == nil || adapter.callbacks.Subscribe == nil
	if missingBusiness || missingState {
		return errors.New("TCP主动连接缺少业务或状态回调")
	}
	return nil
}

func (adapter *TCPClientAdapter) Close() {
	adapter.mu.Lock()
	if adapter.closed {
		done := adapter.closeDone
		adapter.mu.Unlock()
		<-done
		return
	}
	adapter.closed = true
	if adapter.cancel != nil {
		adapter.cancel()
	}
	peer := adapter.peer
	adapter.mu.Unlock()
	if peer != nil {
		peer.terminate("TCP主动连接已停止")
	}
	adapter.wg.Wait()
	adapter.reportPhase("disabled", "TCP主动连接已停止")
	close(adapter.closeDone)
}

func (adapter *TCPClientAdapter) currentStatus() TransportStatus {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	return adapter.status
}

// State sends never publish status. RX notifications and lifecycle transitions
// are serialized by the connection worker, without holding the adapter lock.
func (adapter *TCPClientAdapter) reportPhase(phase, message string) {
	adapter.mu.Lock()
	if adapter.closed && phase != "disabled" {
		adapter.mu.Unlock()
		return
	}
	status := adapter.status
	if status.Phase == phase && status.Message == message {
		adapter.mu.Unlock()
		return
	}
	status.Phase, status.Message = phase, message
	status.ClientCount = 0
	if phase == "connected" {
		status.ClientCount = 1
		status.ConnectedAt = time.Now().UTC().Format(time.RFC3339Nano)
		status.LastReceivedAt, status.LastSentAt = "", ""
	}
	adapter.status = status
	adapter.mu.Unlock()
	if adapter.callbacks.Status != nil {
		adapter.callbacks.Status("tcp", status)
	}
}

func tcpClientBackoff(attempt int) time.Duration {
	delay := time.Second
	for range min(max(attempt, 0), 5) {
		delay = min(delay*2, 30*time.Second)
	}
	return delay
}

func (adapter *TCPClientAdapter) waitReconnect(attempt int) bool {
	timer := time.NewTimer(tcpClientBackoff(attempt))
	defer timer.Stop()
	select {
	case <-adapter.ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (adapter *TCPClientAdapter) connectionLoop() {
	defer adapter.wg.Done()
	defer adapter.reportPhase("disabled", "TCP主动连接已停止")
	adapter.reportPhase("connecting", "正在连接上级TCP")
	address := net.JoinHostPort(adapter.settings.Host, strconv.Itoa(adapter.settings.Port))
	dialer := net.Dialer{Timeout: 5 * time.Second}
	attempt := 0
	for adapter.ctx.Err() == nil {
		conn, err := dialer.DialContext(adapter.ctx, "tcp", address)
		if err != nil {
			if adapter.ctx.Err() != nil {
				return
			}
			adapter.reportPhase("reconnecting", "连接上级TCP失败："+err.Error())
			if !adapter.waitReconnect(attempt) {
				return
			}
			attempt++
			continue
		}
		attempt = 0
		adapter.serveConnection(conn)
		if adapter.ctx.Err() != nil || !adapter.waitReconnect(attempt) {
			return
		}
	}
}

func (adapter *TCPClientAdapter) serveConnection(conn net.Conn) {
	ctx, cancel := context.WithCancel(adapter.ctx)
	peer := &tcpClientPeer{
		adapter: adapter, id: interfaceID(), conn: conn, ctx: ctx, cancel: cancel,
		queue: make(chan APIMessage, tcpClientQueueSize), statusChanged: make(chan struct{}, 1),
		requests:   make(chan RemoteRequest, tcpClientRequestQueueSize),
		heartbeats: make(chan RemoteRequest, tcpClientHeartbeatQueueSize),
	}
	adapter.mu.Lock()
	if adapter.closed || adapter.ctx.Err() != nil {
		adapter.mu.Unlock()
		peer.terminate("TCP主动连接已停止")
		return
	}
	adapter.peer = peer
	adapter.mu.Unlock()
	adapter.reportPhase("connected", "已连接上级TCP")

	events, unsubscribe := adapter.callbacks.Subscribe()
	if unsubscribe == nil {
		unsubscribe = func() {}
	}
	snapshot := adapter.callbacks.Snapshot()
	validSnapshot := snapshot.Version != 0 && snapshot.Type == "event" && snapshot.Event == "state.changed"
	if !validSnapshot {
		peer.terminate("TCP当前状态不可用")
	} else if err := peer.send(tcpClientHelloMessage(snapshot)); err == nil {
		_ = peer.send(snapshot)
	}
	var workers sync.WaitGroup
	if peer.ctx.Err() == nil {
		workers.Add(5)
		go func() { defer workers.Done(); peer.writeLoop() }()
		go func() { defer workers.Done(); peer.readLoop() }()
		go func() { defer workers.Done(); peer.requestLoop(peer.requests) }()
		go func() { defer workers.Done(); peer.requestLoop(peer.heartbeats) }()
		go func() { defer workers.Done(); peer.reportLoop(events) }()
	}
	peer.waitForDisconnect()
	peer.terminate("TCP主动连接已停止")
	unsubscribe()
	adapter.mu.Lock()
	if adapter.peer == peer {
		adapter.peer = nil
	}
	adapter.mu.Unlock()
	if adapter.callbacks.Disconnected != nil {
		adapter.callbacks.Disconnected("tcp", peer.id, peer.stopReason())
	}
	adapter.reportPhase("reconnecting", peer.stopReason())
	workers.Wait()
}

func (peer *tcpClientPeer) waitForDisconnect() {
	lastReceived := ""
	for peer.ctx.Err() == nil {
		select {
		case <-peer.ctx.Done():
			return
		case <-peer.statusChanged:
			peer.adapter.mu.Lock()
			current := peer.adapter.peer == peer && peer.ctx.Err() == nil
			status := peer.adapter.status
			peer.adapter.mu.Unlock()
			freshTraffic := status.LastReceivedAt != "" && status.LastReceivedAt != lastReceived
			if current && freshTraffic && peer.adapter.callbacks.Status != nil {
				lastReceived = status.LastReceivedAt
				peer.adapter.callbacks.Status("tcp", status)
			}
		}
	}
}

func tcpClientHelloMessage(snapshot APIMessage) APIMessage {
	var state struct {
		InstanceID string            `json:"instanceId"`
		Settings   InterfaceSettings `json:"settings"`
	}
	switch data := snapshot.Data.(type) {
	case InterfaceState:
		state.InstanceID, state.Settings = data.InstanceID, data.Settings
	case *InterfaceState:
		if data != nil {
			state.InstanceID, state.Settings = data.InstanceID, data.Settings
		}
	default:
		if body, err := json.Marshal(snapshot.Data); err == nil {
			_ = json.Unmarshal(body, &state)
		}
	}
	instanceID := snapshot.InstanceID
	if instanceID == "" {
		instanceID = state.InstanceID
	}
	interval, timeout := state.Settings.HeartbeatIntervalSeconds, state.Settings.HeartbeatTimeoutSeconds
	if interval <= 0 {
		interval = 2
	}
	if timeout <= 0 {
		timeout = 6
	}
	return APIMessage{
		Version: 1, Type: "event", Event: "service.hello", InstanceID: instanceID,
		Time: time.Now().UTC().Format(time.RFC3339Nano),
		Data: tcpClientHello{
			DeviceID: state.Settings.DeviceID, InstanceID: instanceID, Role: "client", ProtocolVersion: 1,
			AuthenticationMethod: "session.open", HeartbeatMethod: "session.heartbeat",
			HeartbeatIntervalSeconds: interval, HeartbeatTimeoutSeconds: timeout,
		},
	}
}

func (peer *tcpClientPeer) terminate(reason string) {
	peer.stopOnce.Do(func() {
		peer.reasonMu.Lock()
		peer.reason = reason
		peer.reasonMu.Unlock()
		peer.cancel()
		peer.conn.Close()
	})
}

func (peer *tcpClientPeer) stopReason() string {
	peer.reasonMu.Lock()
	defer peer.reasonMu.Unlock()
	return peer.reason
}

func (peer *tcpClientPeer) send(message APIMessage) error {
	if message.Version == 0 || message.Type == "" {
		return nil
	}
	peer.sendMu.Lock()
	defer peer.sendMu.Unlock()
	if peer.ctx.Err() != nil {
		return errTCPClientClosed
	}
	isState := message.Type == "event" && message.Event == "state.changed"
	duplicateState := peer.hasState && message.InstanceID == peer.stateInstance && message.Seq <= peer.stateSeq
	if isState && duplicateState {
		return nil
	}
	select {
	case peer.queue <- message:
		if isState {
			peer.stateInstance, peer.stateSeq, peer.hasState = message.InstanceID, message.Seq, true
		}
		return nil
	default:
		peer.terminate("上级TCP接收过慢，已断开并等待重新同步")
		return errors.New("上级TCP接收队列已满")
	}
}

func (peer *tcpClientPeer) reportLoop(events <-chan APIMessage) {
	for {
		select {
		case <-peer.ctx.Done():
			return
		case message, open := <-events:
			if !open {
				peer.terminate("TCP状态订阅已结束")
				return
			}
			if message.Type != "event" || message.Event != "state.changed" {
				continue
			}
			if err := peer.send(message); err != nil {
				return
			}
		}
	}
}

func (peer *tcpClientPeer) recordInvalid(message string) {
	if peer.adapter.callbacks.Record != nil {
		peer.adapter.callbacks.Record(InterfaceLogEntry{Source: "tcp", Level: "WARN", Meaning: message})
	}
}

func (peer *tcpClientPeer) traffic(received bool) {
	peer.adapter.mu.Lock()
	if peer.adapter.peer != peer || peer.ctx.Err() != nil {
		peer.adapter.mu.Unlock()
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if received {
		peer.adapter.status.LastReceivedAt = now
	} else {
		peer.adapter.status.LastSentAt = now
	}
	peer.adapter.mu.Unlock()
	if received {
		select {
		case peer.statusChanged <- struct{}{}:
		default:
		}
	}
}

func (peer *tcpClientPeer) readLoop() {
	header := make([]byte, 4)
	for {
		if err := peer.conn.SetReadDeadline(time.Now().Add(peer.adapter.timeout)); err != nil {
			peer.terminate("上级TCP读取失败：" + err.Error())
			return
		}
		if _, err := io.ReadFull(peer.conn, header); err != nil {
			peer.terminate("上级TCP连接断开：" + err.Error())
			return
		}
		length := binary.BigEndian.Uint32(header)
		if length == 0 || length > maxAPIFrameBytes {
			peer.terminate("上级TCP消息长度无效")
			peer.recordInvalid("上级TCP消息长度无效")
			return
		}
		body := make([]byte, int(length))
		if _, err := io.ReadFull(peer.conn, body); err != nil {
			peer.terminate("上级TCP消息读取失败：" + err.Error())
			return
		}
		var request RemoteRequest
		trimmed := bytes.TrimSpace(body)
		object := len(trimmed) > 0 && trimmed[0] == '{'
		if !utf8.Valid(body) || !object || json.Unmarshal(body, &request) != nil {
			peer.terminate("上级TCP业务JSON无效")
			peer.recordInvalid("上级TCP业务JSON无效")
			return
		}
		peer.traffic(true)
		if !peer.enqueueRequest(request) {
			return
		}
	}
}

// Socket reads never wait for business work such as journal fsync. The reader
// must still detect EOF while a command is being prepared by the shared service.
func (peer *tcpClientPeer) enqueueRequest(request RemoteRequest) bool {
	queue := peer.requests
	if request.Method == "session.heartbeat" {
		queue = peer.heartbeats
	}
	select {
	case <-peer.ctx.Done():
		return false
	case queue <- request:
		return true
	default:
		peer.terminate("上级TCP请求处理队列已满")
		peer.recordInvalid("上级TCP请求处理队列已满")
		return false
	}
}

func (peer *tcpClientPeer) requestLoop(requests <-chan RemoteRequest) {
	remote := RemotePeer{Transport: "tcp", ID: peer.id, Send: peer.send}
	for {
		select {
		case <-peer.ctx.Done():
			return
		case request := <-requests:
			if peer.ctx.Err() != nil {
				return
			}
			message := peer.adapter.callbacks.Handle(remote, request)
			if peer.ctx.Err() != nil {
				return
			}
			if err := peer.send(message); err != nil {
				return
			}
		}
	}
}

func (peer *tcpClientPeer) writeLoop() {
	for {
		select {
		case <-peer.ctx.Done():
			return
		case message := <-peer.queue:
			if peer.ctx.Err() != nil {
				return
			}
			body, err := json.Marshal(message)
			if err != nil || len(body) > maxAPIFrameBytes {
				peer.terminate("TCP上报消息过大或编码失败")
				peer.recordInvalid("TCP上报消息过大或编码失败")
				return
			}
			frame := make([]byte, len(body)+4)
			binary.BigEndian.PutUint32(frame[:4], uint32(len(body)))
			copy(frame[4:], body)
			if err := peer.conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
				peer.terminate("上级TCP写入失败：" + err.Error())
				return
			}
			for len(frame) > 0 {
				written, err := peer.conn.Write(frame)
				if err != nil || written == 0 {
					peer.terminate(fmt.Sprintf("上级TCP写入中断：%v", err))
					return
				}
				frame = frame[written:]
			}
			peer.traffic(false)
		}
	}
}
