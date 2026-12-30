package main

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"dr500/protocol"
)

const (
	defaultHost              = "192.168.100.109"
	defaultPort              = 8082
	defaultNoiseBandwidthMHz = 50
	maxLogEntries            = 2000
	replyTimeout             = 8 * time.Second
)

type ConnectionState struct {
	Phase          string `json:"phase"`
	Status         string `json:"status"`
	Host           string `json:"host"`
	Port           int    `json:"port"`
	DeviceStatus   string `json:"deviceStatus"`
	DeviceVersion  string `json:"deviceVersion"`
	VersionPending bool   `json:"versionPending"`
	VersionError   string `json:"versionError"`
}

type LegacyState struct {
	Address                int    `json:"address"`
	LowMHz                 int    `json:"lowMHz"`
	HighMHz                int    `json:"highMHz"`
	Band                   string `json:"band"`
	StartMHz               int    `json:"startMHz"`
	StopMHz                int    `json:"stopMHz"`
	Enabled                bool   `json:"enabled"`
	EnableConfirmed        bool   `json:"enableConfirmed"`
	EnableResult           string `json:"enableResult"`
	EnableError            string `json:"enableError"`
	AutoStopAt             string `json:"autoStopAt"`
	Closing                bool   `json:"closing"`
	FrequencyResult        string `json:"frequencyResult"`
	FrequencyQueryRevision uint64 `json:"frequencyQueryRevision"`
	Status                 string `json:"status"`
	Tone                   string `json:"tone"`
}

type NarrowState struct {
	AutoStopAt string `json:"autoStopAt"`
	Address    int    `json:"address"`
	Enabled    bool   `json:"enabled"`
	Confirmed  bool   `json:"confirmed"`
	Pending    bool   `json:"pending"`
	Closing    bool   `json:"closing"`
	Status     string `json:"status"`
	Tone       string `json:"tone"`
}

type SpecialOutputState struct {
	AutoStopAt      string `json:"autoStopAt"`
	Source          int    `json:"source"`
	PowerAmplifier  int    `json:"powerAmplifier"`
	DurationSeconds int    `json:"durationSeconds"`
}

type SpecialState struct {
	Bands         [5]protocol.SourceBand `json:"bands"`
	Status        string                 `json:"status"`
	Tone          string                 `json:"tone"`
	PAStatus      string                 `json:"paStatus"`
	PATone        string                 `json:"paTone"`
	LastSource    int                    `json:"lastSource"`
	ActiveSource  int                    `json:"activeSource"`
	ActivePA      int                    `json:"activePA"`
	ActiveOutputs []SpecialOutputState   `json:"activeOutputs"`
	PendingStarts []int                  `json:"pendingStarts"`
	PendingStops  []int                  `json:"pendingStops"`
	Unconfirmed   []int                  `json:"unconfirmed"`
}

type HeartbeatState struct {
	Auto            bool   `json:"auto"`
	IntervalSeconds int    `json:"intervalSeconds"`
	LogFrames       bool   `json:"logFrames"`
	Status          string `json:"status"`
}

type LogEntry struct {
	Time      string `json:"time"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	Heartbeat bool   `json:"heartbeat,omitempty"`
	Received  bool   `json:"received,omitempty"`
	// Keep the original direction-specific interpretation after the pending query expires.
	frequencyQuery bool
}

type Snapshot struct {
	Revision          uint64                `json:"revision"`
	OutputLocked      bool                  `json:"outputLocked"`
	Connection        ConnectionState       `json:"connection"`
	Legacy            []LegacyState         `json:"legacy"`
	Attenuation       [6]AttenuationState   `json:"attenuation"`
	Narrow            []NarrowState         `json:"narrow"`
	PowerAmplifiers   []PowerAmplifierState `json:"powerAmplifiers"`
	SignalPowers      []SignalPowerState    `json:"signalPowers"`
	Special           SpecialState          `json:"special"`
	RecentStops       []string              `json:"recentStops"`
	Heartbeat         HeartbeatState        `json:"heartbeat"`
	LastResponse      string                `json:"lastResponse"`
	LastResponseTone  string                `json:"lastResponseTone"`
	LogRevision       uint64                `json:"logRevision"`
	HideHeartbeatLogs bool                  `json:"hideHeartbeatLogs"`
	ShowLogFrames     bool                  `json:"showLogFrames"`
	LogLevels         []string              `json:"logLevels"`
	Logs              []LogEntry            `json:"logs"`
	StatusMessage     string                `json:"statusMessage"`
}

type connectionSession struct {
	ctx                   context.Context
	cancel                context.CancelFunc
	conn                  net.Conn
	connectedAt           time.Time
	heartbeatWatchStarted time.Time
	versionDeadline       time.Time
	heartbeatChanged      chan struct{}
	done                  chan struct{}
}

type connectionIntent struct {
	ctx    context.Context
	cancel context.CancelFunc
}

type pendingSpecialStart struct {
	source          int
	mode            int
	pa              int
	durationSeconds int
	deadline        time.Time
}

type pendingStop struct {
	deadline time.Time
	timed    bool
}

type specialProblem struct {
	message     string
	unconfirmed bool
}

type pendingLegacyEnable struct {
	address         int
	entries         []protocol.LegacyEnableEntry
	deadline        time.Time
	durationSeconds int
}

type pendingFrequency struct {
	address           int
	query             bool
	startMHz, stopMHz int
	deadline          time.Time
}

type pendingPAQuery struct {
	id       uint64
	source   int
	pa       int
	deadline time.Time
}

type Controller struct {
	logPrefsMu             sync.Mutex
	logPrefsPath           string
	mu                     sync.RWMutex
	commandMu              sync.Mutex
	state                  Snapshot
	startingOutput         bool
	exiting                bool
	intent                 *connectionIntent
	active                 *connectionSession
	lastHeartbeatSent      time.Time
	lastHeartbeatAck       time.Time
	lastNarrowCommand      map[int]bool
	narrowDeadline         time.Time
	narrowDuration         int
	narrowTimer            *time.Timer
	narrowStopRequested    bool
	pendingFrequency       map[int]pendingFrequency
	attDeadlines           [4]time.Time
	signal05History        map[string]float64
	signal05HistoryPath    string
	pendingLegacyEnables   []pendingLegacyEnable
	pendingSpecialStarts   []pendingSpecialStart
	pendingStops           map[int]pendingStop
	specialProblems        map[int]specialProblem
	outputTimers           map[int]*time.Timer
	pendingSpecialStatuses []pendingPAQuery
	nextPAQueryID          uint64
	lastConfirmedSignal6PA int
	emitState              func(Snapshot)
	savePath               func() (string, error)
}

func NewController() *Controller {
	defaultStartsMHz := [...]int{750, 1500, 2400, 5600}
	state := Snapshot{
		Connection:        ConnectionState{Phase: "disconnected", Status: "disconnected", Host: defaultHost, Port: defaultPort, DeviceStatus: "● 设备状态未知"},
		Heartbeat:         HeartbeatState{Auto: true, IntervalSeconds: 30, Status: "未连接"},
		Special:           SpecialState{Status: "当前输出：未启动", PAStatus: "功放状态：未查询", Tone: "neutral", PATone: "neutral", ActiveOutputs: []SpecialOutputState{}},
		LastResponse:      "暂无应答",
		StatusMessage:     "就绪",
		Legacy:            make([]LegacyState, len(defaultStartsMHz)),
		Narrow:            []NarrowState{{Address: 1, Status: "关闭/未知", Tone: "neutral"}, {Address: 2, Status: "关闭/未知", Tone: "neutral"}},
		PowerAmplifiers:   initialPowerAmplifiers(),
		Logs:              []LogEntry{},
		HideHeartbeatLogs: true,
		ShowLogFrames:     true,
	}
	state.Special.Bands = protocol.SpecialBands()
	for index, startMHz := range defaultStartsMHz {
		address := index + 1
		band := protocol.LegacyBands[address]
		state.Legacy[index] = LegacyState{
			Address: address, LowMHz: band.LowMHz, HighMHz: band.HighMHz, Band: band.Label,
			StartMHz: startMHz, StopMHz: startMHz + defaultNoiseBandwidthMHz, Status: "待机", Tone: "neutral",
		}
	}
	return &Controller{
		state: state, pendingFrequency: make(map[int]pendingFrequency), pendingStops: make(map[int]pendingStop),
		specialProblems: make(map[int]specialProblem),
		outputTimers:    make(map[int]*time.Timer),
	}
}

func (c *Controller) setEmitter(emitter func(Snapshot)) {
	c.emitState = emitter
}

func (c *Controller) setSavePath(selector func() (string, error)) {
	c.savePath = selector
}

func (c *Controller) GetState() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.snapshotLocked()
}

func (c *Controller) snapshotLocked() Snapshot {
	snapshot := c.state
	if value, ok := c.signal05History[signal05Endpoint(snapshot.Connection)]; ok {
		snapshot.Attenuation[4].LastSentDB = &value
	}
	snapshot.OutputLocked = c.hasOutputLocked()
	snapshot.Legacy = slices.Clone(c.state.Legacy)
	snapshot.Narrow = slices.Clone(c.state.Narrow)
	snapshot.PowerAmplifiers = clonePowerAmplifiers(c.state.PowerAmplifiers)
	snapshot.SignalPowers = c.signalPowersLocked()
	for i, channel := range snapshot.Narrow {
		opening, pending := c.lastNarrowCommand[channel.Address]
		snapshot.Narrow[i].Closing = pending && (!opening || c.narrowStopRequested)
	}
	snapshot.Special.ActiveOutputs = slices.Clone(c.state.Special.ActiveOutputs)
	snapshot.RecentStops = slices.Clone(c.state.RecentStops)
	c.describeSpecialLocked(&snapshot.Special)
	snapshot.Logs = slices.Clone(c.state.Logs)
	snapshot.LogLevels = slices.Clone(c.state.LogLevels)
	return snapshot
}

// Derive the readout from each source. A successful reply on one
// source must never hide a pending stop or a failed reply on the other.
func (c *Controller) describeSpecialLocked(state *SpecialState) {
	var messages []string
	var running []SpecialOutputState
	for _, output := range state.ActiveOutputs {
		if _, stopping := c.pendingStops[output.Source]; !stopping && !c.specialProblems[output.Source].unconfirmed {
			running = append(running, output)
		}
	}
	if len(running) > 0 {
		messages = append(messages, activeSpecialNames(running)+" 运行中")
		state.Tone = "success"
	}
	for _, source := range []int{6, 5} {
		if stop, ok := c.pendingStops[source]; ok {
			state.PendingStops = append(state.PendingStops, source)
			text := fmt.Sprintf("Signal%02d 等待关闭应答", source)
			if stop.timed {
				text = "本机定时到期，" + text
			}
			messages = append(messages, text)
		} else if slices.ContainsFunc(c.pendingSpecialStarts, func(p pendingSpecialStart) bool { return p.source == source }) {
			state.PendingStarts = append(state.PendingStarts, source)
			messages = append(messages, fmt.Sprintf("Signal%02d 等待启动应答", source))
		}
		if problem, ok := c.specialProblems[source]; ok {
			if problem.unconfirmed {
				state.Unconfirmed = append(state.Unconfirmed, source)
			}
			messages = append(messages, problem.message)
		}
	}
	if len(messages) != 0 {
		state.Status = "当前输出：" + strings.Join(messages, "；")
	}
	if len(state.PendingStarts)+len(state.PendingStops) > 0 {
		state.Tone = "warning"
	}
	if len(c.specialProblems) > 0 {
		state.Tone = "error"
	}
}

func (c *Controller) changedLocked() Snapshot {
	c.state.Revision++
	return c.snapshotLocked()
}

func (c *Controller) publish(snapshot Snapshot) {
	if c.emitState != nil {
		c.emitState(snapshot)
	}
}

func (c *Controller) logLocked(level, message string) {
	c.appendLogLocked(LogEntry{Level: level, Message: message})
}

func (c *Controller) logHeartbeatLocked(level, message string) {
	c.appendLogLocked(LogEntry{Level: level, Message: message, Heartbeat: true})
}

func (c *Controller) appendLogLocked(entry LogEntry) {
	entry.Time = time.Now().Format("15:04:05.000")
	c.state.LogRevision++
	c.state.Logs = append(c.state.Logs, entry)
	if len(c.state.Logs) > maxLogEntries {
		copy(c.state.Logs, c.state.Logs[len(c.state.Logs)-maxLogEntries:])
		c.state.Logs = c.state.Logs[:maxLogEntries]
	}
}

func (c *Controller) cancelOutputTimerLocked() {
	for _, timer := range c.outputTimers {
		timer.Stop()
	}
	clear(c.outputTimers)
}

// Multiple stop replies can arrive separately after one click or expiry.
// Only show confirmed stops since the last start in this session.
func (c *Controller) recordStopLocked(name string) {
	if !slices.Contains(c.state.RecentStops, name) {
		c.state.RecentStops = append(c.state.RecentStops, name)
	}
}

func (c *Controller) cancelOutputTimerForSourceLocked(source int) {
	timer := c.outputTimers[source]
	if timer == nil {
		return
	}
	delete(c.outputTimers, source)
	// 同一帧确认的多路共用到期时刻，提前关闭一路不能取消其他路。
	for _, other := range c.outputTimers {
		if other == timer {
			return
		}
	}
	timer.Stop()
}

func outputDeadline(seconds int) string {
	if seconds == 0 {
		return ""
	}
	return time.Now().Add(time.Duration(seconds) * time.Second).Format(time.RFC3339Nano)
}

func (c *Controller) startOutputTimerLocked(source, durationSeconds int) {
	c.scheduleOutputTimerLocked([]int{source}, durationSeconds)
	for index, output := range c.state.Special.ActiveOutputs {
		if output.Source == source {
			c.state.Special.ActiveOutputs[index].AutoStopAt = outputDeadline(durationSeconds)
		}
	}
}

func (c *Controller) scheduleOutputTimerLocked(sources []int, durationSeconds int) {
	for _, source := range sources {
		c.cancelOutputTimerForSourceLocked(source)
	}
	if durationSeconds == 0 || len(sources) == 0 {
		return
	}
	session := c.active
	var timer *time.Timer
	timer = time.AfterFunc(time.Duration(durationSeconds)*time.Second, func() {
		c.commandMu.Lock()
		defer c.commandMu.Unlock()
		c.mu.Lock()
		if c.active != session {
			c.mu.Unlock()
			return
		}
		// A stopped callback may already be waiting for commandMu. Only its
		// original, still-owned channels can be closed by this invocation.
		var due []int
		for _, source := range sources {
			if c.outputTimers[source] == timer {
				delete(c.outputTimers, source)
				due = append(due, source)
			}
		}
		c.mu.Unlock()
		if len(due) == 0 {
			return
		}
		if _, legacy := protocol.LegacyBands[due[0]]; legacy {
			_ = c.sendLegacyEnableLocked(due, false, 0, "本机定时到期，")
		} else {
			_ = c.stopSpecialLocked(due[0], true)
		}
	})
	for _, source := range sources {
		c.outputTimers[source] = timer
	}
}
func activeSpecialNames(outputs []SpecialOutputState) string {
	names := make([]string, 0, len(outputs))
	for _, output := range outputs {
		name := fmt.Sprintf("Signal%02d", output.Source)
		if output.DurationSeconds > 0 {
			name += fmt.Sprintf("（%d秒）", output.DurationSeconds)
		}
		names = append(names, name)
	}
	return strings.Join(names, "、")
}

func (c *Controller) addActiveOutputLocked(source, pa, durationSeconds int) {
	if source == 6 && isWidebandPowerAddress(pa) {
		c.lastConfirmedSignal6PA = pa
	}
	for index, output := range c.state.Special.ActiveOutputs {
		if output.Source == source {
			c.state.Special.ActiveOutputs[index].PowerAmplifier = pa
			c.state.Special.ActiveOutputs[index].DurationSeconds = durationSeconds
			c.state.Special.ActiveSource = source
			c.state.Special.ActivePA = pa
			return
		}
	}
	c.state.Special.ActiveOutputs = append(c.state.Special.ActiveOutputs, SpecialOutputState{Source: source, PowerAmplifier: pa, DurationSeconds: durationSeconds})
	c.state.Special.ActiveSource = source
	c.state.Special.ActivePA = pa
}

func (c *Controller) removeActiveOutputLocked(source int) {
	outputs := c.state.Special.ActiveOutputs[:0]
	for _, output := range c.state.Special.ActiveOutputs {
		if output.Source != source {
			outputs = append(outputs, output)
		}
	}
	c.state.Special.ActiveOutputs = outputs
	if c.state.Special.ActiveSource == source {
		c.state.Special.ActiveSource = 0
		c.state.Special.ActivePA = 0
		if len(outputs) > 0 {
			last := outputs[len(outputs)-1]
			c.state.Special.ActiveSource = last.Source
			c.state.Special.ActivePA = last.PowerAmplifier
		}
	}
}

func (c *Controller) takePendingPAQueryLocked(address int) (pendingPAQuery, bool) {
	for i, query := range c.pendingSpecialStatuses {
		if (address <= 4 && query.pa == address) || (address > 4 && query.source == address) {
			c.pendingSpecialStatuses = slices.Delete(c.pendingSpecialStatuses, i, i+1)
			return query, true
		}
	}
	return pendingPAQuery{}, false
}

func (c *Controller) removePendingSpecialStatusLocked(source int) {
	retiredPAs := []int{}
	c.pendingSpecialStatuses = slices.DeleteFunc(c.pendingSpecialStatuses, func(query pendingPAQuery) bool {
		if query.source != source {
			return false
		}
		retiredPAs = append(retiredPAs, query.pa)
		return true
	})
	for _, address := range retiredPAs {
		state := c.widebandPowerStateLocked(address)
		if state == nil || c.hasPendingPowerQueryLocked(address) {
			continue
		}
		state.QueryState, state.QueryError = PowerQueryStale, "输出已切换，等待功放状态重新读回"
	}
}
func (c *Controller) takeSpecialStartLocked(source, mode int) pendingSpecialStart {
	for index, pending := range c.pendingSpecialStarts {
		if pending.source == source && pending.mode == mode {
			c.pendingSpecialStarts = append(c.pendingSpecialStarts[:index], c.pendingSpecialStarts[index+1:]...)
			return pending
		}
	}
	return pendingSpecialStart{}
}

func (c *Controller) reportError(err error) error {
	c.mu.Lock()
	c.logLocked("ERROR", err.Error())
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return err
}

func (c *Controller) ClearLog() {
	c.mu.Lock()
	c.state.LogRevision++
	c.state.Logs = []LogEntry{}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *Controller) logText() string {
	c.mu.RLock()
	logs := slices.Clone(c.state.Logs)
	c.mu.RUnlock()
	var text strings.Builder
	for _, entry := range logs {
		fmt.Fprintf(&text, "[%s] %s %s\n", entry.Time, entry.Level, entry.Message)
	}
	return text.String()
}
