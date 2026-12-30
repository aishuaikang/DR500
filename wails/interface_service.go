package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type interfaceSession struct {
	ControlClient
	peer          RemotePeer
	lastHeartbeat time.Time
	lastSequence  int64
	subscribed    bool
	includeLogs   bool
	out           chan APIMessage
	cancel        context.CancelFunc
}

type InterfaceService struct {
	mu                    sync.Mutex
	actionMu              sync.Mutex
	configMu              sync.Mutex
	saveMu                sync.Mutex
	controller            *Controller
	engine                *OutputEngine
	dir                   string
	settings              InterfaceSettings
	store                 *interfaceStore
	storageError          string
	configError           string
	instanceID            string
	seq                   uint64
	logSeq                uint64
	events                []APIMessage
	logs                  []InterfaceLogEntry
	subscribers           map[string]chan APIMessage
	sessions              map[string]*interfaceSession
	ownerID               string
	run                   *ControlRun
	runCancel             context.CancelFunc
	stopInFlight          bool
	stopOperationID       string
	closing               bool
	configApplying        bool
	tcpStatus             TransportStatus
	mqttStatus            TransportStatus
	tcp                   interface{ Close() }
	mqtt                  *MQTTAdapter
	ctx                   context.Context
	cancel                context.CancelFunc
	wg                    sync.WaitGroup
	updates               chan Snapshot
	notify                chan struct{}
	stopSignals           chan string
	latest                Snapshot
	deviceFeedbackAt      string
	lastReceivedSignature string
	emit                  func(InterfaceState)
	emitDevice            func(Snapshot)
	powerQueries          []int
	recoveryAttempts      int
	recoveryConnection    *connectionSession
}

func newInterfaceService(controller *Controller, dir string) *InterfaceService {
	ctx, cancel := context.WithCancel(context.Background())
	controller.loadSignal05History(filepath.Join(dir, "signal05-attenuation.json"))
	settings, configErr := loadInterfaceSettings(filepath.Join(dir, "interfaces.json"))
	service := &InterfaceService{
		controller: controller, engine: NewOutputEngine(controller), dir: dir,
		settings: settings, instanceID: interfaceID(), ctx: ctx, cancel: cancel,
		events: []APIMessage{}, logs: []InterfaceLogEntry{},
		subscribers: map[string]chan APIMessage{}, sessions: map[string]*interfaceSession{},
		updates: make(chan Snapshot, 1), notify: make(chan struct{}, 1), stopSignals: make(chan string, 1),
		latest:     controller.GetState(),
		tcpStatus:  TransportStatus{Phase: "disabled", Message: "未启用"},
		mqttStatus: TransportStatus{Phase: "disabled", Message: "未启用"},
	}
	if configErr != nil {
		service.configError = configErr.Error()
		service.settings = defaultInterfaceSettings()
	} else if _, err := os.Stat(filepath.Join(dir, "interfaces.json")); errors.Is(err, os.ErrNotExist) {
		if err := writeInterfaceJSON(filepath.Join(dir, "interfaces.json"), settings); err != nil {
			service.configError = "无法保存初始接口配置：" + err.Error()
		}
	}
	store, err := newInterfaceStore(filepath.Join(dir, "interface-tasks.json"))
	if err != nil {
		service.storageError = err.Error()
	} else {
		service.store = store
		service.run = store.snapshot().Run
		// Old journals can refer to the three-band amplifier as PA2. Only
		// migrate unfinished stop plans. Keep the original request for the audit log.
		if run := service.run; runNeedsRecovery(run) {
			channels := run.Plan.Targets.Narrow
			if slices.Equal(channels, []int{2}) || slices.Equal(channels, []int{1, 2}) {
				run.Plan.NarrowChannels = []int{1}
				run.Plan.Targets.Narrow = []int{1}
			}
		}
	}
	controller.setEmitter(service.observeDevice)
	return service
}

func (s *InterfaceService) setEmitters(emit func(InterfaceState), device func(Snapshot)) {
	s.mu.Lock()
	s.emit, s.emitDevice = emit, device
	s.mu.Unlock()
}

func (s *InterfaceService) start() {
	s.wg.Add(1)
	go s.loop()
	s.mu.Lock()
	settings := s.settings
	run := copyControlRun(s.run)
	s.mu.Unlock()
	if s.configError == "" {
		if err := s.applyTransports(settings); err != nil {
			s.record(InterfaceLogEntry{Source: "service", Level: "ERROR", Meaning: err.Error()})
		}
	}
	if runNeedsRecovery(run) {
		s.engine.RestoreTargets(run.Plan.Targets)
		s.mu.Lock()
		s.run.Phase = "unconfirmed"
		s.run.Error = "检测到未完成任务，连接原设备后优先关闭"
		s.mu.Unlock()
		if run.DeviceHost != "" && run.DevicePort > 0 {
			_ = s.controller.Connect(run.DeviceHost, run.DevicePort)
		}
		s.signalStop("恢复上次未确认的任务，优先关闭输出")
	}
	s.requestNotify()
}

func (s *InterfaceService) close() {
	s.actionMu.Lock()
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		s.actionMu.Unlock()
		return
	}
	s.closing = true
	if s.runCancel != nil {
		s.runCancel()
	}
	s.mu.Unlock()
	s.cancel()
	s.actionMu.Unlock()
	s.configMu.Lock()
	if s.tcp != nil {
		s.tcp.Close()
	}
	if s.mqtt != nil {
		s.mqtt.Close()
	}
	s.configMu.Unlock()
	s.wg.Wait()
}

func (s *InterfaceService) canQuit() bool {
	s.mu.Lock()
	busy := runNeedsRecovery(s.run) || s.stopInFlight
	s.mu.Unlock()
	return !busy && !s.controller.GetState().OutputLocked
}

func copyControlRun(run *ControlRun) *ControlRun {
	if run == nil {
		return nil
	}
	value := *run
	return &value
}

func runNeedsRecovery(run *ControlRun) bool {
	return run != nil && run.Phase != "stopped" && run.Phase != "failed"
}

func (s *InterfaceService) observeDevice(snapshot Snapshot) {
	select {
	case s.updates <- snapshot:
	default:
		select {
		case <-s.updates:
		default:
		}
		select {
		case s.updates <- snapshot:
		default:
		}
	}
}

func (s *InterfaceService) requestNotify() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *InterfaceService) loop() {
	defer s.wg.Done()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	lastPoll := time.Now()
	lastRecovery := time.Time{}
	for {
		select {
		case <-s.ctx.Done():
			return
		case snapshot := <-s.updates:
			s.processDeviceSnapshot(snapshot)
		case <-s.notify:
			s.publishOverview()
		case reason := <-s.stopSignals:
			_, _ = s.beginStop(stopRequest{Source: "service", ClientID: "service", Reason: reason})
		case now := <-ticker.C:
			s.expireSessions(now)
			s.mu.Lock()
			pollInterval := time.Duration(s.settings.PollIntervalSeconds) * time.Second
			recover := s.run != nil && s.run.Phase == "unconfirmed" && !s.stopInFlight && s.recoveryAttempts < 3
			s.mu.Unlock()
			if now.Sub(lastPoll) >= pollInterval {
				lastPoll = now
				s.mu.Lock()
				if len(s.powerQueries) == 0 {
					s.powerQueries = []int{1, 2, 3, 4}
				}
				s.mu.Unlock()
			}
			s.pollDevice()
			if recover && now.Sub(lastRecovery) >= 3*time.Second {
				lastRecovery = now
				if s.controller.GetState().Connection.Phase == "connected" {
					s.signalStop("重试关闭未确认输出")
				}
			}
		}
	}
}

func (s *InterfaceService) processDeviceSnapshot(snapshot Snapshot) {
	s.controller.mu.RLock()
	heartbeatAt := s.controller.lastHeartbeatAck
	connection := s.controller.active
	s.controller.mu.RUnlock()
	s.mu.Lock()
	if snapshot.Revision < s.latest.Revision {
		s.mu.Unlock()
		return
	}
	newLogCount := uint64(0)
	if snapshot.LogRevision > s.latest.LogRevision {
		newLogCount = min(snapshot.LogRevision-s.latest.LogRevision, uint64(len(snapshot.Logs)))
	}
	deviceLogs := snapshot.Logs[len(snapshot.Logs)-int(newLogCount):]
	s.latest = snapshot
	reconnected := snapshot.Connection.Phase == "connected" && connection != s.recoveryConnection
	if reconnected {
		s.recoveryConnection, s.recoveryAttempts = connection, 0
	}
	for i := len(snapshot.Logs) - 1; i >= 0; i-- {
		entry := snapshot.Logs[i]
		if !entry.Received {
			continue
		}
		signature := entry.Time + "\x00" + entry.Message
		if signature != s.lastReceivedSignature {
			s.lastReceivedSignature = signature
			s.deviceFeedbackAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
		break
	}
	if !heartbeatAt.IsZero() {
		previous, _ := time.Parse(time.RFC3339Nano, s.deviceFeedbackAt)
		if heartbeatAt.After(previous) {
			s.deviceFeedbackAt = heartbeatAt.UTC().Format(time.RFC3339Nano)
		}
	}
	emitDevice := s.emitDevice
	run := copyControlRun(s.run)
	s.mu.Unlock()
	for _, entry := range deviceLogs {
		direction := "内部"
		if entry.Received {
			direction = "RX"
		} else if entry.Level == "TX" {
			direction = "TX"
		}
		meaning, _, _ := strings.Cut(entry.Message, "\n")
		s.record(InterfaceLogEntry{
			Source: "device", Direction: direction, Level: entry.Level,
			Meaning: meaning, Payload: entry.Time + " " + entry.Message,
		})
	}
	if reconnected && run != nil && run.Phase == "unconfirmed" {
		s.signalStop("设备已重连，优先关闭未确认输出")
	}
	if reconnected {
		s.requestPowerRefresh()
	}
	if emitDevice != nil {
		emitDevice(snapshot)
	}
	if run != nil && run.Phase == "running" && outputPlanIsOff(snapshot, run.Plan) {
		s.actionMu.Lock()
		s.mu.Lock()
		current := copyControlRun(s.run)
		if current != nil && current.ID == run.ID && current.Phase == "running" {
			current.Phase, current.Error = "stopped", ""
			current.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		} else {
			current = nil
		}
		s.mu.Unlock()
		if current != nil {
			if err := s.persistRun(current); err == nil {
				s.mu.Lock()
				s.run = current
				s.mu.Unlock()
				s.controller.InvalidatePowerReadings()
				s.requestPowerRefresh()
			}
		}
		s.actionMu.Unlock()
	}
	s.publishOverview()
}

func outputPlanIsOff(snapshot Snapshot, plan OutputPlan) bool {
	if snapshot.Connection.Phase != "connected" || snapshot.OutputLocked {
		return false
	}
	for _, address := range plan.Targets.Legacy {
		if address < 1 || address > len(snapshot.Legacy) {
			return false
		}
		card := snapshot.Legacy[address-1]
		if card.Enabled || !card.EnableConfirmed || card.Closing {
			return false
		}
	}
	for _, address := range plan.Targets.Narrow {
		if address < 1 || address > len(snapshot.Narrow) {
			return false
		}
		card := snapshot.Narrow[address-1]
		if card.Enabled || !card.Confirmed || card.Pending {
			return false
		}
	}
	return true
}

func (s *InterfaceService) GetInterfaceState() InterfaceState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.overviewLocked(true)
}

func (s *InterfaceService) overviewLocked(includeLogs bool) InterfaceState {
	clients := make([]ControlClient, 0, len(s.sessions))
	var owner *ControlClient
	for _, session := range s.sessions {
		client := session.ControlClient
		client.Controls = session.SessionID == s.ownerID
		clients = append(clients, client)
		if client.Controls {
			owner = &client
		}
	}
	device := s.latest
	logs := []InterfaceLogEntry{}
	if includeLogs {
		logs = slices.Clone(s.logs)
	} else {
		device.Logs = []LogEntry{}
	}
	storageError := s.storageError
	if storageError == "" {
		storageError = s.configError
	}
	return InterfaceState{
		InstanceID: s.instanceID, Seq: s.seq, Settings: publicInterfaceSettings(s.settings),
		TCP: s.tcpStatus, MQTT: s.mqttStatus, Clients: clients, Owner: owner,
		Run: copyControlRun(s.run), Device: device, DeviceFeedbackAt: s.deviceFeedbackAt,
		Logs: logs, StorageError: storageError,
	}
}

func (s *InterfaceService) snapshotMessage() APIMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return APIMessage{
		Version: 1, Type: "event", Event: "state.changed", InstanceID: s.instanceID,
		Seq: s.seq, Time: time.Now().UTC().Format(time.RFC3339Nano), Data: s.overviewLocked(false),
	}
}

func (s *InterfaceService) publishOverview() {
	s.mu.Lock()
	s.seq++
	state := s.overviewLocked(false)
	message := APIMessage{
		Version: 1, Type: "event", Event: "state.changed", InstanceID: s.instanceID,
		Seq: s.seq, Time: time.Now().UTC().Format(time.RFC3339Nano), Data: state,
	}
	s.publishLocked(message)
	for _, session := range s.sessions {
		if session.subscribed {
			s.sendSessionLocked(session, message)
		}
	}
	emit := s.emit
	uiState := s.overviewLocked(true)
	s.mu.Unlock()
	if emit != nil {
		emit(uiState)
	}
}

func (s *InterfaceService) publishLocked(message APIMessage) {
	s.events = append(s.events, message)
	if len(s.events) > 512 {
		s.events = slices.Clone(s.events[len(s.events)-512:])
	}
	for _, channel := range s.subscribers {
		select {
		case channel <- message:
		default:
			// A later sequence number exposes the gap; subscribers resync a
			// snapshot rather than blocking device response handling.
		}
	}
}

func (s *InterfaceService) subscribe() (<-chan APIMessage, func()) {
	id := interfaceID()
	channel := make(chan APIMessage, 128)
	s.mu.Lock()
	s.subscribers[id] = channel
	s.mu.Unlock()
	return channel, func() {
		s.mu.Lock()
		delete(s.subscribers, id)
		s.mu.Unlock()
	}
}

func (s *InterfaceService) record(entry InterfaceLogEntry) {
	s.mu.Lock()
	entry.Payload = redactInterfacePayload(entry.Payload, s.settings)
	for _, secret := range []string{s.settings.TCP.Token, s.settings.MQTT.Password} {
		if secret != "" {
			entry.Meaning = strings.ReplaceAll(entry.Meaning, secret, "***")
		}
	}
	s.logSeq++
	entry.ID = s.logSeq
	entry.Time = time.Now().UTC().Format(time.RFC3339Nano)
	if entry.Level == "" {
		entry.Level = "INFO"
	}
	if len(entry.Payload) > 16384 {
		entry.Payload = entry.Payload[:16384] + "…"
	}
	s.logs = append(s.logs, entry)
	if len(s.logs) > 1000 {
		s.logs = slices.Clone(s.logs[len(s.logs)-1000:])
	}
	message := APIMessage{Version: 1, Type: "event", Event: "log", Time: entry.Time, Data: entry}
	for _, channel := range s.subscribers {
		select {
		case channel <- message:
		default:
		}
	}
	for _, session := range s.sessions {
		if session.subscribed && session.includeLogs {
			s.sendSessionLocked(session, message)
		}
	}
	s.mu.Unlock()
	s.requestNotify()
}

func (s *InterfaceService) callbacks() RemoteCallbacks {
	return RemoteCallbacks{
		Handle: s.handleRemote, Disconnected: s.peerDisconnected,
		Status: s.updateTransportStatus, Record: s.record,
		Snapshot: s.snapshotMessage, Subscribe: s.subscribe,
	}
}

func (s *InterfaceService) updateTransportStatus(kind string, status TransportStatus) {
	s.mu.Lock()
	lostMQTT := kind == "mqtt" && s.mqttStatus.Phase == "connected" && status.Phase != "connected"
	if kind == "tcp" {
		s.tcpStatus = status
	} else {
		s.mqttStatus = status
	}
	s.mu.Unlock()
	if lostMQTT {
		s.peerDisconnected("mqtt", "", "与Broker的控制链路中断")
	}
	s.requestNotify()
}

func (s *InterfaceService) SaveInterfaceSettings(settings InterfaceSettings) error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	return s.saveInterfaceSettings(settings)
}

// The caller holds saveMu; transport shutdown must happen outside actionMu.
func (s *InterfaceService) saveInterfaceSettings(settings InterfaceSettings) error {
	s.actionMu.Lock()
	s.mu.Lock()
	old := s.settings
	busy := runNeedsRecovery(s.run) || s.stopInFlight
	closing := s.closing
	if !closing && !busy {
		s.configApplying = true
	}
	s.mu.Unlock()
	s.actionMu.Unlock()
	if closing || busy || s.controller.GetState().OutputLocked {
		s.mu.Lock()
		s.configApplying = false
		s.mu.Unlock()
		return errors.New("请先关闭当前输出并确认后再修改接口设置")
	}
	defer func() {
		s.mu.Lock()
		s.configApplying = false
		s.mu.Unlock()
		s.requestNotify()
	}()
	if settings.TCP.Token == "" && !settings.TCP.ClearToken {
		settings.TCP.Token = old.TCP.Token
	}
	if settings.MQTT.Password == "" && !settings.MQTT.ClearPassword {
		settings.MQTT.Password = old.MQTT.Password
	}
	if settings.TCP.ClearToken {
		settings.TCP.Token = ""
	}
	if settings.MQTT.ClearPassword {
		settings.MQTT.Password = ""
	}
	settings.TCP.HasToken, settings.MQTT.HasPassword = false, false
	settings.TCP.ClearToken, settings.MQTT.ClearPassword = false, false
	settings.TCP.Mode = "client"
	if host, err := connectionHost(settings.TCP.Host); err == nil {
		settings.TCP.Host = host
	}
	if settings.MQTT.ClientID == "" {
		settings.MQTT.ClientID = randomMQTTClientID()
	}
	if err := validateInterfaceSettings(settings); err != nil {
		return err
	}
	if settings.MQTT.Enabled {
		if _, err := NewMQTTAdapter(settings.MQTT, settings.DeviceID, s.callbacks()); err != nil {
			return err
		}
	}
	if err := writeInterfaceJSON(filepath.Join(s.dir, "interfaces.json"), settings); err != nil {
		return fmt.Errorf("无法保存接口配置：%w", err)
	}
	s.mu.Lock()
	s.settings, s.configError = settings, ""
	for id := range s.sessions {
		s.removeSessionLocked(id)
	}
	s.ownerID = ""
	s.mu.Unlock()
	err := s.applyTransports(settings)
	s.record(InterfaceLogEntry{Source: "local", Meaning: "已应用接口设置"})
	return err
}

func (s *InterfaceService) applyTransports(settings InterfaceSettings) error {
	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()
	if closing {
		return errors.New("程序正在退出")
	}
	if s.tcp != nil {
		s.tcp.Close()
		s.tcp = nil
	}
	if s.mqtt != nil {
		s.mqtt.Close()
		s.mqtt = nil
	}
	s.updateTransportStatus("tcp", TransportStatus{Phase: "disabled", Message: "未启用"})
	s.updateTransportStatus("mqtt", TransportStatus{Phase: "disabled", Message: "未启用"})
	problems := []error{}
	if settings.TCP.Enabled {
		adapter := NewTCPClientAdapter(settings.TCP, time.Duration(settings.HeartbeatTimeoutSeconds)*time.Second, s.callbacks())
		if err := adapter.Start(s.ctx); err != nil {
			problems = append(problems, err)
		} else {
			s.tcp = adapter
		}
	}
	if settings.MQTT.Enabled {
		adapter, err := NewMQTTAdapter(settings.MQTT, settings.DeviceID, s.callbacks())
		if err == nil {
			err = adapter.Start(s.ctx)
		}
		if err != nil {
			problems = append(problems, err)
		} else {
			s.mqtt = adapter
		}
	}
	return errors.Join(problems...)
}

func (s *InterfaceService) persistRun(run *ControlRun) error {
	if s.store == nil {
		return errors.New("任务存储不可用")
	}
	err := s.store.commit(func(journal *interfaceJournal) { journal.Run = copyControlRun(run) })
	if err != nil {
		s.mu.Lock()
		s.storageError = "无法持久化任务：" + err.Error()
		s.mu.Unlock()
	}
	return err
}

func (s *InterfaceService) signalStop(reason string) {
	s.mu.Lock()
	if s.runCancel != nil {
		s.runCancel()
	}
	closing := s.closing
	s.mu.Unlock()
	if closing {
		return
	}
	select {
	case s.stopSignals <- reason:
	default:
	}
}

func (s *InterfaceService) pollDevice() {
	s.mu.Lock()
	busy := runNeedsRecovery(s.run) && s.run.Phase != "running"
	closing := s.closing
	queued := len(s.powerQueries) > 0
	s.mu.Unlock()
	if busy || closing || !queued {
		return
	}
	snapshot := s.controller.GetState()
	if snapshot.Connection.Phase != "connected" {
		return
	}
	s.controller.mu.RLock()
	pending := len(s.controller.pendingSpecialStatuses) > 0
	s.controller.mu.RUnlock()
	if pending {
		return
	}
	s.actionMu.Lock()
	s.mu.Lock()
	canQuery := !s.closing && len(s.powerQueries) > 0 && (!runNeedsRecovery(s.run) || s.run.Phase == "running")
	address := 0
	if canQuery {
		address = s.powerQueries[0]
		s.powerQueries = s.powerQueries[1:]
	}
	s.mu.Unlock()
	if canQuery {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			_ = s.controller.LegacyStatusQuery(address)
		}()
	}
	s.actionMu.Unlock()
}

func (s *InterfaceService) requestPowerRefresh() {
	s.mu.Lock()
	s.powerQueries = []int{1, 2, 3, 4}
	s.mu.Unlock()
}

func (s *InterfaceService) ConnectDevice(host string, port int) error {
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	return s.connectDevice(host, port)
}

func (s *InterfaceService) connectDevice(host string, port int) error {
	s.mu.Lock()
	run := copyControlRun(s.run)
	closing := s.closing
	applying := s.configApplying
	s.mu.Unlock()
	if closing {
		return errors.New("程序正在退出")
	}
	if applying {
		return errors.New("接口配置正在应用，请稍后重试")
	}
	if runNeedsRecovery(run) && (host != run.DeviceHost || port != run.DevicePort) {
		return errors.New("原任务尚未确认关闭，请先连接原设备完成关闭")
	}
	return s.controller.Connect(host, port)
}

func (s *InterfaceService) DisconnectDevice() error {
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	return s.disconnectDevice()
}

func (s *InterfaceService) disconnectDevice() error {
	if !s.canQuit() {
		return errors.New("请先关闭当前输出，待设备确认后再断开连接")
	}
	return s.controller.DisconnectIfIdle()
}

func (s *InterfaceService) QueryDeviceVersion() error {
	return s.controller.QueryDeviceVersion()
}

func (s *InterfaceService) PreviewOutput(request OutputRequest) (OutputPlan, error) {
	return PlanOutput(request)
}

func interfacePayload(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return "消息无法编码"
	}
	return string(data)
}
