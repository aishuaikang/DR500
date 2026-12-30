package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"dr500/protocol"
)

// A successful frame ACK does not imply that every addressed channel succeeded.
func describeReply(frame protocol.Frame, query bool) (string, string) {
	if frame.Ack != 0 {
		return "ERROR", frame.AckDescription()
	}
	if frame.IsLogRequestEcho(query) {
		return "WARN", protocol.LogEchoText
	}
	_, single := protocol.LegacyBands[int(frame.Address)]
	if (single || frame.Address == 0xFF) && (frame.Function == 0x21 || (frame.Function == 0x28 && !query)) {
		statuses, err := frame.LegacyResults()
		if err != nil {
			return "WARN", err.Error()
		}
		if len(statuses) > 0 {
			level := "RX"
			var parts []string
			for address := 1; address <= len(protocol.LegacyBands); address++ {
				if status, ok := statuses[address]; ok {
					if status != 0 {
						level = "ERROR"
					}
					parts = append(parts, fmt.Sprintf("Signal%02d %s", address, frame.LegacyStatusText(status)))
				}
			}
			return level, strings.Join(parts, "、")
		}
	}
	return "RX", frame.AckDescription()
}

func (c *Controller) onFrame(session *connectionSession, frame protocol.Frame) {
	c.commandMu.Lock()
	c.mu.Lock()
	if c.active != session {
		c.mu.Unlock()
		c.commandMu.Unlock()
		return
	}
	if frame.Function == 0x0A || frame.Function == 0x0B {
		c.applyDeviceReplyLocked(frame)
		snapshot := c.changedLocked()
		c.mu.Unlock()
		c.commandMu.Unlock()
		c.publish(snapshot)
		return
	}

	query := frame.Function == 0x28 && c.pendingFrequency[int(frame.Address)].query
	level, result := describeReply(frame, query)
	functionText := protocol.FunctionName(frame.Address, frame.Function, query)
	deviceName := fmt.Sprintf("Signal%02d", frame.Address)
	if frame.Address == 0xFF {
		deviceName = "全部通道"
	} else if frame.Address == 0 {
		deviceName = "设备"
	}
	c.state.LastResponse = fmt.Sprintf("%s · %s · %s · %s",
		time.Now().Format("15:04:05"), deviceName, functionText, result)
	c.state.LastResponseTone = "success"
	if level == "ERROR" {
		c.state.LastResponseTone = "error"
	} else if level == "WARN" {
		c.state.LastResponseTone = "warning"
	}
	c.appendLogLocked(LogEntry{
		Level: level, Received: true, frequencyQuery: query,
		Message: fmt.Sprintf("ADDR=0x%02X %s ACK=0x%02X %s\n    %s",
			frame.Address, functionText, frame.Ack, result, frame.Hex()),
	})
	autoQuerySource := c.applyResponseLocked(frame)
	stopNarrow := c.takeNarrowStopLocked()
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	if stopNarrow {
		_ = c.stopNarrowLocked("手动关闭")
	}
	if autoQuerySource != 0 {
		_ = c.querySpecialPAStatusLocked(autoQuerySource, true)
	}
	c.commandMu.Unlock()
}

func (c *Controller) applyDeviceReplyLocked(frame protocol.Frame) {
	if frame.Address != 0 {
		c.logLocked("WARN", "忽略设备地址异常的应答\n    "+frame.Hex())
		return
	}
	if frame.Function == 0x0A {
		if frame.Ack == 0xFF || !c.lastHeartbeatSent.After(c.lastHeartbeatAck) {
			if c.state.Heartbeat.LogFrames {
				c.logLocked("WARN", "忽略回显或重复心跳\n    "+frame.Hex())
			}
			return
		}
		if !frame.IsHeartbeatReply() {
			message := "心跳应答格式错误"
			if frame.Ack != 0 {
				message = "心跳失败：" + frame.AckDescription()
			}
			c.state.Connection.DeviceStatus = "● 心跳异常"
			c.state.Heartbeat.Status = message
			c.logLocked("ERROR", message+"\n    "+frame.Hex())
			return
		}
		c.lastHeartbeatAck = time.Now()
		latency := float64(c.lastHeartbeatAck.Sub(c.lastHeartbeatSent)) / float64(time.Millisecond)
		c.state.Connection.DeviceStatus = "● 设备正常"
		c.state.Heartbeat.Status = fmt.Sprintf("心跳正常 · 往返约 %.1f ms", latency)
		if c.state.Heartbeat.LogFrames {
			c.logHeartbeatLocked("RX", fmt.Sprintf("心跳应答 · %.1fms\n    %s", latency, frame.Hex()))
		}
		return
	}

	conn := &c.state.Connection
	if !conn.VersionPending || (frame.Ack == 0 && len(frame.Params) == 0) {
		c.logLocked("WARN", "忽略回显或非本次版本应答\n    "+frame.Hex())
		return
	}
	conn.VersionPending = false
	version, err := frame.DeviceVersion()
	if err != nil {
		conn.VersionError = err.Error()
		c.state.LastResponseTone = "error"
		c.state.LastResponse = "设备版本查询失败：" + err.Error()
		c.logLocked("ERROR", c.state.LastResponse+"\n    "+frame.Hex())
		return
	}
	conn.DeviceVersion = version
	c.state.LastResponseTone = "success"
	c.state.LastResponse = "设备软件版本 V" + version
	c.logLocked("RX", c.state.LastResponse+"\n    "+frame.Hex())
}

// Only consume a reply when it matches an outstanding operation in this session.
func (c *Controller) applyResponseLocked(frame protocol.Frame) int {
	address := int(frame.Address)
	function := int(frame.Function)
	params := frame.Params
	if frame.Ack == 0xFF {
		return c.ignoredReplyLocked()
	}
	if function == 0x24 {
		if !c.applyATTReplyLocked(frame) {
			return c.ignoredReplyLocked()
		}
	} else if function == 0x21 {
		if !c.applyLegacyEnableResponseLocked(frame) {
			return c.ignoredReplyLocked()
		}
	} else if function == 0x28 && address != 5 && address != 6 {
		if !c.applyFrequencyReplyLocked(frame) {
			return c.ignoredReplyLocked()
		}
	} else if function == 0x13 && address >= 1 && address <= 4 {
		if frame.Ack == 0 && len(params) == 0 {
			return c.ignoredReplyLocked()
		}
		query, matched := c.takePendingPAQueryLocked(address)
		if !matched {
			return c.ignoredReplyLocked()
		}
		card := &c.state.Legacy[address-1]
		source := query.source
		status, err := protocol.ParsePAStatusPayload(params)
		if frame.Ack != 0 || err != nil {
			message := "状态查询失败：" + frame.AckDescription()
			if frame.Ack == 0 {
				message = "状态应答格式错误：" + err.Error()
			}
			card.Status, card.Tone = message, "error"
			c.failPowerQueryLocked(query, message)
			if source >= 5 {
				c.state.Special.PAStatus, c.state.Special.PATone = "功放"+message, "error"
			}
			c.state.LastResponseTone = "error"
			c.state.LastResponse = message
			return 0
		}
		c.acceptPowerStatusLocked(address, status)
		detail := formatPAStatus(status)
		card.Status, card.Tone = "功放状态："+detail, "success"
		if status.FaultFlags != 0 {
			card.Tone = "error"
		}
		if source >= 5 {
			c.state.Special.PAStatus = fmt.Sprintf("Signal%02d → 功放%d：%s", source, address, detail)
			c.state.Special.PATone = card.Tone
		}
	} else if function == 0x13 && (address == 5 || address == 6) {
		if frame.Ack == 0 && len(params) == 0 {
			return c.ignoredReplyLocked()
		}
		query, matched := c.takePendingPAQueryLocked(address)
		if !matched {
			return c.ignoredReplyLocked()
		}
		text := frame.AckDescription()
		if frame.Ack == 0 {
			text = "设备返回的功放地址异常"
		}
		c.failPowerQueryLocked(query, powerQueryFailure(address, text))
		c.state.Special.PAStatus = fmt.Sprintf("Signal%02d功放状态查询失败：%s", address, text)
		c.state.Special.PATone = "error"
		c.state.LastResponse, c.state.LastResponseTone = c.state.Special.PAStatus, "error"
	} else if function == 0x2C {
		if address != 0xFF || len(params) != 0 || len(c.lastNarrowCommand) == 0 {
			return c.ignoredReplyLocked()
		}
		c.finishNarrowLocked(frame)
	} else if (address == 5 || address == 6) && (function == 0x28 || function == 0x31 || function == 0x32 || function == 0x33) {
		if len(params) != 0 {
			return c.ignoredReplyLocked()
		}
		pending := c.takeSpecialStartLocked(address, function)
		if pending.source == 0 {
			return c.ignoredReplyLocked()
		}
		if frame.Ack == 0 {
			delete(c.specialProblems, address)
			c.state.Special.LastSource = address
			c.addActiveOutputLocked(address, pending.pa, pending.durationSeconds)
			c.startOutputTimerLocked(address, pending.durationSeconds)
			if _, stopping := c.pendingStops[address]; stopping {
				return 0
			}
			return address
		}
		if !c.specialProblems[address].unconfirmed {
			c.specialProblems[address] = specialProblem{message: fmt.Sprintf("Signal%02d 启动失败：%s", address, frame.AckDescription())}
		}
	} else if (address == 5 || address == 6) && function == 0x0D {
		if _, found := c.pendingStops[address]; !found || len(params) != 0 {
			return c.ignoredReplyLocked()
		}
		delete(c.pendingStops, address)
		if frame.Ack == 0 {
			delete(c.specialProblems, address)
			c.pendingSpecialStarts = slices.DeleteFunc(c.pendingSpecialStarts, func(p pendingSpecialStart) bool { return p.source == address })
			c.cancelOutputTimerForSourceLocked(address)
			c.removeActiveOutputLocked(address)
			c.recordStopLocked(fmt.Sprintf("Signal%02d", address))
			c.removePendingSpecialStatusLocked(address)
			if c.state.Special.LastSource == address {
				c.state.Special.LastSource = c.state.Special.ActiveSource
			}
			if len(c.state.Special.ActiveOutputs) == 0 {
				c.state.Special.Status = fmt.Sprintf("当前输出：Signal%02d 已关闭", address)
				c.state.Special.Tone = "neutral"
				c.state.Special.PAStatus = "功放状态：链路已关闭"
				c.state.Special.PATone = "neutral"
			}
		} else {
			c.specialProblems[address] = specialProblem{
				message:     fmt.Sprintf("Signal%02d 关闭失败：%s，状态未确认", address, frame.AckDescription()),
				unconfirmed: true,
			}
		}
	}
	return 0
}

func (c *Controller) takePendingLegacyEnableLocked(address int, statuses map[int]byte) (pendingLegacyEnable, bool) {
	for index, pending := range c.pendingLegacyEnables {
		if pending.address != address && !(pending.address == 0xFF && address >= 1 && address <= 4) {
			continue
		}
		matched := make([]protocol.LegacyEnableEntry, 0, len(pending.entries))
		remaining := make([]protocol.LegacyEnableEntry, 0, len(pending.entries))
		for _, entry := range pending.entries {
			_, reported := statuses[entry.Address]
			if len(statuses) == 0 {
				reported = address == 0xFF || entry.Address == address
			}
			if reported {
				matched = append(matched, entry)
			} else {
				remaining = append(remaining, entry)
			}
		}
		if len(matched) == 0 || len(statuses) > len(matched) {
			continue
		}
		if len(remaining) == 0 {
			c.pendingLegacyEnables = append(c.pendingLegacyEnables[:index], c.pendingLegacyEnables[index+1:]...)
		} else {
			c.pendingLegacyEnables[index].entries = remaining
		}
		pending.entries = matched
		return pending, true
	}
	return pendingLegacyEnable{}, false
}

func (c *Controller) ignoredReplyLocked() int {
	c.state.LastResponse = "已忽略回显或不匹配的应答"
	c.state.LastResponseTone = "neutral"
	return 0
}

func (c *Controller) applyFrequencyReplyLocked(frame protocol.Frame) bool {
	address := int(frame.Address)
	if p, ok := c.pendingFrequency[address]; ok && p.query {
		if frame.Ack == 0 && (len(frame.Params) == 0 || slices.Equal(frame.Params, []byte{0, frame.Address, 0, 0, 0, 0})) {
			return false
		}
		card := &c.state.Legacy[address-1]
		entry, err := frame.FrequencyRange()
		if frame.Ack == 0 && err != nil {
			return false
		}
		delete(c.pendingFrequency, address)
		if frame.Ack != 0 {
			card.Status, card.Tone = "频段查询失败："+frame.AckDescription(), "error"
			card.FrequencyResult = "error"
			return true
		}
		card.StartMHz, card.StopMHz = entry.StartMHz, entry.StopMHz
		card.FrequencyQueryRevision++
		card.Status = fmt.Sprintf("频段查询：%d～%dMHz，带宽%dMHz", entry.StartMHz, entry.StopMHz, entry.StopMHz-entry.StartMHz)
		card.FrequencyResult, card.Tone = "queried", "success"
		return true
	}
	results, err := frame.LegacyResults()
	if err != nil {
		return false
	}
	if len(results) == 0 && frame.Ack != 0 {
		for channel, pending := range c.pendingFrequency {
			if !pending.query && (address == pending.address || address == channel) {
				results[channel] = frame.Ack
			}
		}
	}
	for channel := range results {
		pending, ok := c.pendingFrequency[channel]
		if !ok || pending.query || (pending.address != address && channel != address) {
			return false
		}
	}
	for channel, status := range results {
		pending := c.pendingFrequency[channel]
		delete(c.pendingFrequency, channel)
		card := &c.state.Legacy[channel-1]
		card.Status = "频段设置：" + frame.LegacyStatusText(status)
		card.FrequencyResult, card.Tone = "error", "error"
		if status == 0 {
			card.StartMHz, card.StopMHz = pending.startMHz, pending.stopMHz
			card.FrequencyResult, card.Tone = "success", "success"
		} else {
			c.state.LastResponse, c.state.LastResponseTone = fmt.Sprintf("Signal%02d %s", channel, card.Status), "error"
		}
	}
	return len(results) > 0
}

func (c *Controller) applyLegacyEnableResponseLocked(frame protocol.Frame) bool {
	statuses, err := frame.LegacyResults()
	if err != nil {
		return false
	}
	pending, found := c.takePendingLegacyEnableLocked(int(frame.Address), statuses)
	if !found {
		return false
	}
	var timed []int
	stopAt := outputDeadline(pending.durationSeconds)
	for _, entry := range pending.entries {
		status := frame.Ack
		if len(statuses) > 0 {
			status = statuses[entry.Address]
		}
		card := &c.state.Legacy[entry.Address-1]
		if entry.Enabled && (card.Closing || card.EnableResult != "pending") {
			continue
		}
		card.Closing = false
		card.EnableConfirmed = status == 0
		if status == 0 {
			card.Enabled = entry.Enabled
			card.EnableResult, card.Tone = "success", "success"
			card.Status = "已开启"
			if !entry.Enabled {
				card.Status, card.Tone = "已关闭", "neutral"
				c.recordStopLocked(fmt.Sprintf("Signal%02d", entry.Address))
			}
			if entry.Enabled && pending.durationSeconds > 0 {
				timed = append(timed, entry.Address)
				card.AutoStopAt = stopAt
			}
		} else {
			action := "关闭"
			if entry.Enabled {
				action = "开启"
			}
			card.EnableError = action + " · " + frame.LegacyStatusText(status) + "，本机未定时"
			card.Status = card.EnableError
			card.EnableResult, card.Tone = "error", "error"
			c.state.LastResponse, c.state.LastResponseTone = fmt.Sprintf("Signal%02d %s", entry.Address, card.Status), "error"
		}
	}
	c.scheduleOutputTimerLocked(timed, pending.durationSeconds)
	return true
}

func formatPAStatus(status protocol.PowerAmplifierStatus) string {
	output := "关闭"
	if status.OutputEnabled {
		output = "开启"
	}
	electricalPowerW := float64(status.VoltageMV) * float64(status.CurrentMA) / 1_000_000
	return fmt.Sprintf(
		"输出=%s · 故障=%s · 温度=%d°C · 电压=%dmV · 电流=%dmA · 电功率=%.3fW · 射频功率=%.1fdBm",
		output,
		status.FaultText(),
		status.TemperatureC,
		status.VoltageMV,
		status.CurrentMA,
		electricalPowerW,
		status.PowerDBM,
	)
}
