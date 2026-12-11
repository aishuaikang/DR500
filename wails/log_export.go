package main

import (
	"fmt"
	"os"
)

func (c *Controller) SaveLog() (string, error) {
	if c.savePath == nil {
		return "", c.reportError(fmt.Errorf("保存对话框不可用"))
	}
	path, err := c.savePath()
	if err != nil {
		return "", c.reportError(fmt.Errorf("保存通信日志失败：%w", err))
	}
	if path == "" {
		return "", nil
	}
	if err := os.WriteFile(path, []byte(c.logText()), 0o600); err != nil {
		return "", c.reportError(fmt.Errorf("保存通信日志失败：%w", err))
	}
	c.mu.Lock()
	c.state.StatusMessage = "日志已保存：" + path
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return path, nil
}
