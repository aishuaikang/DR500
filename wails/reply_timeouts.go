package main

import (
	"fmt"
	"slices"
	"time"
)

// One session clock owns reply expiry, even when automatic heartbeat is off.
func (c *Controller) checkReplyTimeouts(session *connectionSession, now time.Time) {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	c.mu.Lock()
	if c.active != session {
		c.mu.Unlock()
		return
	}
	expired := false
	report := func(message string) {
		expired = true
		c.logLocked("WARN", message)
		c.state.LastResponse, c.state.LastResponseTone = message, "error"
	}
	if len(c.lastNarrowCommand) > 0 && !now.Before(c.narrowDeadline) {
		for address := range c.lastNarrowCommand {
			state := &c.state.Narrow[address-1]
			state.Pending, state.Confirmed = false, false
			state.Status, state.Tone = "应答超时，状态未知，本机未定时", "error"
		}
		c.lastNarrowCommand = nil
		c.narrowDuration = 0
		report("窄带控制应答超时")
	}
	for i, deadline := range c.attDeadlines {
		if !deadline.IsZero() && !now.Before(deadline) {
			c.attDeadlines[i] = time.Time{}
			c.state.Attenuation[i] = AttenuationState{Phase: "error", Error: "应答超时，请重新读取"}
			report(fmt.Sprintf("Signal%02d 功放 ATT 应答超时", i+1))
		}
	}
	for address, p := range c.pendingFrequency {
		if now.Before(p.deadline) {
			continue
		}
		card := &c.state.Legacy[address-1]
		card.Status = "频段设置：应答超时"
		if p.query {
			card.Status = "频段查询：应答超时"
		}
		card.FrequencyResult, card.Tone = "error", "error"
		delete(c.pendingFrequency, address)
		report(fmt.Sprintf("Signal%02d %s", address, card.Status))
	}
	c.pendingLegacyEnables = slices.DeleteFunc(c.pendingLegacyEnables, func(p pendingLegacyEnable) bool {
		if now.Before(p.deadline) {
			return false
		}
		for _, entry := range p.entries {
			card := &c.state.Legacy[entry.Address-1]
			if entry.Enabled && (card.Closing || card.EnableResult != "pending") {
				continue
			}
			card.Closing = false
			card.EnableConfirmed = false
			card.EnableError = "开启应答超时，状态未知，本机未定时"
			if !entry.Enabled {
				card.EnableError = "关闭应答超时，状态未知，本机未定时"
			}
			card.Status, card.Tone, card.EnableResult = "链路控制："+card.EnableError, "error", "error"
			report(fmt.Sprintf("Signal%02d %s", entry.Address, card.Status))
		}
		return true
	})
	c.pendingSpecialStarts = slices.DeleteFunc(c.pendingSpecialStarts, func(p pendingSpecialStart) bool {
		if now.Before(p.deadline) {
			return false
		}
		message := fmt.Sprintf("Signal%02d 启动应答超时，状态未知", p.source)
		if _, stopping := c.pendingStops[p.source]; !stopping {
			c.specialProblems[p.source] = specialProblem{message: message, unconfirmed: true}
		}
		report(message)
		return true
	})
	for address, stop := range c.pendingStops {
		if now.Before(stop.deadline) {
			continue
		}
		delete(c.pendingStops, address)
		message := fmt.Sprintf("Signal%02d 关闭应答超时，状态未知", address)
		c.specialProblems[address] = specialProblem{message: message, unconfirmed: true}
		report(message)
	}
	c.pendingSpecialStatuses = slices.DeleteFunc(c.pendingSpecialStatuses, func(p pendingPAQuery) bool {
		if now.Before(p.deadline) {
			return false
		}
		message := fmt.Sprintf("Signal%02d 功放状态查询超时", p.source)
		c.failPowerQueryLocked(p, message)
		if p.source >= 5 {
			c.state.Special.PAStatus, c.state.Special.PATone = message, "error"
		} else {
			card := &c.state.Legacy[p.source-1]
			card.Status, card.Tone = message, "error"
		}
		report(message)
		return true
	})
	if !expired {
		c.mu.Unlock()
		return
	}
	stopNarrow := c.takeNarrowStopLocked()
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	if stopNarrow {
		_ = c.stopNarrowLocked("手动关闭")
	}
}
