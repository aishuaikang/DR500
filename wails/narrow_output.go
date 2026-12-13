package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"dr500/protocol"
)

// SetOutputNarrowband applies the selection captured when Start was pressed.
// A channel which has never been requested needs no explicit off command.
func (c *Controller) SetOutputNarrowband(addresses []int, durationSeconds int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if err := validateOutputDuration(durationSeconds); err != nil {
		return c.reportError(err)
	}
	var selected [2]bool
	for _, address := range addresses {
		if address < 1 || address > len(selected) || selected[address-1] {
			return c.reportError(errors.New("窄带地址必须是1或2且不能重复"))
		}
		selected[address-1] = true
	}
	c.mu.RLock()
	var entries []NarrowInput
	for i, channel := range c.state.Narrow {
		if selected[i] || channel.Enabled {
			entries = append(entries, NarrowInput{Address: channel.Address, Enabled: selected[i]})
		}
	}
	c.mu.RUnlock()
	if len(entries) == 0 {
		return nil
	}
	if len(addresses) == 0 {
		durationSeconds = 0
	}
	return c.sendNarrowLocked(entries, durationSeconds, "启动输出，按勾选更新")
}

func (c *Controller) StopOutputNarrowband() error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	return c.stopNarrowLocked("手动关闭")
}

// A confirmed batch shares one controller-generated deadline. Check it under
// commandMu so an old failure cannot stop a later run or duplicate a timed stop.
func (c *Controller) RollbackStartupNarrowband(deadline string) (bool, error) {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	c.mu.RLock()
	var entries []NarrowInput
	if c.startingOutput && c.narrowTimer != nil && len(c.lastNarrowCommand) == 0 && deadline != "" {
		for _, channel := range c.state.Narrow {
			if channel.Enabled && channel.Confirmed && channel.AutoStopAt == deadline {
				entries = append(entries, NarrowInput{Address: channel.Address})
			}
		}
	}
	c.mu.RUnlock()
	if len(entries) == 0 {
		return false, nil
	}
	if err := c.sendNarrowLocked(entries, 0, "组合启动失败，自动关闭窄带"); err != nil {
		return false, err
	}
	return true, nil
}

func (c *Controller) stopNarrowLocked(reason string) error {
	c.mu.Lock()
	// The reply contains no channel IDs. Do not overwrite an in-flight request.
	if len(c.lastNarrowCommand) > 0 {
		for _, opening := range c.lastNarrowCommand {
			if opening {
				c.narrowStopRequested = true
				break
			}
		}
		if c.narrowStopRequested {
			for address := range c.lastNarrowCommand {
				c.state.Narrow[address-1].Status = "已请求关闭，等待上一条应答"
			}
		}
		snapshot := c.changedLocked()
		c.mu.Unlock()
		c.publish(snapshot)
		return nil
	}
	var entries []NarrowInput
	for _, channel := range c.state.Narrow {
		if channel.Enabled {
			entries = append(entries, NarrowInput{Address: channel.Address})
		}
	}
	c.mu.Unlock()
	if len(entries) == 0 {
		return nil
	}
	return c.sendNarrowLocked(entries, 0, reason)
}

func (c *Controller) takeNarrowStopLocked() bool {
	if !c.narrowStopRequested || len(c.lastNarrowCommand) != 0 {
		return false
	}
	c.narrowStopRequested = false
	return true
}

func (c *Controller) Narrowband(entries []NarrowInput) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	c.mu.RLock()
	timed := c.narrowTimer != nil
	c.mu.RUnlock()
	if timed {
		return c.reportError(errors.New("窄带正在定时，请通过操作台统一关闭或重新启动"))
	}
	return c.sendNarrowLocked(entries, 0, "手动控制")
}

func (c *Controller) sendNarrowLocked(entries []NarrowInput, durationSeconds int, reason string) error {
	c.mu.RLock()
	busy := len(c.lastNarrowCommand) != 0
	c.mu.RUnlock()
	if busy {
		return c.reportError(errors.New("窄带控制正在等待设备应答"))
	}
	values := make([]protocol.NarrowbandEntry, len(entries))
	parts := make([]string, len(entries))
	for index, entry := range entries {
		values[index] = protocol.NarrowbandEntry(entry)
		verb := "关"
		if entry.Enabled {
			verb = "开"
		}
		parts[index] = fmt.Sprintf("PA%d=%s", entry.Address, verb)
	}
	payload, err := protocol.NarrowbandPayload(values)
	if err != nil {
		return c.reportError(err)
	}
	description := reason + " · " + strings.Join(parts, "、")
	if durationSeconds > 0 {
		description += fmt.Sprintf(" 本机定时=%d秒", durationSeconds)
	}
	if err := c.sendCommand(0xFF, 0x2C, payload, description); err != nil {
		return err
	}
	c.mu.Lock()
	c.cancelNarrowTimerLocked()
	c.narrowDuration = durationSeconds
	c.lastNarrowCommand = make(map[int]bool, len(entries))
	c.narrowDeadline = time.Now().Add(replyTimeout)
	for _, entry := range entries {
		c.lastNarrowCommand[entry.Address] = entry.Enabled
		channel := &c.state.Narrow[entry.Address-1]
		channel.Pending, channel.Confirmed = true, false
		channel.AutoStopAt = ""
		channel.Status, channel.Tone = "等待关闭应答", "warning"
		if entry.Enabled {
			// Keep Stop available even if the controller never gets a reply.
			c.state.RecentStops = nil
			channel.Enabled = true
			channel.Status = "等待开启应答"
		}
	}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func (c *Controller) finishNarrowLocked(frame protocol.Frame) {
	seconds := c.narrowDuration
	if c.narrowStopRequested || frame.Ack != 0 {
		seconds = 0
	}
	deadline := outputDeadline(seconds)
	for i := range c.state.Narrow {
		channel := &c.state.Narrow[i]
		enabled, sent := c.lastNarrowCommand[channel.Address]
		if !sent {
			continue
		}
		channel.Pending = false
		channel.Confirmed = frame.Ack == 0
		if !channel.Confirmed {
			channel.Status, channel.Tone = frame.AckDescription()+"，状态未确认，本机未定时", "error"
			continue
		}
		channel.Enabled = enabled
		channel.Status, channel.Tone = "关闭", "neutral"
		if enabled {
			channel.Status, channel.Tone = "打开", "success"
			channel.AutoStopAt = deadline
		} else {
			c.recordStopLocked(fmt.Sprintf("PA%d", channel.Address))
		}
	}
	c.lastNarrowCommand = nil
	c.narrowDuration = 0
	if seconds == 0 {
		return
	}
	session := c.active
	var timer *time.Timer
	timer = time.AfterFunc(time.Duration(seconds)*time.Second, func() {
		c.commandMu.Lock()
		defer c.commandMu.Unlock()
		c.mu.Lock()
		if c.active != session || c.narrowTimer != timer {
			c.mu.Unlock()
			return
		}
		c.narrowTimer = nil
		c.mu.Unlock()
		_ = c.stopNarrowLocked("本机定时到期，关闭窄带")
	})
	c.narrowTimer = timer
}

func (c *Controller) cancelNarrowTimerLocked() {
	if c.narrowTimer != nil {
		c.narrowTimer.Stop()
		c.narrowTimer = nil
	}
}
