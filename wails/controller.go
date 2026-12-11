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
	defaultHost   = "192.168.2.7"
	defaultPort   = 8082
	maxLogEntries = 2000
)

type ConnectionState struct {
	Phase        string `json:"phase"`
	Status       string `json:"status"`
	Host         string `json:"host"`
	Port         int    `json:"port"`
	DeviceStatus string `json:"deviceStatus"`
}

type LegacyState struct {
	Address                int    `json:"address"`
	LowMHz                 int    `json:"lowMHz"`
	HighMHz                int    `json:"highMHz"`
	Band                   string `json:"band"`
	StartMHz               int    `json:"startMHz"`
	StopMHz                int    `json:"stopMHz"`
	FrequencyQueryRevision uint64 `json:"frequencyQueryRevision"`
	Status                 string `json:"status"`
	Tone                   string `json:"tone"`
}

type NarrowState struct {
	Address int    `json:"address"`
	Status  string `json:"status"`
	Tone    string `json:"tone"`
}

type SpecialState struct {
	Status       string `json:"status"`
	Tone         string `json:"tone"`
	PAStatus     string `json:"paStatus"`
	PATone       string `json:"paTone"`
	LastSource   int    `json:"lastSource"`
	ActiveSource int    `json:"activeSource"`
	ActivePA     int    `json:"activePA"`
}

type HeartbeatState struct {
	Auto            bool   `json:"auto"`
	IntervalSeconds int    `json:"intervalSeconds"`
	LogFrames       bool   `json:"logFrames"`
	Status          string `json:"status"`
}

type LogEntry struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

type Snapshot struct {
	Revision      uint64          `json:"revision"`
	Connection    ConnectionState `json:"connection"`
	Legacy        []LegacyState   `json:"legacy"`
	Narrow        []NarrowState   `json:"narrow"`
	Special       SpecialState    `json:"special"`
	Heartbeat     HeartbeatState  `json:"heartbeat"`
	LastResponse  string          `json:"lastResponse"`
	Logs          []LogEntry      `json:"logs"`
	StatusMessage string          `json:"statusMessage"`
}

type connectionSession struct {
	ctx              context.Context
	cancel           context.CancelFunc
	conn             net.Conn
	connectedAt      time.Time
	heartbeatChanged chan struct{}
	done             chan struct{}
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
}

type Controller struct {
	mu                   sync.RWMutex
	commandMu            sync.Mutex
	state                Snapshot
	intent               *connectionIntent
	active               *connectionSession
	lastHeartbeatSent    time.Time
	lastHeartbeatAck     time.Time
	lastNarrowCommand    map[int]bool
	pendingSpecialStarts []pendingSpecialStart
	outputGeneration     uint64
	outputTimer          *time.Timer
	pendingSpecialStatus int
	emitState            func(Snapshot)
	savePath             func() (string, error)
}

func NewController() *Controller {
	defaults := [4][2]int{{900, 950}, {1500, 1540}, {2400, 2440}, {5600, 5800}}
	state := Snapshot{
		Connection:    ConnectionState{Phase: "disconnected", Status: "disconnected", Host: defaultHost, Port: defaultPort, DeviceStatus: "● 设备状态未知"},
		Heartbeat:     HeartbeatState{Auto: true, IntervalSeconds: 30, Status: "未连接"},
		Special:       SpecialState{Status: "当前输出：未启动", PAStatus: "功放状态：未查询", Tone: "neutral", PATone: "neutral"},
		LastResponse:  "暂无应答",
		StatusMessage: "就绪",
		Legacy:        make([]LegacyState, 4),
		Narrow:        []NarrowState{{Address: 1, Status: "关闭/未知", Tone: "neutral"}, {Address: 2, Status: "关闭/未知", Tone: "neutral"}},
		Logs:          []LogEntry{},
	}
	for index := range state.Legacy {
		address := index + 1
		band := protocol.LegacyBands[address]
		state.Legacy[index] = LegacyState{
			Address: address, LowMHz: band.LowMHz, HighMHz: band.HighMHz, Band: band.Label,
			StartMHz: defaults[index][0], StopMHz: defaults[index][1], Status: "待机", Tone: "neutral",
		}
	}
	return &Controller{state: state, lastNarrowCommand: map[int]bool{}}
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
	snapshot.Legacy = slices.Clone(c.state.Legacy)
	snapshot.Narrow = slices.Clone(c.state.Narrow)
	snapshot.Logs = slices.Clone(c.state.Logs)
	return snapshot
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
	c.state.Logs = append(c.state.Logs, LogEntry{Time: time.Now().Format("15:04:05.000"), Level: level, Message: message})
	if len(c.state.Logs) > maxLogEntries {
		copy(c.state.Logs, c.state.Logs[len(c.state.Logs)-maxLogEntries:])
		c.state.Logs = c.state.Logs[:maxLogEntries]
	}
}

func (c *Controller) cancelOutputTimerLocked() {
	c.outputGeneration++
	if c.outputTimer != nil {
		c.outputTimer.Stop()
		c.outputTimer = nil
	}
}

func (c *Controller) startOutputTimerLocked(source, durationSeconds int) {
	c.cancelOutputTimerLocked()
	if durationSeconds == 0 {
		return
	}
	generation := c.outputGeneration
	c.outputTimer = time.AfterFunc(time.Duration(durationSeconds)*time.Second, func() {
		c.mu.Lock()
		if c.outputGeneration != generation || c.state.Special.ActiveSource != source || c.state.Special.Tone != "success" {
			c.mu.Unlock()
			return
		}
		c.outputTimer = nil
		c.state.Special.Status = fmt.Sprintf("当前输出：Signal%02d 设定的%d秒已到", source, durationSeconds)
		c.state.Special.Tone = "neutral"
		c.state.Special.ActiveSource = 0
		c.state.Special.ActivePA = 0
		if c.pendingSpecialStatus == source {
			c.pendingSpecialStatus = 0
		}
		c.state.Special.PAStatus = "功放状态：输出已结束"
		c.state.Special.PATone = "neutral"
		snapshot := c.changedLocked()
		c.mu.Unlock()
		c.publish(snapshot)
	})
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
