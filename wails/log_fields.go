package main

import (
	"encoding/hex"
	"errors"
	"strings"

	"dr500/protocol"
)

// The append revision identifies a record even if timestamps repeat or the
// buffer rolls. Copy the entry and its decoding context under the same lock.
func (c *Controller) retainedLog(id uint64) (LogEntry, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	back := c.state.LogRevision - id
	if id == 0 || id > c.state.LogRevision || back >= uint64(len(c.state.Logs)) {
		return LogEntry{}, errors.New("这条记录已清空或已移出日志")
	}
	return c.state.Logs[len(c.state.Logs)-1-int(back)], nil
}

func (c *Controller) ExplainLogFrame(id uint64) ([]protocol.LogField, error) {
	entry, err := c.retainedLog(id)
	if err != nil {
		return nil, err
	}
	return explainLogEntry(entry)
}

func explainLogEntry(entry LogEntry) ([]protocol.LogField, error) {
	i := strings.LastIndexByte(entry.Message, '\n')
	line := entry.Message[i+1:]
	if i < 0 || strings.TrimLeft(line, " \t") == line {
		return nil, errors.New("这条记录没有报文")
	}
	raw, err := hex.DecodeString(strings.Join(strings.Fields(line), ""))
	if err != nil {
		return nil, errors.New("报文中有无效的十六进制字节")
	}
	frame, err := protocol.DecodeFrame(raw)
	if err != nil {
		return nil, err
	}
	return protocol.LogFields(frame, entry.Level == "TX", entry.frequencyQuery), nil
}
