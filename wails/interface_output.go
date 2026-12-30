package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type startRequest struct {
	Source    string
	ClientID  string
	SessionID string
	ID        string
	Peer      RemotePeer
	Request   OutputRequest
	ExpiresAt time.Time
}

type stopRequest struct {
	Source    string
	ClientID  string
	SessionID string
	ID        string
	Peer      RemotePeer
	Reason    string
	ExpiresAt time.Time
}

func apiReply(id, method, code, message string, data any) APIMessage {
	return APIMessage{
		Version: 1, Type: "response", ID: id, Method: method, Code: code, Message: message,
		Time: time.Now().UTC().Format(time.RFC3339Nano), Data: data,
	}
}

func apiMessageError(message APIMessage) error {
	if message.Code == "" || message.Code == "OK" || message.Code == "IN_PROGRESS" {
		return nil
	}
	return errors.New(message.Message)
}

func (s *InterfaceService) StartOutput(request OutputRequest) (APIMessage, error) {
	message := s.beginStart(startRequest{
		Source: "local", ClientID: "local", ID: interfaceID(), Request: request,
	})
	return message, apiMessageError(message)
}

func (s *InterfaceService) StopOutput() (APIMessage, error) {
	message, err := s.beginStop(stopRequest{
		Source: "local", ClientID: "local", ID: interfaceID(), Reason: "本地关闭当前输出",
	})
	if err != nil {
		return message, err
	}
	return message, apiMessageError(message)
}

func requestFingerprint(method string, params any) string {
	data, _ := json.Marshal(struct {
		Method string `json:"method"`
		Params any    `json:"params"`
	}{Method: method, Params: params})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func operationKey(clientID, id string) string { return clientID + "/" + id }

func (s *InterfaceService) existingOperation(key, hash, id, method string) (APIMessage, bool) {
	if s.store == nil {
		return APIMessage{}, false
	}
	operation, found := s.store.snapshot().Operations[key]
	if !found {
		return APIMessage{}, false
	}
	if operation.Hash != hash {
		return apiReply(id, method, "ID_CONFLICT", "请求编号已用于不同的业务参数", nil), true
	}
	var response APIMessage
	if err := json.Unmarshal(operation.Reply, &response); err != nil {
		return apiReply(id, method, "STORAGE_ERROR", "已有任务记录无法读取", nil), true
	}
	return response, true
}

func (s *InterfaceService) beginStart(input startRequest) APIMessage {
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	const method = "output.start"
	key := operationKey(input.ClientID, input.ID)
	hash := requestFingerprint(method, input.Request)
	if message, exists := s.existingOperation(key, hash, input.ID, method); exists {
		return message
	}
	if input.Source != "local" && !input.ExpiresAt.After(time.Now()) {
		return apiReply(input.ID, method, "EXPIRED", "控制请求已过期", nil)
	}
	plan, err := PlanOutput(input.Request)
	if err != nil {
		return apiReply(input.ID, method, "INVALID_ARGUMENT", err.Error(), nil)
	}
	s.mu.Lock()
	closing := s.closing
	applying := s.configApplying
	busy := runNeedsRecovery(s.run) || s.stopInFlight
	ownerValid := input.Source == "local" || s.isOwnerLocked(input.SessionID)
	previousRun := copyControlRun(s.run)
	s.mu.Unlock()
	if closing {
		return apiReply(input.ID, method, "SHUTTING_DOWN", "程序正在退出", nil)
	}
	if applying {
		return apiReply(input.ID, method, "BUSY", "接口配置正在应用，请稍后重试", nil)
	}
	if !ownerValid {
		return apiReply(input.ID, method, "NOT_OWNER", "请先取得有效控制权", nil)
	}
	device := s.controller.GetState()
	if busy || device.OutputLocked {
		return apiReply(input.ID, method, "BUSY", "请先关闭当前输出并等待设备确认", nil)
	}
	for _, row := range device.Attenuation {
		if row.Phase == "writing" {
			return apiReply(input.ID, method, "BUSY", "请等待功放衰减值保存应答", nil)
		}
	}
	if device.Connection.Phase != "connected" {
		return apiReply(input.ID, method, "DEVICE_OFFLINE", "请先连接设备", nil)
	}
	if s.store == nil {
		return apiReply(input.ID, method, "STORAGE_ERROR", "任务记录不可用，已禁止新启动", nil)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	run := &ControlRun{
		ID: interfaceID(), Phase: "starting", Source: input.Source, ClientID: input.ClientID,
		SessionID: input.SessionID, Request: input.Request, Plan: plan, StartedAt: now, UpdatedAt: now,
		DeviceHost: device.Connection.Host, DevicePort: device.Connection.Port,
	}
	response := APIMessage{
		Version: 1, Type: "accepted", ID: input.ID, Method: method, Code: "OK", Message: "已受理，等待设备确认",
		OperationID: interfaceID(), RunID: run.ID, Time: now,
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		return apiReply(input.ID, method, "INTERNAL_ERROR", err.Error(), nil)
	}
	operation := storedOperation{
		Key: key, Hash: hash, ClientID: input.ClientID, RequestID: input.ID,
		Method: method, RunID: run.ID, UpdatedAt: time.Now(), Reply: encoded,
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.mu.Lock()
	if input.Source != "local" && (!s.isOwnerLocked(input.SessionID) || !input.ExpiresAt.After(time.Now())) {
		s.mu.Unlock()
		cancel()
		return apiReply(input.ID, method, "SESSION_EXPIRED", "控制会话已失效，未启动输出", nil)
	}
	// Expose the pending, cancellable intent before disk I/O. The control
	// session may disappear while fsync is in progress.
	s.run = run
	s.runCancel = cancel
	s.mu.Unlock()
	if err := s.store.commit(func(journal *interfaceJournal) {
		journal.Run = run
		journal.Operations[key] = operation
	}); err != nil {
		cancel()
		s.mu.Lock()
		s.run = previousRun
		s.runCancel = nil
		s.storageError = "启动意图保存失败：" + err.Error()
		s.mu.Unlock()
		return apiReply(input.ID, method, "STORAGE_ERROR", "无法保存启动意图，未发送开启命令", nil)
	}
	s.mu.Lock()
	s.run = run
	s.recoveryAttempts = 0
	s.storageError = ""
	if input.Source == "local" {
		s.ownerID = ""
	}
	s.mu.Unlock()
	s.record(InterfaceLogEntry{
		Source: input.Source, Direction: "内部", ClientID: input.ClientID, RequestID: input.ID,
		RunID: run.ID, Meaning: "启动任务：" + plan.Label,
	})
	s.controller.InvalidatePowerReadings()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		err := s.engine.Start(ctx, plan)
		s.finishStart(input, response, key, run.ID, err)
	}()
	s.requestNotify()
	return response
}

func (s *InterfaceService) finishStart(
	input startRequest,
	accepted APIMessage,
	key string,
	runID string,
	startErr error,
) {
	s.actionMu.Lock()
	s.mu.Lock()
	run := copyControlRun(s.run)
	closing := s.closing
	if run == nil || run.ID != runID {
		s.mu.Unlock()
		s.actionMu.Unlock()
		return
	}
	stopping := run.Phase != "starting"
	s.mu.Unlock()
	result := accepted
	result.Type = "result"
	result.Time = time.Now().UTC().Format(time.RFC3339Nano)
	result.Message, result.Code = "设备已确认启动", "OK"
	status := "confirmed"
	if startErr != nil {
		status, result.Code, result.Message = "unconfirmed", "DEVICE_UNCONFIRMED", startErr.Error()
	}
	if stopping || closing {
		status, result.Code, result.Message = "cancelled", "CANCELLED", "启动已取消，关闭流程接管"
	} else {
		run.Phase = "running"
		if startErr != nil {
			run.Phase, run.Error = "unconfirmed", startErr.Error()
		}
		run.UpdatedAt = result.Time
	}
	result.Data = map[string]any{"status": status, "runId": runID}
	err := s.saveOperationResult(key, result, run)
	if err == nil {
		s.mu.Lock()
		s.run = run
		s.mu.Unlock()
	} else {
		result.Code, result.Message = "STORAGE_ERROR", "执行结果未能持久化，输出状态待确认"
		startErr = err
	}
	s.actionMu.Unlock()
	if input.Peer.Send != nil {
		_ = input.Peer.Send(result)
	}
	s.record(InterfaceLogEntry{
		Source: input.Source, Direction: "应答", ClientID: input.ClientID, RequestID: input.ID,
		RunID: runID, Meaning: result.Message, Payload: interfacePayload(result),
	})
	if startErr != nil && !stopping && !closing {
		s.signalStop("启动未完整确认，关闭可能开启的目标")
	}
	if startErr == nil && !stopping && !closing {
		s.requestPowerRefresh()
	}
	s.requestNotify()
}

func (s *InterfaceService) beginStop(input stopRequest) (APIMessage, error) {
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	const method = "output.stop"
	if input.ID == "" {
		input.ID = interfaceID()
	}
	key := operationKey(input.ClientID, input.ID)
	hash := requestFingerprint(method, struct{}{})
	if message, exists := s.existingOperation(key, hash, input.ID, method); exists {
		return message, nil
	}
	s.mu.Lock()
	if input.Source != "local" && input.Source != "service" {
		session := s.sessions[input.SessionID]
		valid := session != nil && time.Since(session.lastHeartbeat) < s.heartbeatTimeoutLocked()
		if !valid || !input.ExpiresAt.After(time.Now()) {
			s.mu.Unlock()
			return apiReply(input.ID, method, "SESSION_EXPIRED", "会话或关闭请求已过期，请重新发送", nil), nil
		}
	}
	closing := s.closing
	inFlight := s.stopInFlight
	operationID := s.stopOperationID
	run := copyControlRun(s.run)
	if s.runCancel != nil {
		s.runCancel()
	}
	s.mu.Unlock()
	if closing {
		return apiReply(input.ID, method, "SHUTTING_DOWN", "程序正在退出", nil), nil
	}
	if inFlight {
		message := apiReply(input.ID, method, "IN_PROGRESS", "正在等待关闭确认", nil)
		message.OperationID = operationID
		return message, nil
	}
	device := s.controller.GetState()
	if !runNeedsRecovery(run) && !device.OutputLocked {
		return apiReply(input.ID, method, "OK", "当前没有待关闭的输出", nil), nil
	}
	if run == nil {
		run = &ControlRun{
			ID: interfaceID(), Source: input.Source, ClientID: input.ClientID,
			DeviceHost: device.Connection.Host, DevicePort: device.Connection.Port,
			Plan: OutputPlan{Targets: ControllerOutputTargets(device)},
		}
	}
	run.Phase, run.Error = "stopping", input.Reason
	run.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	response := APIMessage{
		Version: 1, Type: "accepted", ID: input.ID, Method: method, Code: "OK",
		Message: "已请求关闭，等待设备确认", OperationID: interfaceID(), RunID: run.ID, Time: run.UpdatedAt,
	}
	encoded, _ := json.Marshal(response)
	operation := storedOperation{
		Key: key, Hash: hash, ClientID: input.ClientID, RequestID: input.ID,
		Method: method, RunID: run.ID, UpdatedAt: time.Now(), Reply: encoded,
	}
	var persistErr error
	if s.store == nil {
		persistErr = errors.New("任务存储不可用")
	} else {
		persistErr = s.store.commit(func(journal *interfaceJournal) {
			journal.Run = run
			journal.Operations[key] = operation
		})
	}
	s.mu.Lock()
	s.run, s.stopInFlight, s.stopOperationID = run, true, response.OperationID
	if input.Source != "service" {
		s.recoveryAttempts = 0
	}
	if persistErr != nil {
		s.storageError = "关闭意图保存失败，将继续尝试关闭设备：" + persistErr.Error()
	}
	s.mu.Unlock()
	s.record(InterfaceLogEntry{
		Source: input.Source, ClientID: input.ClientID, RequestID: input.ID,
		RunID: run.ID, Meaning: input.Reason,
	})
	targets := run.Plan.Targets
	s.controller.InvalidatePowerReadings()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
		defer cancel()
		err := s.engine.Stop(ctx, targets)
		s.finishStop(input, response, key, run.ID, err)
	}()
	s.requestNotify()
	return response, nil
}

func (s *InterfaceService) finishStop(
	input stopRequest,
	accepted APIMessage,
	key string,
	runID string,
	stopErr error,
) {
	s.actionMu.Lock()
	s.mu.Lock()
	run := copyControlRun(s.run)
	if run == nil || run.ID != runID {
		s.mu.Unlock()
		s.actionMu.Unlock()
		return
	}
	s.mu.Unlock()
	result := accepted
	result.Type = "result"
	result.Time = time.Now().UTC().Format(time.RFC3339Nano)
	result.Code, result.Message = "OK", "设备已确认关闭"
	run.Phase, run.Error, run.UpdatedAt = "stopped", "", result.Time
	status := "confirmed"
	if stopErr != nil {
		status = "unconfirmed"
		result.Code, result.Message = "DEVICE_UNCONFIRMED", "关闭未确认："+stopErr.Error()
		run.Phase, run.Error = "unconfirmed", result.Message
	}
	result.Data = map[string]any{"status": status, "runId": runID}
	persistErr := s.saveOperationResult(key, result, run)
	if persistErr != nil {
		run.Phase, run.Error = "unconfirmed", "关闭结果未能持久化"
		result.Code, result.Message = "STORAGE_ERROR", run.Error
	}
	s.mu.Lock()
	s.run, s.stopInFlight, s.stopOperationID = run, false, ""
	if stopErr != nil || persistErr != nil {
		s.recoveryAttempts++
	}
	if input.Source == "local" && stopErr == nil {
		s.ownerID = ""
	}
	s.mu.Unlock()
	s.actionMu.Unlock()
	if stopErr == nil {
		s.requestPowerRefresh()
	}
	if input.Peer.Send != nil {
		_ = input.Peer.Send(result)
	}
	s.record(InterfaceLogEntry{
		Source: input.Source, Direction: "应答", ClientID: input.ClientID, RequestID: input.ID,
		RunID: runID, Meaning: result.Message, Payload: interfacePayload(result),
	})
	s.requestNotify()
}

func (s *InterfaceService) saveOperationResult(key string, result APIMessage, run *ControlRun) error {
	if s.store == nil {
		return errors.New("任务存储不可用")
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	err = s.store.commit(func(journal *interfaceJournal) {
		journal.Run = copyControlRun(run)
		operation, exists := journal.Operations[key]
		if exists {
			operation.Reply, operation.UpdatedAt = data, time.Now()
			journal.Operations[key] = operation
		}
	})
	s.mu.Lock()
	if err != nil {
		s.storageError = fmt.Sprintf("任务结果保存失败：%v", err)
	} else {
		s.storageError = ""
	}
	s.mu.Unlock()
	return err
}
