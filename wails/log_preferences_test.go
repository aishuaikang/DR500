package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLogPreferencesSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "DR500", "log-filters.json")
	reopen := func() *Controller {
		c := NewController()
		c.loadLogPreferences(path)
		return c
	}
	c := reopen()
	if s := c.GetState(); !s.HideHeartbeatLogs || !s.ShowLogFrames || len(s.LogLevels) != 0 || len(s.Logs) != 0 {
		t.Fatal("首次运行应默认显示报文和全部类型并隐藏心跳")
	}
	c.logLocked("INFO", "session only")
	if err := c.SetShowLogFrames(false); err != nil {
		t.Fatal(err)
	}
	for _, level := range []string{"TX", "RX"} {
		if err := c.ToggleLogLevel(level); err != nil {
			t.Fatal(err)
		}
	}
	c.ClearLog()
	c = reopen()
	if s := c.GetState(); !s.HideHeartbeatLogs || s.ShowLogFrames || !slices.Equal(s.LogLevels, []string{"TX", "RX"}) || len(s.Logs) != 0 {
		t.Fatalf("重启后未恢复日志显示设置：%+v", s)
	}
	if err := c.SetHideHeartbeatLogs(false); err != nil {
		t.Fatal(err)
	}
	if err := c.ToggleLogLevel("TX"); err != nil {
		t.Fatal(err)
	}
	c = reopen()
	if s := c.GetState(); s.HideHeartbeatLogs || s.ShowLogFrames || !slices.Equal(s.LogLevels, []string{"RX"}) {
		t.Fatal("取消勾选的设置未保存")
	}
	if err := c.SetShowLogFrames(true); err != nil {
		t.Fatal(err)
	}
	if err := c.ToggleLogLevel("ALL"); err != nil {
		t.Fatal(err)
	}
	if s := reopen().GetState(); s.HideHeartbeatLogs || !s.ShowLogFrames || len(s.LogLevels) != 0 {
		t.Fatal("全部类型或显示报文的选择未保存")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil || len(keys) != 3 ||
		keys["hideHeartbeatLogs"] == nil || keys["showLogFrames"] == nil || keys["logLevels"] == nil {
		t.Fatalf("配置应仅包含筛选偏好：%s", data)
	}
}

func TestLogPreferencesLegacyFrameVisibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log-filters.json")
	if err := os.WriteFile(path, []byte(`{"hideHeartbeatLogs":false,"logLevels":["RX"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := NewController()
	c.loadLogPreferences(path)
	if s := c.GetState(); !s.ShowLogFrames || s.HideHeartbeatLogs || !slices.Equal(s.LogLevels, []string{"RX"}) {
		t.Fatal("旧配置应保留原筛选设置并默认显示报文")
	}
	c.logLocked("RX", "版本查询\n    AA BB CC")
	before, text := c.GetState(), c.logText()
	var published Snapshot
	c.setEmitter(func(s Snapshot) { published = s })
	if err := c.SetShowLogFrames(false); err != nil {
		t.Fatal(err)
	}
	if published.Revision <= before.Revision || published.ShowLogFrames || published.HideHeartbeatLogs ||
		!slices.Equal(published.LogLevels, before.LogLevels) || published.Heartbeat != before.Heartbeat ||
		published.LogRevision != before.LogRevision || !slices.Equal(published.Logs, before.Logs) || c.logText() != text {
		t.Fatal("切换报文显示只应更新显示偏好并发布新快照")
	}
}

func TestLogPreferencesRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log-filters.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := NewController()
	c.loadLogPreferences(path)
	if s := c.GetState(); !s.HideHeartbeatLogs || !s.ShowLogFrames || len(s.LogLevels) != 0 || len(s.Logs) != 1 {
		t.Fatal("损坏的配置未回退到默认值")
	}
	if err := c.ToggleLogLevel("WARN"); err != nil {
		t.Fatal(err)
	}
	next := NewController()
	next.loadLogPreferences(path)
	if !slices.Equal(next.GetState().LogLevels, []string{"WARN"}) {
		t.Fatal("未恢复配置文件")
	}
	if err := next.ToggleLogLevel("unknown"); err == nil {
		t.Fatal("应拒绝未知类型")
	}
	next.logPrefsPath = filepath.Join(path, "invalid-directory.json")
	if err := next.SetHideHeartbeatLogs(false); err == nil || !next.GetState().HideHeartbeatLogs {
		t.Fatal("保存失败时应返回错误并保留上次选择")
	}
	before := next.GetState()
	if err := next.SetShowLogFrames(false); err == nil {
		t.Fatal("报文显示偏好保存失败时应返回错误")
	}
	if s := next.GetState(); !s.ShowLogFrames || s.Revision != before.Revision {
		t.Fatal("保存失败时不应改变报文显示偏好或快照版本")
	}
}
