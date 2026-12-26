package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/packets"
	"github.com/eclipse/paho.golang/paho"
)

const (
	mqttCriticalQueueSize  = 128
	mqttTelemetryQueueSize = 64
	mqttIncomingQueueSize  = 64
	mqttSyncEventLimit     = 32
	mqttPeerLimit          = 128
	mqttPacketTimeout      = 3 * time.Second
)

var errMQTTUnavailable = errors.New("MQTT 连接当前不可用")

type mqttPublication struct {
	generation uint64
	topic      string
	payload    []byte
	qos        byte
	retain     bool
	audit      bool
}

type mqttIncoming struct {
	generation uint64
	topic      string
	payload    []byte
	retained   bool
	expired    bool
}

type mqttConnection struct {
	manager    *autopaho.ConnectionManager
	generation uint64
	ctx        context.Context
}

// MQTTAdapter owns one Broker connection. Control sessions and application
// heartbeat deadlines belong to the shared InterfaceService.
type MQTTAdapter struct {
	settings  MQTTSettings
	deviceID  string
	baseTopic string
	serverURL *url.URL
	tlsConfig *tls.Config
	callbacks RemoteCallbacks

	mu                sync.Mutex
	statusMu          sync.Mutex
	started           bool
	closed            bool
	startDone         chan struct{}
	closeOnce         sync.Once
	ctx               context.Context
	cancel            context.CancelFunc
	manager           *autopaho.ConnectionManager
	connectionCancel  context.CancelFunc
	connectionContext context.Context
	rawConn           net.Conn
	generation        uint64
	online            bool
	ready             bool
	peers             map[string]string
	status            TransportStatus
	pendingEvents     []APIMessage
	syncOverflow      bool
	instanceID        string
	stateSeq          uint64

	up         chan mqttConnection
	incoming   chan mqttIncoming
	heartbeats chan mqttIncoming
	critical   chan mqttPublication
	telemetry  chan mqttPublication
	wg         sync.WaitGroup
}

func NewMQTTAdapter(
	settings MQTTSettings,
	deviceID string,
	callbacks RemoteCallbacks,
) (*MQTTAdapter, error) {
	if !mqttTopicSegment(deviceID) {
		return nil, errors.New("MQTT 设备标识不能为空或包含主题分隔符")
	}
	if settings.TopicPrefix == "" {
		settings.TopicPrefix = "dr500/v1"
	}
	settings.TopicPrefix = strings.Trim(settings.TopicPrefix, "/")
	for _, part := range strings.Split(settings.TopicPrefix, "/") {
		if !mqttTopicSegment(part) {
			return nil, errors.New("MQTT 主题前缀包含无效字符")
		}
	}
	if settings.ClientID == "" {
		settings.ClientID = "dr500-" + deviceID
	}
	if !mqttTopicSegment(settings.ClientID) {
		return nil, errors.New("MQTT Client ID 包含无效字符")
	}
	if settings.KeepAliveSeconds == 0 {
		settings.KeepAliveSeconds = 30
	}
	if settings.KeepAliveSeconds < 1 || settings.KeepAliveSeconds > 65535 {
		return nil, errors.New("MQTT Broker Keep Alive 必须为 1–65535 秒")
	}
	adapter := &MQTTAdapter{
		settings:      settings,
		deviceID:      deviceID,
		baseTopic:     settings.TopicPrefix + "/" + deviceID,
		callbacks:     callbacks,
		startDone:     make(chan struct{}),
		peers:         make(map[string]string),
		pendingEvents: []APIMessage{},
		up:            make(chan mqttConnection, 4),
		incoming:      make(chan mqttIncoming, mqttIncomingQueueSize),
		heartbeats:    make(chan mqttIncoming, mqttIncomingQueueSize),
		critical:      make(chan mqttPublication, mqttCriticalQueueSize),
		telemetry:     make(chan mqttPublication, mqttTelemetryQueueSize),
		status:        TransportStatus{Phase: "disabled", Message: "MQTT 接口未启用"},
	}
	if !settings.Enabled {
		return adapter, nil
	}
	serverURL, err := mqttBrokerURL(settings.BrokerURL)
	if err != nil {
		return nil, err
	}
	adapter.serverURL = serverURL
	adapter.status.Address = serverURL.String()
	adapter.tlsConfig, err = mqttTLSConfig(settings, serverURL)
	if err != nil {
		return nil, err
	}
	return adapter, nil
}

func (a *MQTTAdapter) Start(parent context.Context) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("MQTT 适配器已停止，请重新创建")
	}
	if a.started {
		a.mu.Unlock()
		return nil
	}
	a.started = true
	a.ctx, a.cancel = context.WithCancel(parent)
	a.mu.Unlock()
	defer close(a.startDone)
	if !a.settings.Enabled {
		a.reportStatus(0, "disabled", "MQTT 接口未启用")
		return nil
	}

	var events <-chan APIMessage
	unsubscribe := func() {}
	if a.callbacks.Subscribe != nil {
		events, unsubscribe = a.callbacks.Subscribe()
		if unsubscribe == nil {
			unsubscribe = func() {}
		}
	}
	a.wg.Go(func() { a.connectionLoop() })
	a.wg.Go(func() { a.receiveLoop(a.incoming) })
	a.wg.Go(func() { a.receiveLoop(a.heartbeats) })
	a.wg.Go(func() { a.publishLoop() })
	a.wg.Go(func() {
		defer unsubscribe()
		a.eventLoop(events)
	})
	a.wg.Go(func() {
		<-a.ctx.Done()
		a.connectionLost("MQTT 接口已停止")
	})

	a.reportStatus(0, "connecting", "正在连接 MQTT Broker")
	manager, err := autopaho.NewConnection(a.ctx, a.clientConfig())
	if err != nil {
		a.cancel()
		a.wg.Wait()
		a.reportStatus(0, "error", "MQTT 客户端启动失败")
		return fmt.Errorf("MQTT 客户端启动失败：%w", err)
	}
	a.mu.Lock()
	a.manager = manager
	a.mu.Unlock()
	return nil
}

func (a *MQTTAdapter) Close() {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		started, cancel := a.started, a.cancel
		a.mu.Unlock()
		if !started {
			a.reportStatus(0, "disabled", "MQTT 接口已停止")
			return
		}
		if cancel != nil {
			cancel()
		}
		<-a.startDone
		a.mu.Lock()
		manager, conn := a.manager, a.rawConn
		a.mu.Unlock()
		if conn != nil {
			_ = conn.Close()
		}
		if manager != nil {
			ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			_ = manager.Disconnect(ctx)
			stop()
		}
		a.wg.Wait()
		a.reportStatus(0, "disabled", "MQTT 接口已停止")
	})
}

func (a *MQTTAdapter) clientConfig() autopaho.ClientConfig {
	offline, _ := json.Marshal(map[string]any{
		"online": false, "deviceId": a.deviceID,
	})
	zero := uint32(0)
	maxPacket := uint32(maxAPIFrameBytes + 4096)
	return autopaho.ClientConfig{
		ServerUrls:                    []*url.URL{a.serverURL},
		TlsCfg:                        a.tlsConfig,
		KeepAlive:                     uint16(a.settings.KeepAliveSeconds),
		CleanStartOnInitialConnection: true,
		SessionExpiryInterval:         0,
		ConnectTimeout:                5 * time.Second,
		ReconnectBackoff:              mqttReconnectBackoff,
		ConnectUsername:               a.settings.Username,
		ConnectPassword:               []byte(a.settings.Password),
		WillMessage: &paho.WillMessage{
			Topic: a.baseTopic + "/availability", Payload: offline, QoS: 1, Retain: true,
		},
		WillProperties: &paho.WillProperties{WillDelayInterval: &zero},
		ConnectPacketBuilder: func(packet *paho.Connect, _ *url.URL) (*paho.Connect, error) {
			// Clean every reconnect too: no old command delivery or MQTT session recovery.
			packet.CleanStart = true
			if packet.Properties == nil {
				packet.Properties = &paho.ConnectProperties{}
			}
			packet.Properties.SessionExpiryInterval = &zero
			packet.Properties.MaximumPacketSize = &maxPacket
			return packet, nil
		},
		DisconnectPacketBuilder: func() *paho.Disconnect {
			// MQTT 5 reason 0x04 requests the offline Will even on graceful shutdown.
			return &paho.Disconnect{ReasonCode: 0x04}
		},
		AttemptConnection: a.dialBroker,
		OnConnectionUp:    a.connectionUp,
		OnConnectionDown: func() bool {
			a.connectionLost("MQTT Broker 连接中断")
			a.reportStatus(0, "reconnecting", "MQTT 连接中断，正在重连")
			return a.ctx.Err() == nil
		},
		OnConnectError: func(error) {
			a.reportStatus(0, "reconnecting", "MQTT 连接失败，请检查地址、凭据及证书")
		},
		ClientConfig: paho.ClientConfig{
			ClientID:          a.settings.ClientID,
			PacketTimeout:     mqttPacketTimeout,
			OnPublishReceived: []func(paho.PublishReceived) (bool, error){a.receive},
		},
	}
}

func (a *MQTTAdapter) dialBroker(
	ctx context.Context,
	_ autopaho.ClientConfig,
	address *url.URL,
) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	dialer := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", address.Host)
	if err != nil {
		return nil, err
	}
	if address.Scheme == "mqtts" {
		tlsConn := tls.Client(conn, a.tlsConfig.Clone())
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		conn = tlsConn
	}
	conn = packets.NewThreadSafeConn(&mqttDeadlineConn{Conn: conn})
	a.mu.Lock()
	a.rawConn = conn
	a.mu.Unlock()
	return conn, nil
}

func (a *MQTTAdapter) connectionUp(manager *autopaho.ConnectionManager, _ *paho.Connack) {
	a.mu.Lock()
	if a.closed || a.ctx.Err() != nil {
		a.mu.Unlock()
		return
	}
	a.generation++
	generation := a.generation
	a.manager = manager
	ctx, cancel := context.WithCancel(a.ctx)
	a.connectionContext, a.connectionCancel = ctx, cancel
	a.online, a.ready = true, false
	a.pendingEvents = []APIMessage{}
	a.syncOverflow = false
	a.instanceID, a.stateSeq = "", 0
	a.status.ConnectedAt = time.Now().UTC().Format(time.RFC3339Nano)
	a.drainPublicationsLocked()
	a.mu.Unlock()
	select {
	case a.up <- mqttConnection{manager: manager, generation: generation, ctx: ctx}:
	case <-a.ctx.Done():
	}
}

func (a *MQTTAdapter) connectionLost(reason string) {
	a.mu.Lock()
	wasOnline := a.online
	a.online, a.ready = false, false
	if a.connectionCancel != nil {
		a.connectionCancel()
	}
	peers := make([]string, 0, len(a.peers))
	for _, peerID := range a.peers {
		peers = append(peers, peerID)
	}
	a.peers = make(map[string]string)
	a.mu.Unlock()
	// The shared handler schedules closure; no device I/O runs in this callback.
	if a.callbacks.Disconnected != nil {
		for _, peerID := range peers {
			a.callbacks.Disconnected("mqtt", peerID, reason)
		}
	}
	if wasOnline {
		a.record(InterfaceLogEntry{Level: "WARN", Meaning: reason})
	}
}

func (a *MQTTAdapter) connectionLoop() {
	for {
		select {
		case <-a.ctx.Done():
			return
		case connection := <-a.up:
			a.initializeConnection(connection)
		}
	}
}

func (a *MQTTAdapter) initializeConnection(connection mqttConnection) {
	ctx, cancel := context.WithTimeout(connection.ctx, 5*time.Second)
	defer cancel()
	suback, err := connection.manager.Subscribe(ctx, &paho.Subscribe{
		Subscriptions: []paho.SubscribeOptions{
			{Topic: a.baseTopic + "/clients/+/request", QoS: 1, RetainAsPublished: true},
			{Topic: a.baseTopic + "/clients/+/heartbeat", QoS: 0, RetainAsPublished: true},
		},
	})
	if err == nil {
		for _, reason := range suback.Reasons {
			if reason >= 0x80 {
				err = errors.New("MQTT Broker 拒绝主题订阅")
			}
		}
	}
	if err != nil {
		if connection.ctx.Err() == nil {
			a.forceReconnect(connection.generation, "MQTT 主题订阅失败")
		}
		return
	}
	snapshot := APIMessage{Version: 1, Type: "event", Event: "state.changed"}
	if a.callbacks.Snapshot != nil {
		snapshot = a.callbacks.Snapshot()
	}
	snapshot.Event = "state.changed"
	snapshotPayload, err := json.Marshal(snapshot)
	if err != nil || len(snapshotPayload) > maxAPIFrameBytes {
		a.forceReconnect(connection.generation, "MQTT 状态快照无法编码或过大")
		return
	}
	a.mu.Lock()
	valid := a.online && a.generation == connection.generation && connection.ctx.Err() == nil
	if !valid || a.syncOverflow {
		a.mu.Unlock()
		if valid {
			a.forceReconnect(connection.generation, "MQTT 状态同步缓冲溢出，正在重新同步")
		}
		return
	}
	a.instanceID, a.stateSeq = snapshot.InstanceID, snapshot.Seq
	a.critical <- mqttPublication{
		generation: connection.generation, topic: a.baseTopic + "/state",
		payload: snapshotPayload, qos: 1, retain: true,
	}
	for _, message := range a.pendingEvents {
		if !a.queueEventLocked(message) {
			a.syncOverflow = true
		}
	}
	if a.syncOverflow {
		a.mu.Unlock()
		a.forceReconnect(connection.generation, "MQTT 状态同步消息无法排队，正在重新同步")
		return
	}
	a.pendingEvents = []APIMessage{}
	a.ready = true
	online, _ := json.Marshal(map[string]any{
		"online": true, "deviceId": a.deviceID, "time": time.Now().UTC().Format(time.RFC3339Nano),
	})
	a.critical <- mqttPublication{
		generation: connection.generation, topic: a.baseTopic + "/availability",
		payload: online, qos: 1, retain: true,
	}
	a.mu.Unlock()
	a.reportStatus(connection.generation, "connected", "MQTT 已连接，已订阅上级控制主题")
	a.record(InterfaceLogEntry{Level: "INFO", Meaning: "MQTT 已连接，上级控制主题订阅成功"})
}

func (a *MQTTAdapter) receive(received paho.PublishReceived) (bool, error) {
	packet := received.Packet
	_, kind, ok := a.clientTopic(packet.Topic)
	if !ok {
		return false, nil
	}
	a.mu.Lock()
	generation, active := a.generation, a.online
	a.mu.Unlock()
	if !active {
		return true, nil
	}
	if len(packet.Payload) > maxAPIFrameBytes {
		a.record(InterfaceLogEntry{Level: "WARN", Meaning: "拒绝超过长度上限的 MQTT 请求"})
		return true, nil
	}
	expired := packet.Properties != nil && packet.Properties.MessageExpiry != nil &&
		*packet.Properties.MessageExpiry == 0
	incoming := mqttIncoming{
		generation: generation, topic: packet.Topic,
		payload: append([]byte(nil), packet.Payload...), retained: packet.Retain, expired: expired,
	}
	target := a.incoming
	if kind == "heartbeat" {
		target = a.heartbeats
	}
	select {
	case target <- incoming:
	case <-a.ctx.Done():
	default:
		a.forceReconnect(generation, "MQTT 请求处理队列已满")
	}
	return true, nil
}

func (a *MQTTAdapter) receiveLoop(input <-chan mqttIncoming) {
	for {
		select {
		case <-a.ctx.Done():
			return
		case incoming := <-input:
			a.handleIncoming(incoming)
		}
	}
}

func (a *MQTTAdapter) handleIncoming(incoming mqttIncoming) {
	clientID, kind, ok := a.clientTopic(incoming.topic)
	if !ok {
		return
	}
	var request RemoteRequest
	if err := json.Unmarshal(incoming.payload, &request); err != nil {
		a.reject(incoming, clientID, kind, request, "INVALID_ARGUMENT", "MQTT 请求不是有效的 JSON")
		return
	}
	if incoming.retained {
		a.reject(incoming, clientID, kind, request, "RETAINED_REQUEST", "拒绝保留的 MQTT 控制请求")
		return
	}
	if incoming.expired || (!request.ExpiresAt.IsZero() && !time.Now().Before(request.ExpiresAt)) {
		a.reject(incoming, clientID, kind, request, "EXPIRED", "MQTT 请求已过期")
		return
	}
	if request.ClientID != clientID {
		a.reject(incoming, clientID, kind, request, "UNAUTHENTICATED", "请求身份与 MQTT 主题不一致")
		return
	}
	isHeartbeat := request.Method == "session.heartbeat"
	if (kind == "heartbeat") != isHeartbeat {
		a.reject(incoming, clientID, kind, request, "INVALID_ARGUMENT", "请求方法与 MQTT 主题不一致")
		return
	}
	a.mu.Lock()
	valid := a.ready && a.online && a.generation == incoming.generation && !a.closed
	peerID, exists := a.peers[clientID]
	if valid && !exists {
		if len(a.peers) >= mqttPeerLimit {
			valid = false
		} else {
			peerID = fmt.Sprintf("mqtt/%d/%s", incoming.generation, clientID)
			a.peers[clientID] = peerID
		}
	}
	a.mu.Unlock()
	if !valid {
		return
	}
	peer := RemotePeer{
		Transport: "mqtt", ID: peerID, ClientID: clientID,
		Send: func(message APIMessage) error {
			channel := "response"
			if message.Method == "session.heartbeat" {
				channel = "heartbeat_ack"
			}
			return a.sendReply(incoming.generation, clientID, channel, message)
		},
	}
	a.record(InterfaceLogEntry{
		Direction: "RX", ClientID: clientID, RequestID: request.ID,
		Level: "INFO", Meaning: mqttMethodMeaning(request.Method),
		Payload: mqttLogPayload(incoming.payload),
	})
	result := APIMessage{
		Version: 1, Type: "response", ID: request.ID, Method: request.Method,
		Code: "UNAVAILABLE", Message: "控制服务尚未就绪",
	}
	if a.callbacks.Handle != nil {
		result = a.callbacks.Handle(peer, request)
	}
	if result.Version == 0 || result.Type == "" {
		return
	}
	if result.Method == "" {
		result.Method = request.Method
	}
	if result.ID == "" {
		result.ID = request.ID
	}
	_ = peer.Send(result)
}

func (a *MQTTAdapter) reject(
	incoming mqttIncoming,
	clientID string,
	kind string,
	request RemoteRequest,
	code string,
	message string,
) {
	a.record(InterfaceLogEntry{
		Direction: "RX", ClientID: clientID, RequestID: request.ID,
		Level: "WARN", Meaning: message,
	})
	replyChannel := "response"
	if kind == "heartbeat" {
		replyChannel = "heartbeat_ack"
	}
	_ = a.sendReply(incoming.generation, clientID, replyChannel, APIMessage{
		Version: 1, Type: "response", ID: request.ID, Method: request.Method,
		Code: code, Message: message,
	})
}

func (a *MQTTAdapter) sendReply(generation uint64, clientID, channel string, message APIMessage) error {
	payload, err := json.Marshal(message)
	if err != nil || len(payload) > maxAPIFrameBytes {
		return errors.New("MQTT 应答无法编码或超过长度上限")
	}
	qos := byte(1)
	if channel == "heartbeat_ack" {
		qos = 0
	}
	a.mu.Lock()
	valid := a.ready && a.online && !a.closed && generation == a.generation
	if !valid {
		a.mu.Unlock()
		return errMQTTUnavailable
	}
	publication := mqttPublication{
		generation: generation, topic: a.baseTopic + "/clients/" + clientID + "/" + channel,
		payload: payload, qos: qos, audit: message.Type != "event" && message.Event == "",
	}
	select {
	case a.critical <- publication:
		a.mu.Unlock()
		return nil
	default:
		a.mu.Unlock()
		a.forceReconnect(generation, "MQTT 应答队列已满")
		return errors.New("MQTT 应答队列已满")
	}
}

func (a *MQTTAdapter) eventLoop(events <-chan APIMessage) {
	for {
		select {
		case <-a.ctx.Done():
			return
		case message, ok := <-events:
			if !ok {
				return
			}
			a.mu.Lock()
			if !a.ready {
				if a.online && message.Event != "log" {
					if len(a.pendingEvents) < mqttSyncEventLimit {
						a.pendingEvents = append(a.pendingEvents, message)
					} else {
						a.syncOverflow = true
					}
				}
				a.mu.Unlock()
				continue
			}
			queued := a.queueEventLocked(message)
			generation := a.generation
			a.mu.Unlock()
			if !queued && message.Event != "log" {
				a.forceReconnect(generation, "MQTT 业务事件缓冲溢出，正在重新同步")
			}
		}
	}
}

func (a *MQTTAdapter) queueEventLocked(message APIMessage) bool {
	if message.Event != "log" {
		sameInstance := message.InstanceID != "" && message.InstanceID == a.instanceID
		if sameInstance && message.Seq <= a.stateSeq {
			return true
		}
	}
	payload, err := json.Marshal(message)
	if err != nil || len(payload) > maxAPIFrameBytes {
		return false
	}
	publication := mqttPublication{generation: a.generation, payload: payload, qos: 1}
	queue := a.critical
	switch message.Event {
	case "state.changed":
		publication.topic, publication.retain = a.baseTopic+"/state", true
	case "log":
		publication.topic, publication.qos = a.baseTopic+"/logs", 0
		queue = a.telemetry
	default:
		publication.topic = a.baseTopic + "/events"
	}
	select {
	case queue <- publication:
		if message.Event != "log" {
			a.instanceID, a.stateSeq = message.InstanceID, message.Seq
		}
		return true
	default:
		// Business event gaps are observable; clients can resynchronize using state.get.
		// Logs are deliberately expendable and never hold up control replies.
		if message.Event != "log" {
			a.syncOverflow = true
		}
		return false
	}
}

func (a *MQTTAdapter) publishLoop() {
	for {
		var publication mqttPublication
		select {
		case <-a.ctx.Done():
			return
		case publication = <-a.critical:
		default:
			select {
			case <-a.ctx.Done():
				return
			case publication = <-a.critical:
			case publication = <-a.telemetry:
			}
		}
		a.mu.Lock()
		valid := a.online && publication.generation == a.generation && !a.closed
		ctx, manager := a.connectionContext, a.manager
		a.mu.Unlock()
		if !valid || manager == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, mqttPacketTimeout)
		response, err := manager.Publish(ctx, &paho.Publish{
			Topic: publication.topic, Payload: publication.payload,
			QoS: publication.qos, Retain: publication.retain,
			Properties: &paho.PublishProperties{ContentType: "application/json"},
		})
		cancel()
		if err == nil && response != nil && response.ReasonCode >= 0x80 {
			err = errors.New("MQTT Broker 拒绝消息发布")
		}
		if err != nil {
			a.forceReconnect(publication.generation, "MQTT 发布失败，正在重新连接")
			continue
		}
		// Subscription pushes also use /clients/.../response. Auditing those
		// pushes would create another log/state update and publish indefinitely.
		if publication.audit {
			a.record(InterfaceLogEntry{
				Direction: "TX", Level: "INFO", Meaning: "发送 MQTT 业务应答",
				Payload: mqttLogPayload(publication.payload),
			})
		}
	}
}

func (a *MQTTAdapter) drainPublicationsLocked() {
	for {
		select {
		case <-a.critical:
		default:
			goto telemetry
		}
	}
telemetry:
	for {
		select {
		case <-a.telemetry:
		default:
			return
		}
	}
}

func (a *MQTTAdapter) forceReconnect(generation uint64, reason string) {
	a.mu.Lock()
	conn := a.rawConn
	valid := generation == a.generation && a.online
	a.mu.Unlock()
	if !valid {
		return
	}
	a.connectionLost(reason)
	a.reportStatus(generation, "reconnecting", reason)
	if conn != nil {
		_ = conn.Close()
	}
}

func (a *MQTTAdapter) reportStatus(generation uint64, phase, message string) {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	a.mu.Lock()
	stale := generation != 0 && generation != a.generation
	unavailable := phase == "connected" && (!a.online || !a.ready)
	stopped := a.closed && phase != "disabled"
	if stale || unavailable || stopped {
		a.mu.Unlock()
		return
	}
	if phase != "" {
		a.status.Phase, a.status.Message = phase, message
	}
	a.status.ClientCount = len(a.peers)
	status := a.status
	a.mu.Unlock()
	if a.callbacks.Status != nil {
		a.callbacks.Status("mqtt", status)
	}
}

func (a *MQTTAdapter) record(entry InterfaceLogEntry) {
	entry.Source = "mqtt"
	if entry.Time == "" {
		entry.Time = time.Now().UTC().Format(time.RFC3339Nano)
	}
	a.mu.Lock()
	switch entry.Direction {
	case "RX":
		a.status.LastReceivedAt = entry.Time
	case "TX":
		a.status.LastSentAt = entry.Time
	}
	a.mu.Unlock()
	if a.callbacks.Record != nil {
		a.callbacks.Record(entry)
	}
	if entry.Direction != "" {
		a.reportStatus(0, "", "")
	}
}

func (a *MQTTAdapter) clientTopic(topic string) (string, string, bool) {
	prefix := a.baseTopic + "/clients/"
	if !strings.HasPrefix(topic, prefix) {
		return "", "", false
	}
	parts := strings.Split(strings.TrimPrefix(topic, prefix), "/")
	if len(parts) != 2 || !mqttTopicSegment(parts[0]) {
		return "", "", false
	}
	switch parts[1] {
	case "request", "heartbeat":
		return parts[0], parts[1], true
	default:
		return "", "", false
	}
}

func mqttBrokerURL(address string) (*url.URL, error) {
	value, err := url.Parse(address)
	if err != nil {
		return nil, errors.New("MQTT Broker 地址格式无效")
	}
	validScheme := value.Scheme == "mqtt" || value.Scheme == "mqtts"
	invalidRoute := value.Path != "" && value.Path != "/"
	hasExtras := value.User != nil || value.RawQuery != "" || value.Fragment != ""
	if !validScheme || value.Hostname() == "" || invalidRoute || hasExtras {
		return nil, errors.New("MQTT Broker 需为 mqtt:// 或 mqtts:// 地址，凭据请单独填写")
	}
	port := value.Port()
	if port == "" {
		port = "1883"
		if value.Scheme == "mqtts" {
			port = "8883"
		}
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return nil, errors.New("MQTT Broker 端口必须为 1–65535")
	}
	value.Host = net.JoinHostPort(value.Hostname(), port)
	value.Path = ""
	return value, nil
}

func mqttTLSConfig(settings MQTTSettings, address *url.URL) (*tls.Config, error) {
	hasCertificate := settings.CertFile != "" || settings.KeyFile != ""
	hasTLSSettings := settings.CAFile != "" || hasCertificate
	if address.Scheme != "mqtts" {
		if hasTLSSettings {
			return nil, errors.New("配置证书时请使用 mqtts:// Broker 地址")
		}
		return nil, nil
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: address.Hostname()}
	if settings.CAFile != "" {
		certificates, err := os.ReadFile(settings.CAFile)
		if err != nil {
			return nil, errors.New("无法读取 MQTT CA 证书")
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(certificates) {
			return nil, errors.New("MQTT CA 证书无效")
		}
		config.RootCAs = pool
	}
	if hasCertificate {
		certificate, err := tls.LoadX509KeyPair(settings.CertFile, settings.KeyFile)
		if err != nil {
			return nil, errors.New("MQTT 客户端证书或私钥无效")
		}
		config.Certificates = []tls.Certificate{certificate}
	}
	return config, nil
}

func mqttTopicSegment(value string) bool {
	if strings.TrimSpace(value) == "" || !utf8.ValidString(value) {
		return false
	}
	for _, character := range value {
		if strings.ContainsRune("/+#", character) || unicode.IsControl(character) {
			return false
		}
	}
	return true
}

func mqttReconnectBackoff(attempt int) time.Duration {
	if attempt == 0 {
		return 0
	}
	maximum := min(time.Second*time.Duration(1<<min(attempt, 5)), 30*time.Second)
	minimum := max(time.Second, maximum/2)
	return minimum + time.Duration(rand.Int64N(int64(maximum-minimum)+1))
}

func mqttMethodMeaning(method string) string {
	switch method {
	case "session.open":
		return "上级请求建立控制会话"
	case "session.heartbeat":
		return "收到上级控制心跳"
	case "control.acquire":
		return "上级请求取得控制权"
	case "control.release":
		return "上级请求释放控制权"
	case "output.preview":
		return "上级请求预览输出配置"
	case "output.start":
		return "上级请求启动输出"
	case "output.stop":
		return "上级请求关闭当前输出"
	case "state.get":
		return "上级请求查询实际状态"
	default:
		return "收到上级业务请求：" + method
	}
}

func mqttLogPayload(payload []byte) string {
	var value any
	if json.Unmarshal(payload, &value) != nil {
		return ""
	}
	var redact func(any)
	redact = func(current any) {
		switch current := current.(type) {
		case map[string]any:
			for key, item := range current {
				name := strings.ToLower(key)
				sensitive := strings.Contains(name, "password") || strings.Contains(name, "token") ||
					strings.Contains(name, "secret") || name == "authorization"
				if sensitive {
					current[key] = "[已隐藏]"
					continue
				}
				redact(item)
			}
		case []any:
			for _, item := range current {
				redact(item)
			}
		}
	}
	redact(value)
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

type mqttDeadlineConn struct{ net.Conn }

func (c *mqttDeadlineConn) Write(payload []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(mqttPacketTimeout)); err != nil {
		return 0, err
	}
	return c.Conn.Write(payload)
}
