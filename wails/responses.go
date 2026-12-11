package main

import (
	"fmt"
	"time"

	"dr500/protocol"
)

func (c *Controller) onFrame(session *connectionSession, frame protocol.Frame) {
	c.commandMu.Lock()
	c.mu.Lock()
	if c.active != session {
		c.mu.Unlock()
		c.commandMu.Unlock()
		return
	}
	if frame.Address == 0 && frame.Function == 0x0A {
		c.lastHeartbeatAck = time.Now()
		latency := max(0, float64(c.lastHeartbeatAck.Sub(c.lastHeartbeatSent))/float64(time.Millisecond))
		c.state.Connection.DeviceStatus = "● 设备正常"
		c.state.Heartbeat.Status = fmt.Sprintf("心跳正常 · 往返约 %.1f ms", latency)
		if c.state.Heartbeat.LogFrames {
			c.logLocked("RX", fmt.Sprintf("心跳应答 · %.1fms\n    %s", latency, frame.Hex()))
		}
		snapshot := c.changedLocked()
		c.mu.Unlock()
		c.commandMu.Unlock()
		c.publish(snapshot)
		return
	}

	ackText := protocol.AckText[frame.Ack]
	if ackText == "" {
		ackText = fmt.Sprintf("0x%02X", frame.Ack)
	}
	functionText := protocol.FunctionText[frame.Function]
	if functionText == "" {
		functionText = "设备应答"
	}
	if frame.Function == 0x28 {
		if frame.Address == 5 || frame.Address == 6 {
			functionText = "常规多频"
		} else {
			functionText = "频段设置"
		}
	}
	deviceName := fmt.Sprintf("Signal%02d", frame.Address)
	if frame.Address == 0xFF {
		deviceName = "全部通道"
	} else if frame.Address == 0 {
		deviceName = "设备"
	}
	result := ackText
	if protocol.AckText[frame.Ack] == "" {
		result = "状态未知"
	}
	c.state.LastResponse = fmt.Sprintf("%s · %s · %s · %s",
		time.Now().Format("15:04:05"), deviceName, functionText, result)
	level := "RX"
	if frame.Ack != 0 {
		level = "ERROR"
	}
	c.logLocked(level, fmt.Sprintf("ADDR=0x%02X %s ACK=0x%02X %s\n    %s",
		frame.Address, functionText, frame.Ack, ackText, frame.Hex()))
	autoQuerySource := c.applyResponseLocked(frame)
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	if autoQuerySource != 0 {
		_ = c.querySpecialPAStatusLocked(autoQuerySource, true)
	}
	c.commandMu.Unlock()
}

// applyResponseLocked follows the same response order as the PyQt controller.
// The caller holds c.mu. A nonzero return requests an automatic PA query.
func (c *Controller) applyResponseLocked(frame protocol.Frame) int {
	address := int(frame.Address)
	function := int(frame.Function)
	params := frame.Params
	if function == 0x28 && address >= 1 && address <= 4 && frame.Ack == 0 &&
		len(params) == 6 && params[0] == 0 && params[1] >= 1 && params[1] <= 4 {
		cardAddress := int(params[1])
		startMHz := int(params[2])<<8 | int(params[3])
		stopMHz := int(params[4])<<8 | int(params[5])
		card := &c.state.Legacy[cardAddress-1]
		band := protocol.LegacyBands[cardAddress]
		if band.LowMHz <= startMHz && startMHz <= stopMHz && stopMHz <= band.HighMHz {
			card.StartMHz = startMHz
			card.StopMHz = stopMHz
			card.FrequencyQueryRevision++
			card.Status = fmt.Sprintf("频段查询：%d～%dMHz，带宽%dMHz", startMHz, stopMHz, stopMHz-startMHz)
			card.Tone = "success"
		} else {
			card.Status = fmt.Sprintf("频段应答超出范围：%d～%dMHz", startMHz, stopMHz)
			card.Tone = "error"
		}
	} else if (function == 0x21 || function == 0x28) && address != 5 && address != 6 && len(params) >= 3 && params[0] == 0 {
		for offset := 1; offset+1 < len(params); offset += 2 {
			cardAddress := int(params[offset])
			if cardAddress < 1 || cardAddress > 4 {
				continue
			}
			status := params[offset+1]
			statusText := protocol.AckText[status]
			if statusText == "" {
				statusText = fmt.Sprintf("状态0x%02X", status)
			}
			action := "链路控制"
			if function == 0x28 {
				action = "频段设置"
			}
			card := &c.state.Legacy[cardAddress-1]
			card.Status = fmt.Sprintf("%s：%s", action, statusText)
			card.Tone = "error"
			if status == 0 {
				card.Tone = "success"
			}
		}
	} else if function == 0x13 && address >= 1 && address <= 4 {
		card := &c.state.Legacy[address-1]
		if frame.Ack != 0 {
			card.Status = "状态查询失败：" + frame.AckDescription()
			card.Tone = "error"
			if c.pendingSpecialStatus != 0 {
				c.state.Special.PAStatus = "功放状态查询失败：" + frame.AckDescription()
				c.state.Special.PATone = "error"
				c.pendingSpecialStatus = 0
			}
			return 0
		}
		status, err := protocol.ParsePAStatusPayload(params)
		if err != nil {
			card.Status = "状态应答格式错误：" + err.Error()
			card.Tone = "error"
			if c.pendingSpecialStatus != 0 {
				c.state.Special.PAStatus = "功放状态应答格式错误：" + err.Error()
				c.state.Special.PATone = "error"
				c.pendingSpecialStatus = 0
			}
			return 0
		}
		detail := formatPAStatus(status)
		card.Status = "功放状态：" + detail
		card.Tone = "success"
		if c.pendingSpecialStatus != 0 {
			source := c.pendingSpecialStatus
			c.state.Special.PAStatus = fmt.Sprintf("Signal%02d → 功放%d：%s", source, address, detail)
			c.state.Special.PATone = "success"
			if c.state.Special.ActiveSource == source {
				c.state.Special.ActivePA = address
			}
			c.pendingSpecialStatus = 0
		}
	} else if function == 0x13 && (address == 5 || address == 6) {
		text := frame.AckDescription()
		if frame.Ack == 0 {
			text = "固件返回了逻辑地址，应返回物理功放地址0x01～0x04"
		}
		c.state.Special.PAStatus = fmt.Sprintf("Signal%02d功放状态查询失败：%s", address, text)
		c.state.Special.PATone = "error"
		if c.pendingSpecialStatus == address {
			c.pendingSpecialStatus = 0
		}
	} else if function == 0x2C {
		for channel, enabled := range c.lastNarrowCommand {
			state := &c.state.Narrow[channel-1]
			if frame.Ack != 0 {
				state.Status = frame.AckDescription()
				state.Tone = "error"
			} else if enabled {
				state.Status = "打开"
				state.Tone = "success"
			} else {
				state.Status = "关闭"
				state.Tone = "neutral"
			}
		}
	} else if (address == 5 || address == 6) && (function == 0x28 || function == 0x31 || function == 0x32 || function == 0x33) {
		pending := c.takeSpecialStartLocked(address, function)
		if frame.Ack == 0 {
			c.state.Special.Status = fmt.Sprintf("当前输出：Signal%02d 已启动 · %s", address, protocol.FunctionText[frame.Function])
			if pending.durationSeconds > 0 {
				c.state.Special.Status += fmt.Sprintf(" · %d秒", pending.durationSeconds)
			}
			c.state.Special.Tone = "success"
			c.state.Special.LastSource = address
			c.state.Special.ActiveSource = address
			c.state.Special.ActivePA = pending.pa
			c.startOutputTimerLocked(address, pending.durationSeconds)
			return address
		}
		c.state.Special.Status = "启动失败：" + frame.AckDescription()
		c.state.Special.Tone = "error"
	} else if (address == 5 || address == 6) && function == 0x0D {
		if frame.Ack == 0 {
			if c.state.Special.ActiveSource == address {
				c.cancelOutputTimerLocked()
			}
			c.state.Special.Status = fmt.Sprintf("当前输出：Signal%02d 已关闭", address)
			c.state.Special.Tone = "neutral"
			if c.state.Special.LastSource == address {
				c.state.Special.LastSource = 0
			}
			if c.state.Special.ActiveSource == address {
				c.state.Special.ActiveSource = 0
				c.state.Special.ActivePA = 0
			}
			if c.pendingSpecialStatus == address {
				c.pendingSpecialStatus = 0
			}
			c.state.Special.PAStatus = "功放状态：链路已关闭"
			c.state.Special.PATone = "neutral"
		} else {
			c.state.Special.Status = fmt.Sprintf("关闭Signal%02d失败：%s，链路仍保持占用", address, frame.AckDescription())
			c.state.Special.Tone = "error"
		}
	}
	return 0
}

func formatPAStatus(status protocol.PowerAmplifierStatus) string {
	output := "关闭"
	if status.OutputEnabled {
		output = "开启"
	}
	return fmt.Sprintf("输出=%s · 故障=%s · 温度=%d°C · 电压=%dmV · 电流=%dmA · 功率=%.1fdBm",
		output, status.FaultText(), status.TemperatureC, status.VoltageMV, status.CurrentMA, status.PowerDBM)
}
