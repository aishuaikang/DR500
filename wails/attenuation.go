package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"strconv"
	"time"

	"dr500/protocol"
)

// Value is optional on the wire: an omitted value must never turn into ATT 0.
type AttenuationCommand struct {
	Source int      `json:"source"`
	Action string   `json:"action"`
	Value  *float64 `json:"value,omitempty"`
}

type AttenuationState struct {
	Phase string   `json:"phase,omitempty"`
	Value *float64 `json:"value,omitempty"`
	Error string   `json:"error,omitempty"`
	// LastSentDB is a display-only record, independent of the live connection.
	LastSentDB *float64 `json:"lastSentDB,omitempty"`
}

func signal05Endpoint(connection ConnectionState) string {
	return net.JoinHostPort(connection.Host, strconv.Itoa(connection.Port))
}

// Load before the first service snapshot. Never replay a setting on connection.
func (c *Controller) loadSignal05History(path string) {
	data, err := os.ReadFile(path)
	var values map[string]float64
	c.mu.Lock()
	defer c.mu.Unlock()
	c.signal05HistoryPath = path
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil || json.Unmarshal(data, &values) != nil {
		c.logLocked("WARN", "无法读取 Signal05 下发记录")
		return
	}
	for key, value := range values {
		if value < 10 || value > 40 || math.Round(value*1000)/1000 != value {
			delete(values, key)
		}
	}
	c.signal05History = values
}

// Both manual write paths hold commandMu. Record the encoded value only after
// the complete frame was sent. A storage failure must not invite a second send.
func (c *Controller) sendSignal05Attenuation(payload []byte, description string) error {
	if err := c.sendCommand(5, 0x90, payload, description); err != nil {
		return err
	}
	value := float64(binary.BigEndian.Uint32(payload)) / 1000
	c.mu.Lock()
	if c.signal05History == nil {
		c.signal05History = make(map[string]float64)
	}
	c.signal05History[signal05Endpoint(c.state.Connection)] = value
	c.state.Attenuation[4] = AttenuationState{Phase: "sent", Value: &value}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	if c.signal05HistoryPath != "" {
		if err := writeInterfaceJSON(c.signal05HistoryPath, c.signal05History); err != nil {
			c.mu.Lock()
			c.logLocked("WARN", "Signal05 已下发，但无法保存下发记录："+err.Error())
			snapshot = c.changedLocked()
			c.mu.Unlock()
			c.publish(snapshot)
		}
	}
	return nil
}

func (s *InterfaceService) ConfigureAttenuation(request AttenuationCommand) error {
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	s.mu.Lock()
	busy := s.closing || s.configApplying || s.stopInFlight || runNeedsRecovery(s.run)
	owned := s.ownerID != ""
	s.mu.Unlock()
	if busy {
		return errors.New("当前任务或配置尚未完成，请稍后再试")
	}
	if owned {
		return errors.New("远程控制中，请先释放控制权")
	}
	return s.controller.configureAttenuation(request)
}

func (c *Controller) configureAttenuation(request AttenuationCommand) error {
	source := request.Source
	if source < 1 || source > 6 {
		return errors.New("请选择 Signal01～06")
	}
	var payload []byte
	var err error
	var next AttenuationState
	function := 0x24
	var description string
	switch request.Action {
	case "read":
		if request.Value != nil {
			return errors.New("读取时无需指定衰减值")
		}
		payload, err = protocol.LegacyATTPayload(source, false, 0)
		next.Phase = "reading"
		description = fmt.Sprintf("读取 Signal%02d 功放 ATT", source)
	case "write":
		if request.Value == nil {
			return errors.New("请填写衰减值")
		}
		value := *request.Value
		next.Value = &value
		if source <= 4 {
			if value != math.Trunc(value) || value < 0 || value > 10 {
				return errors.New("功放 ATT 必须是 0～10 的整数")
			}
			payload, err = protocol.LegacyATTPayload(source, true, int(value))
			next.Phase = "writing"
			description = fmt.Sprintf("写入保存 Signal%02d 功放 ATT=%.0f 档", source, value)
		} else {
			if math.Round(value*1000)/1000 != value {
				return errors.New("数字源衰减值最多保留三位小数")
			}
			function = 0x90
			payload, err = protocol.AttenuationPayloadDB(value)
			// The digital source protocol defines a write, not a readback.
			next.Phase = "sent"
			description = fmt.Sprintf("Signal%02d 手动衰减=%.3f dB", source, value)
		}
	case "auto":
		if source != 6 || request.Value != nil {
			return errors.New("仅 Signal06 支持恢复启动预设")
		}
	default:
		return errors.New("衰减操作无效")
	}
	if err != nil {
		return err
	}

	// Keep the write and registration together with respect to incoming frames.
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	c.mu.RLock()
	connected := c.active != nil && c.state.Connection.Phase == "connected"
	locked := c.hasOutputLocked()
	phase := c.state.Attenuation[source-1].Phase
	c.mu.RUnlock()
	if !connected {
		return errors.New("请先连接设备")
	}
	if locked {
		return errors.New("请先关闭输出，待设备确认后再设置衰减值")
	}
	if phase == "reading" || phase == "writing" {
		return fmt.Errorf("Signal%02d 正在等待功放应答", source)
	}
	if source == 5 {
		return c.sendSignal05Attenuation(payload, description)
	}
	if request.Action != "auto" {
		if err := c.sendCommand(source, function, payload, description); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.state.Attenuation[source-1] = next
	if source <= 4 {
		c.attDeadlines[source-1] = time.Now().Add(replyTimeout)
	} else if request.Action == "auto" {
		c.logLocked("INFO", "Signal06 已恢复自动衰减，下次启动时按波形和频段设置")
	}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

// Only match the outstanding operation on this source in the current session.
func (c *Controller) applyATTReplyLocked(frame protocol.Frame) bool {
	if frame.Address < 1 || frame.Address > 4 || frame.IsLogRequestEcho(false) {
		return false
	}
	i := int(frame.Address) - 1
	row := &c.state.Attenuation[i]
	if row.Phase != "reading" && row.Phase != "writing" {
		return false
	}
	if frame.Ack != 0 {
		*row = AttenuationState{Phase: "error", Error: frame.AckDescription()}
	} else {
		value, write, ok := frame.LegacyATTResult()
		if !ok || write != (row.Phase == "writing") {
			return false
		}
		measured := float64(value)
		if write && (row.Value == nil || *row.Value != measured) {
			return false
		}
		row.Phase = "read"
		if write {
			row.Phase = "saved"
		}
		row.Value = &measured
	}
	c.attDeadlines[i] = time.Time{}
	return true
}

// The manual Signal06 value belongs to this device connection. Switching
// back to auto schedules the original preset for the next start only.
func (c *Controller) manualSignal06() (float64, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	row := c.state.Attenuation[5]
	if row.Phase != "sent" || row.Value == nil {
		return 0, false
	}
	return *row.Value, true
}
