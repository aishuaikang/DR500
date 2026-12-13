package main

import (
	"errors"
	"fmt"
	"slices"
)

const exitBlockedMessage = "请先关闭当前输出，待设备确认后再退出"

// A command can be in flight even before an output is confirmed. These are
// also the only channels that may need an explicit stop after reconnecting.
type outputTargets struct {
	legacy  [4]bool
	narrow  [2]bool
	special [2]bool
}

func (c *Controller) outputTargetsLocked() outputTargets {
	var targets outputTargets
	for i, card := range c.state.Legacy {
		targets.legacy[i] = card.Enabled || card.Closing || card.EnableResult == "pending"
	}
	for i, channel := range c.state.Narrow {
		targets.narrow[i] = channel.Enabled || channel.Pending
	}
	for i, source := range []int{5, 6} {
		_, stopping := c.pendingStops[source]
		targets.special[i] = stopping || c.specialProblems[source].unconfirmed ||
			slices.ContainsFunc(c.pendingSpecialStarts, func(p pendingSpecialStart) bool { return p.source == source }) ||
			slices.ContainsFunc(c.state.Special.ActiveOutputs, func(o SpecialOutputState) bool { return o.Source == source })
	}
	return targets
}

func (c *Controller) hasOutputLocked() bool {
	return c.startingOutput || c.outputTargetsLocked() != (outputTargets{})
}

// The operation console spans multiple calls, including the frequency ACK
// and settling delay. Reserve this interval before the first device command.
func (c *Controller) BeginOutputStartup() error {
	c.mu.Lock()
	switch {
	case c.exiting:
		c.mu.Unlock()
		return errors.New("程序正在退出")
	case c.state.Connection.Phase != "connected":
		c.mu.Unlock()
		return errors.New("请先连接设备")
	case c.hasOutputLocked():
		c.mu.Unlock()
		return errors.New("请先关闭当前输出，待设备确认后再启动")
	}
	c.startingOutput = true
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func (c *Controller) EndOutputStartup() {
	c.mu.Lock()
	if !c.startingOutput {
		c.mu.Unlock()
		return
	}
	c.startingOutput = false
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

// A close hook may run on the UI thread. Never wait on a command that could
// be publishing a Wails event, or approve exit between its write and commit.
func (c *Controller) approveExit() bool {
	if !c.commandMu.TryLock() {
		c.mu.RLock()
		defer c.mu.RUnlock()
		return c.exiting
	}
	defer c.commandMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasOutputLocked() {
		return false
	}
	c.exiting = true
	return true
}

// Called only on automatic reconnect to the same endpoint. A lost TCP session
// cannot confirm a stop. Keep targets for a user-initiated stop, never replay a start.
func (c *Controller) markInterruptedOutputsLocked(targets outputTargets) {
	const message = "连接中断，状态未确认，请重新关闭输出"
	for i, active := range targets.legacy {
		if active {
			card := &c.state.Legacy[i]
			card.Enabled, card.EnableResult, card.EnableError = true, "error", message
			card.Status, card.Tone = message, "error"
		}
	}
	for i, active := range targets.narrow {
		if active {
			channel := &c.state.Narrow[i]
			channel.Enabled, channel.Status, channel.Tone = true, message, "error"
		}
	}
	for i, active := range targets.special {
		if active {
			source := 5 + i
			c.specialProblems[source] = specialProblem{message: fmt.Sprintf("Signal%02d %s", source, message), unconfirmed: true}
		}
	}
}
