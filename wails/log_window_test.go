package main

import (
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type testDockedLog struct {
	application.Window
	visible, minimised bool
	rect               application.Rect
	actions            []string
}

func (w *testDockedLog) IsVisible() bool          { return w.visible }
func (w *testDockedLog) IsMinimised() bool        { return w.minimised }
func (w *testDockedLog) Bounds() application.Rect { return w.rect }
func (w *testDockedLog) UnMinimise() {
	w.actions = append(w.actions, "restore")
	w.minimised = false
	w.visible = true
}
func (w *testDockedLog) SetBounds(rect application.Rect) {
	w.actions = append(w.actions, "position")
	w.rect = rect
}
func (w *testDockedLog) Show() application.Window {
	w.actions = append(w.actions, "show")
	w.visible = true
	return w
}

func TestShowDockedLogAfterMinimise(t *testing.T) {
	target := application.Rect{X: 1166, Width: logWidth, Height: 840}
	for _, tc := range []struct {
		name               string
		visible, minimised bool
		want               string
	}{
		{"visible but minimised", true, true, "restore position"},
		{"hidden and minimised", false, true, "restore position show"},
		{"hidden only", false, false, "position show"},
		{"visible and restored", true, false, "position"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := &testDockedLog{visible: tc.visible, minimised: tc.minimised}
			restored := showDockedLog(window, target)
			if restored != (!tc.visible || tc.minimised) || window.minimised || !window.visible || window.rect != target {
				t.Fatalf("unexpected restored state: %+v", window)
			}
			if got := strings.Join(window.actions, " "); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			window.actions = nil
			if showDockedLog(window, target) || len(window.actions) != 0 {
				t.Fatal("duplicate restore event changed a visible, positioned log")
			}
		})
	}
}

func TestDockLogLayout(t *testing.T) {
	for _, tc := range []struct {
		name        string
		work, owner application.Rect
		minWidth    int
	}{
		{"normal", application.Rect{Width: 1920, Height: 1040}, application.Rect{X: 140, Y: 50, Width: 1160, Height: 840}, 940},
		{"right edge", application.Rect{Width: 1920, Height: 1040}, application.Rect{X: 760, Y: 25, Width: 1160, Height: 840}, 940},
		{"secondary screen", application.Rect{X: -1600, Y: -100, Width: 1600, Height: 860}, application.Rect{X: -1500, Y: -75, Width: 1160, Height: 800}, 940},
		{"narrow screen", application.Rect{Width: 1280, Height: 720}, application.Rect{X: 60, Width: 1160, Height: 700}, 940},
		{"operation maximised", application.Rect{Width: 1920, Height: 1080}, application.Rect{Width: 1920, Height: 1080}, operationMinWidth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner := makeLogSpace(tc.owner, tc.work, tc.minWidth)
			side := logBounds(owner, tc.work)
			if owner.X < tc.work.X || owner.Width < tc.minWidth || side.X+side.Width > tc.work.X+tc.work.Width ||
				side.X != owner.X+owner.Width+logGap || side.Y != tc.owner.Y || side.Height != tc.owner.Height ||
				side.Width < logMinWidth || side.Width > logWidth {
				t.Fatalf("主窗口 %+v 和日志窗口 %+v 未正确并排", owner, side)
			}
			if tc.name == "normal" && owner != tc.owner {
				t.Fatal("可用空间足够时不应移动主窗口")
			}
		})
	}
}

func TestLogFollowsOwnerAcrossScreenEdge(t *testing.T) {
	work := application.Rect{Width: 1920, Height: 1080}
	owner := application.Rect{X: 680, Y: 15, Width: 1160, Height: 840}
	side := logBounds(owner, work)
	if side.X != owner.X+owner.Width+logGap || side.Y != owner.Y || side.Height != owner.Height {
		t.Fatal("日志窗口未跟随主窗口")
	}
}

func TestLogFilterPreservesHistoryAndHeartbeatSettings(t *testing.T) {
	c := NewController()
	c.logHeartbeatLocked("TX", "发送心跳")
	c.logHeartbeatLocked("RX", "心跳应答")
	c.logLocked("WARN", "心跳应答超时")
	c.logLocked("ERROR", "心跳应答格式错误")
	initial := c.GetState()
	text := c.logText()
	if !initial.HideHeartbeatLogs || !strings.Contains(text, "发送心跳") {
		t.Fatal("隐藏心跳不应丢弃日志")
	}
	for i, entry := range initial.Logs {
		if entry.Heartbeat != (i < 2) {
			t.Fatalf("常规心跳标记错误：%+v", entry)
		}
	}
	for _, hide := range []bool{false, true} {
		c.SetHideHeartbeatLogs(hide)
		state := c.GetState()
		if state.HideHeartbeatLogs != hide || state.Revision <= initial.Revision || state.Heartbeat != initial.Heartbeat ||
			state.LogRevision != initial.LogRevision || c.logText() != text {
			t.Fatal("切换心跳可见性改变了记录内容或设备设置")
		}
	}
}
