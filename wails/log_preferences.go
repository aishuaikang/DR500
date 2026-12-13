package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

var logLevels = []string{"TX", "RX", "INFO", "WARN", "ERROR"}

type logPreferences struct {
	HideHeartbeat bool     `json:"hideHeartbeatLogs"`
	ShowLogFrames bool     `json:"showLogFrames"`
	Levels        []string `json:"logLevels"`
}

// Called before the first window can request a snapshot.
func (c *Controller) loadLogPreferences(path string) {
	c.logPrefsPath = path
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	// Missing fields in older files keep the controller's defaults.
	prefs := logPreferences{HideHeartbeat: c.state.HideHeartbeatLogs, ShowLogFrames: c.state.ShowLogFrames}
	if err != nil || json.Unmarshal(data, &prefs) != nil {
		c.logLocked("WARN", "无法读取日志筛选设置，已使用默认值")
		return
	}
	c.state.HideHeartbeatLogs = prefs.HideHeartbeat
	c.state.ShowLogFrames = prefs.ShowLogFrames
	c.state.LogLevels = nil
	for _, level := range logLevels {
		if slices.Contains(prefs.Levels, level) {
			c.state.LogLevels = append(c.state.LogLevels, level)
		}
	}
	if len(c.state.LogLevels) == len(logLevels) {
		c.state.LogLevels = nil
	}
}

func saveLogPreferences(path string, prefs logPreferences) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".log-filters-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(prefs)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// Serialize both windows' edits without holding the controller lock during disk I/O.
func (c *Controller) changeLogPreferences(update func(*logPreferences)) error {
	c.logPrefsMu.Lock()
	defer c.logPrefsMu.Unlock()
	c.mu.RLock()
	prefs := logPreferences{
		HideHeartbeat: c.state.HideHeartbeatLogs,
		ShowLogFrames: c.state.ShowLogFrames,
		Levels:        slices.Clone(c.state.LogLevels),
	}
	c.mu.RUnlock()
	update(&prefs)
	if c.logPrefsPath != "" {
		if err := saveLogPreferences(c.logPrefsPath, prefs); err != nil {
			return fmt.Errorf("无法保存日志筛选设置：%w", err)
		}
	}
	c.mu.Lock()
	c.state.HideHeartbeatLogs = prefs.HideHeartbeat
	c.state.ShowLogFrames = prefs.ShowLogFrames
	c.state.LogLevels = prefs.Levels
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func (c *Controller) ToggleLogLevel(level string) error {
	if level != "ALL" && !slices.Contains(logLevels, level) {
		return fmt.Errorf("未知的日志类型 %q", level)
	}
	return c.changeLogPreferences(func(prefs *logPreferences) {
		if level == "ALL" {
			prefs.Levels = nil
		} else if i := slices.Index(prefs.Levels, level); i >= 0 {
			prefs.Levels = slices.Delete(prefs.Levels, i, i+1)
		} else {
			prefs.Levels = append(prefs.Levels, level)
			if len(prefs.Levels) == len(logLevels) {
				prefs.Levels = nil
			}
		}
	})
}

func (c *Controller) SetHideHeartbeatLogs(hidden bool) error {
	return c.changeLogPreferences(func(prefs *logPreferences) {
		prefs.HideHeartbeat = hidden
	})
}

func (c *Controller) SetShowLogFrames(show bool) error {
	return c.changeLogPreferences(func(prefs *logPreferences) {
		prefs.ShowLogFrames = show
	})
}
