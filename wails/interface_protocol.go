package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

func (s *InterfaceService) handleRemote(peer RemotePeer, request RemoteRequest) APIMessage {
	if request.Version != 1 || request.Type != "request" {
		return apiReply(request.ID, request.Method, "INVALID_ARGUMENT", "协议版本或消息类型不受支持", nil)
	}
	if request.ID == "" || len(request.ID) > 128 || !interfaceIdentity.MatchString(request.ClientID) {
		return apiReply(request.ID, request.Method, "INVALID_ARGUMENT", "请求编号或客户端标识无效", nil)
	}
	if peer.ClientID != "" && peer.ClientID != request.ClientID {
		return apiReply(request.ID, request.Method, "UNAUTHENTICATED", "客户端标识与授权主题不一致", nil)
	}
	if len(request.Params) == 0 {
		request.Params = json.RawMessage(`{}`)
	}
	loggedRequest := request
	if request.Method == "session.open" {
		loggedRequest.Params = json.RawMessage(`{"credentials":"***"}`)
	}
	s.record(InterfaceLogEntry{
		Source: peer.Transport, Direction: "接收", ClientID: request.ClientID,
		RequestID: request.ID, Meaning: requestMeaning(request.Method), Payload: interfacePayload(loggedRequest),
	})
	var reply APIMessage
	if request.Method == "session.open" {
		reply = s.openSession(peer, request)
	} else if !s.validSession(peer, request) {
		reply = apiReply(request.ID, request.Method, "SESSION_EXPIRED", "控制会话无效或已过期，请重新建立会话", nil)
	} else {
		reply = s.dispatchRemote(peer, request)
	}
	if reply.Type != "" {
		s.record(InterfaceLogEntry{
			Source: peer.Transport, Direction: "发送", ClientID: request.ClientID, RequestID: request.ID,
			Meaning: reply.Message, Payload: interfacePayload(reply),
		})
	}
	return reply
}

func requestMeaning(method string) string {
	meanings := map[string]string{
		"session.open": "建立认证会话", "session.heartbeat": "上级应用心跳",
		"control.acquire": "申请控制权", "control.release": "释放控制权",
		"capabilities.get": "查询接口能力", "state.get": "查询设备与任务状态",
		"device.connect": "连接下位设备", "device.disconnect": "断开下位设备",
		"device.version.get": "查询设备版本", "output.preview": "预览输出配置",
		"output.start": "请求启动输出", "output.stop": "请求关闭输出",
		"operation.get": "查询命令执行结果", "events.subscribe": "订阅并同步状态",
		"events.unsubscribe": "取消状态订阅", "events.get": "补取业务事件", "logs.get": "查询通信记录",
	}
	if value, found := meanings[method]; found {
		return value
	}
	return "未知业务方法：" + method
}

func (s *InterfaceService) openSession(peer RemotePeer, request RemoteRequest) APIMessage {
	var params struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(request.Params, &params); err != nil {
		return apiReply(request.ID, request.Method, "INVALID_ARGUMENT", "认证参数无效", nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return apiReply(request.ID, request.Method, "SHUTTING_DOWN", "程序正在退出", nil)
	}
	if peer.Transport == "tcp" {
		valid := subtle.ConstantTimeCompare([]byte(params.Token), []byte(s.settings.TCP.Token)) == 1
		if !valid || s.settings.TCP.Token == "" {
			return apiReply(request.ID, request.Method, "UNAUTHENTICATED", "访问口令错误", nil)
		}
	}
	for _, session := range s.sessions {
		if session.peer.ID == peer.ID && session.Transport == peer.Transport {
			if session.ClientID == request.ClientID {
				return s.sessionReplyLocked(request, session)
			}
			return apiReply(request.ID, request.Method, "CLIENT_IN_USE", "当前连接已绑定其他客户端，请重新连接", nil)
		}
		if session.ClientID == request.ClientID {
			return apiReply(request.ID, request.Method, "CLIENT_IN_USE", "该客户端标识已有有效会话", nil)
		}
	}
	now := time.Now()
	ctx, cancel := context.WithCancel(s.ctx)
	session := &interfaceSession{
		ControlClient: ControlClient{
			Transport: peer.Transport, ClientID: request.ClientID, SessionID: interfaceID(),
			ConnectedAt:     now.UTC().Format(time.RFC3339Nano),
			LastHeartbeatAt: now.UTC().Format(time.RFC3339Nano),
			ExpiresAt:       now.Add(s.heartbeatTimeoutLocked()).UTC().Format(time.RFC3339Nano),
		},
		peer: peer, lastHeartbeat: now, lastSequence: -1,
		out: make(chan APIMessage, 128), cancel: cancel,
	}
	s.sessions[session.SessionID] = session
	s.wg.Add(1)
	go s.sessionSender(ctx, session)
	s.requestNotify()
	return s.sessionReplyLocked(request, session)
}

func (s *InterfaceService) sessionReplyLocked(request RemoteRequest, session *interfaceSession) APIMessage {
	return apiReply(request.ID, request.Method, "OK", "会话已建立，请按周期发送应用心跳", map[string]any{
		"sessionId": session.SessionID, "instanceId": s.instanceID,
		"heartbeatIntervalSeconds": s.settings.HeartbeatIntervalSeconds,
		"heartbeatTimeoutSeconds":  s.settings.HeartbeatTimeoutSeconds,
	})
}

func (s *InterfaceService) sessionSender(ctx context.Context, session *interfaceSession) {
	defer s.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case message := <-session.out:
			if session.peer.Send == nil {
				continue
			}
			if err := session.peer.Send(message); err != nil {
				s.peerDisconnected(session.Transport, session.peer.ID, "客户端发送队列不可用")
				return
			}
		}
	}
}

func (s *InterfaceService) sendSessionLocked(session *interfaceSession, message APIMessage) bool {
	select {
	case session.out <- message:
		return true
	default:
		s.removeSessionLocked(session.SessionID)
		return false
	}
}

func (s *InterfaceService) removeSessionLocked(id string) bool {
	session, exists := s.sessions[id]
	if !exists {
		return false
	}
	delete(s.sessions, id)
	session.cancel()
	if s.ownerID != id {
		return false
	}
	s.ownerID = ""
	remoteRun := s.run != nil && s.run.SessionID == id && runNeedsRecovery(s.run)
	if remoteRun {
		if s.runCancel != nil {
			s.runCancel()
		}
		select {
		case s.stopSignals <- "上级控制会话失联，自动关闭输出":
		default:
		}
	}
	return remoteRun
}

func (s *InterfaceService) heartbeatTimeoutLocked() time.Duration {
	return time.Duration(s.settings.HeartbeatTimeoutSeconds) * time.Second
}

func (s *InterfaceService) validSession(peer RemotePeer, request RemoteRequest) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.sessions[request.SessionID]
	if session == nil {
		return false
	}
	identityMatches := session.ClientID == request.ClientID && session.peer.ID == peer.ID
	transportMatches := session.Transport == peer.Transport
	alive := time.Since(session.lastHeartbeat) < s.heartbeatTimeoutLocked()
	return identityMatches && transportMatches && alive && !s.closing
}

func (s *InterfaceService) isOwnerLocked(sessionID string) bool {
	session := s.sessions[sessionID]
	if session == nil || s.ownerID != sessionID {
		return false
	}
	return time.Since(session.lastHeartbeat) < s.heartbeatTimeoutLocked()
}

func (s *InterfaceService) expireSessions(now time.Time) {
	s.mu.Lock()
	expired := []ControlClient{}
	for id, session := range s.sessions {
		if now.Sub(session.lastHeartbeat) >= s.heartbeatTimeoutLocked() {
			expired = append(expired, session.ControlClient)
			s.removeSessionLocked(id)
		}
	}
	s.mu.Unlock()
	for _, client := range expired {
		s.record(InterfaceLogEntry{
			Source: client.Transport, ClientID: client.ClientID, Level: "WARN", Meaning: "上级应用心跳超时，会话已失效",
		})
	}
	if len(expired) > 0 {
		s.requestNotify()
	}
}

func (s *InterfaceService) peerDisconnected(transport, peerID, reason string) {
	s.mu.Lock()
	clients := []string{}
	for id, session := range s.sessions {
		matches := session.Transport == transport && (peerID == "" || session.peer.ID == peerID)
		if matches {
			clients = append(clients, session.ClientID)
			s.removeSessionLocked(id)
		}
	}
	s.mu.Unlock()
	for _, client := range clients {
		s.record(InterfaceLogEntry{Source: transport, ClientID: client, Level: "WARN", Meaning: reason})
	}
	s.requestNotify()
}

func (s *InterfaceService) dispatchRemote(peer RemotePeer, request RemoteRequest) APIMessage {
	badParams := func() APIMessage {
		return apiReply(request.ID, request.Method, "INVALID_ARGUMENT", "业务参数无效", nil)
	}
	switch request.Method {
	case "session.heartbeat":
		var params struct {
			Seq int64 `json:"seq"`
		}
		if json.Unmarshal(request.Params, &params) != nil {
			return badParams()
		}
		s.mu.Lock()
		session := s.sessions[request.SessionID]
		if session == nil {
			s.mu.Unlock()
			return apiReply(request.ID, request.Method, "SESSION_EXPIRED", "会话已失效", nil)
		}
		if time.Since(session.lastHeartbeat) >= s.heartbeatTimeoutLocked() {
			s.removeSessionLocked(request.SessionID)
			s.mu.Unlock()
			return apiReply(request.ID, request.Method, "SESSION_EXPIRED", "心跳已超时，请重新建立会话", nil)
		}
		validTime := request.ExpiresAt.After(time.Now()) && time.Until(request.ExpiresAt) <= s.heartbeatTimeoutLocked()
		if !validTime || params.Seq <= session.lastSequence {
			s.mu.Unlock()
			return apiReply(request.ID, request.Method, "EXPIRED", "心跳已过期或序号未递增", nil)
		}
		now := time.Now()
		session.lastSequence, session.lastHeartbeat = params.Seq, now
		session.LastHeartbeatAt = now.UTC().Format(time.RFC3339Nano)
		session.ExpiresAt = now.Add(s.heartbeatTimeoutLocked()).UTC().Format(time.RFC3339Nano)
		s.mu.Unlock()
		s.requestNotify()
		return apiReply(request.ID, request.Method, "OK", "heartbeat.ack", map[string]any{"seq": params.Seq})
	case "control.acquire":
		s.actionMu.Lock()
		defer s.actionMu.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		session := s.sessions[request.SessionID]
		if session == nil || time.Since(session.lastHeartbeat) >= s.heartbeatTimeoutLocked() {
			return apiReply(request.ID, request.Method, "SESSION_EXPIRED", "会话已失效", nil)
		}
		if s.configApplying || s.closing {
			return apiReply(request.ID, request.Method, "BUSY", "接口配置正在切换或程序正在退出", nil)
		}
		if s.ownerID != "" && s.ownerID != request.SessionID {
			return apiReply(request.ID, request.Method, "NOT_OWNER", "当前已有其他控制者", nil)
		}
		if runNeedsRecovery(s.run) && s.run.SessionID != request.SessionID {
			return apiReply(request.ID, request.Method, "BUSY", "请先关闭当前任务并等待确认", nil)
		}
		s.ownerID = request.SessionID
		s.requestNotify()
		return apiReply(request.ID, request.Method, "OK", "已取得控制权", session.ControlClient)
	case "control.release":
		s.actionMu.Lock()
		defer s.actionMu.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.isOwnerLocked(request.SessionID) {
			return apiReply(request.ID, request.Method, "NOT_OWNER", "当前会话没有控制权", nil)
		}
		if runNeedsRecovery(s.run) {
			return apiReply(request.ID, request.Method, "BUSY", "请先关闭输出并确认后再释放控制权", nil)
		}
		s.ownerID = ""
		s.requestNotify()
		return apiReply(request.ID, request.Method, "OK", "控制权已释放", nil)
	case "capabilities.get":
		s.mu.Lock()
		settings := s.settings
		s.mu.Unlock()
		return apiReply(request.ID, request.Method, "OK", "接口能力", map[string]any{
			"protocolVersion": 1, "deviceId": settings.DeviceID,
			"defenseModes": []string{"aimed", "barrage", "sweep", "comb"},
			"waveforms":    []int{49, 50, 51, 40, 52}, "maxFrameBytes": maxAPIFrameBytes,
			"heartbeatIntervalSeconds": settings.HeartbeatIntervalSeconds,
			"heartbeatTimeoutSeconds":  settings.HeartbeatTimeoutSeconds,
			"durationSeconds":          map[string]int{"min": 10, "max": 120},
			"deduplicationRecords":     4096,
			"powerAmplifiers": map[string]any{
				"addresses": []int{1, 2, 3, 4}, "voltageUnit": "mV", "currentUnit": "mA",
				"electricalPowerUnit": "W", "rfPowerUnit": "dBm",
				"signalSources": []int{1, 2, 3, 4, 5, 6},
			},
		})
	case "state.get":
		message := s.snapshotMessage()
		message.Type, message.ID, message.Method, message.Code, message.Event = "response", request.ID, request.Method, "OK", ""
		return message
	case "output.preview":
		var params OutputRequest
		if json.Unmarshal(request.Params, &params) != nil {
			return badParams()
		}
		plan, err := PlanOutput(params)
		if err != nil {
			return apiReply(request.ID, request.Method, "INVALID_ARGUMENT", err.Error(), nil)
		}
		return apiReply(request.ID, request.Method, "OK", "输出配置校验通过", plan)
	case "output.start":
		var params OutputRequest
		if json.Unmarshal(request.Params, &params) != nil {
			return badParams()
		}
		return s.beginStart(startRequest{
			Source: peer.Transport, ClientID: request.ClientID, SessionID: request.SessionID,
			ID: request.ID, Peer: peer, Request: params, ExpiresAt: request.ExpiresAt,
		})
	case "output.stop":
		if !request.ExpiresAt.After(time.Now()) {
			return apiReply(request.ID, request.Method, "EXPIRED", "关闭请求已过期，请重新发送", nil)
		}
		message, _ := s.beginStop(stopRequest{
			Source: peer.Transport, ClientID: request.ClientID, SessionID: request.SessionID,
			ID: request.ID, Peer: peer, Reason: "上级请求关闭输出", ExpiresAt: request.ExpiresAt,
		})
		return message
	case "device.connect", "device.disconnect":
		s.actionMu.Lock()
		defer s.actionMu.Unlock()
		s.mu.Lock()
		owns := s.isOwnerLocked(request.SessionID)
		s.mu.Unlock()
		if !owns {
			return apiReply(request.ID, request.Method, "NOT_OWNER", "请先取得控制权", nil)
		}
		if !request.ExpiresAt.After(time.Now()) {
			return apiReply(request.ID, request.Method, "EXPIRED", "连接控制请求已过期", nil)
		}
		var err error
		if request.Method == "device.connect" {
			var params struct {
				Host string `json:"host"`
				Port int    `json:"port"`
			}
			if json.Unmarshal(request.Params, &params) != nil {
				return badParams()
			}
			err = s.connectDevice(params.Host, params.Port)
		} else {
			err = s.disconnectDevice()
		}
		if err != nil {
			return apiReply(request.ID, request.Method, "DEVICE_ERROR", err.Error(), nil)
		}
		return apiReply(request.ID, request.Method, "OK", "已提交设备连接操作，请查看状态事件", nil)
	case "device.version.get":
		if err := s.QueryDeviceVersion(); err != nil {
			return apiReply(request.ID, request.Method, "DEVICE_ERROR", err.Error(), nil)
		}
		return apiReply(request.ID, request.Method, "OK", "已提交版本查询，请查看设备反馈", nil)
	case "operation.get":
		var params struct {
			ID          string `json:"id"`
			OperationID string `json:"operationId"`
		}
		if json.Unmarshal(request.Params, &params) != nil || s.store == nil {
			return badParams()
		}
		for _, operation := range s.store.snapshot().Operations {
			if operation.ClientID != request.ClientID {
				continue
			}
			var result APIMessage
			if json.Unmarshal(operation.Reply, &result) != nil {
				continue
			}
			if operation.RequestID == params.ID || result.OperationID == params.OperationID && params.OperationID != "" {
				return apiReply(request.ID, request.Method, "OK", "命令执行记录", result)
			}
		}
		return apiReply(request.ID, request.Method, "NOT_FOUND", "未找到该客户端的执行记录", nil)
	case "events.subscribe":
		var params struct {
			IncludeLogs bool `json:"includeLogs"`
		}
		if json.Unmarshal(request.Params, &params) != nil {
			return badParams()
		}
		s.mu.Lock()
		session := s.sessions[request.SessionID]
		if session == nil {
			s.mu.Unlock()
			return apiReply(request.ID, request.Method, "SESSION_EXPIRED", "会话已失效", nil)
		}
		snapshot := APIMessage{
			Version: 1, Type: "response", ID: request.ID, Method: request.Method, Code: "OK",
			InstanceID: s.instanceID, Seq: s.seq, Data: s.overviewLocked(false),
		}
		// The snapshot enters the same ordered queue before any later events.
		s.sendSessionLocked(session, snapshot)
		session.subscribed, session.includeLogs = true, params.IncludeLogs
		s.mu.Unlock()
		return APIMessage{}
	case "events.unsubscribe":
		s.mu.Lock()
		if session := s.sessions[request.SessionID]; session != nil {
			session.subscribed, session.includeLogs = false, false
		}
		s.mu.Unlock()
		return apiReply(request.ID, request.Method, "OK", "已取消订阅", nil)
	case "events.get":
		var params struct {
			InstanceID string `json:"instanceId"`
			After      uint64 `json:"after"`
		}
		if json.Unmarshal(request.Params, &params) != nil {
			return badParams()
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		tooOld := len(s.events) > 0 && params.After+1 < s.events[0].Seq
		if params.InstanceID != s.instanceID || tooOld {
			return apiReply(request.ID, request.Method, "RESYNC_REQUIRED", "事件游标已失效，请重新获取完整快照", nil)
		}
		messages := []APIMessage{}
		size := 1024 // Leave room for the response envelope and array delimiters.
		for _, message := range s.events {
			if message.Seq > params.After {
				encoded, err := json.Marshal(message)
				if err != nil || len(encoded)+size > maxAPIFrameBytes {
					if len(messages) == 0 {
						return apiReply(request.ID, request.Method, "RESYNC_REQUIRED", "业务事件过大，请重新获取完整快照", nil)
					}
					break
				}
				size += len(encoded) + 1
				messages = append(messages, message)
				if len(messages) >= 10 {
					break
				}
			}
		}
		return apiReply(request.ID, request.Method, "OK", "业务事件", messages)
	case "logs.get":
		var params struct {
			After  uint64 `json:"after"`
			Source string `json:"source"`
		}
		if json.Unmarshal(request.Params, &params) != nil {
			return badParams()
		}
		s.mu.Lock()
		logs := slices.Clone(s.logs)
		s.mu.Unlock()
		entries := []InterfaceLogEntry{}
		size := 0
		for _, entry := range logs {
			if entry.ID <= params.After || params.Source != "" && entry.Source != params.Source {
				continue
			}
			size += len(entry.Payload) + len(entry.Meaning) + 512
			if size > 64*1024 || len(entries) >= 50 {
				break
			}
			entries = append(entries, entry)
		}
		return apiReply(request.ID, request.Method, "OK", "通信记录", entries)
	default:
		return apiReply(request.ID, request.Method, "NOT_SUPPORTED", fmt.Sprintf("不支持的方法：%s", request.Method), nil)
	}
}

func redactInterfacePayload(payload string, settings InterfaceSettings) string {
	var value any
	if json.Unmarshal([]byte(payload), &value) == nil {
		redactInterfaceFields(value)
		payload = interfacePayload(value)
	}
	for _, secret := range []string{settings.TCP.Token, settings.MQTT.Password} {
		if secret != "" {
			payload = strings.ReplaceAll(payload, secret, "***")
		}
	}
	return payload
}

func redactInterfaceFields(value any) {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			switch strings.ToLower(key) {
			case "token", "password", "authorization", "secret":
				typed[key] = "***"
			default:
				redactInterfaceFields(child)
			}
		}
	case []any:
		for _, child := range typed {
			redactInterfaceFields(child)
		}
	}
}
