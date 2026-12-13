package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"dr500/protocol"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type detailWindowStub struct {
	application.Window
	minimised              bool
	shown, focused, closed int
	updates                []*application.CustomEvent
}

func (w *detailWindowStub) IsMinimised() bool        { return w.minimised }
func (w *detailWindowStub) UnMinimise()              { w.minimised = false }
func (w *detailWindowStub) Show() application.Window { w.shown++; return w }
func (w *detailWindowStub) Focus()                   { w.focused++ }
func (w *detailWindowStub) Close()                   { w.closed++ }
func (w *detailWindowStub) DispatchWailsEvent(event *application.CustomEvent) {
	w.updates = append(w.updates, event)
}

func TestLogDetailSelection(t *testing.T) {
	c := NewController()
	c.logLocked("WARN", "异常\n    7E 15")
	c.logHeartbeatLocked("TX", "测试记录\n    "+protocol.Hex(protocol.HeartbeatFrame()))
	before := c.GetState()
	window := &detailWindowStub{minimised: true}
	log := &detailWindowStub{}
	s := &WindowService{controller: c}
	if err := s.OpenLogDetail(2); err == nil {
		t.Fatal("未打开通信日志时不能单独创建报文详情")
	}
	s.logWindow, s.detailWindow = log, window
	if err := s.OpenLogDetail(2); err != nil {
		t.Fatal(err)
	}
	current, err := s.GetLogDetail()
	want, _ := c.ExplainLogFrame(2)
	if err != nil || current.ID != 2 || current.Revision != 1 || current.Entry != before.Logs[1] ||
		current.Error != "" || !slices.Equal(current.Fields, want) || len(want) == 0 {
		t.Fatalf("选中的详情与行内解析不一致：%+v，%v", current, err)
	}
	if window.minimised || window.shown != 1 || window.focused != 1 || s.window("log-detail") != window ||
		len(window.updates) != 1 || window.updates[0].Name != "dr500:log-detail" || !reflect.DeepEqual(window.updates[0].Data, current) {
		t.Fatal("复用的详情窗口未恢复、聚焦或收到对应快照")
	}
	if err := s.OpenLogDetail(1); err != nil {
		t.Fatal(err)
	}
	damaged, err := s.GetLogDetail()
	if err != nil || damaged.Entry != before.Logs[0] || damaged.Revision != 2 || damaged.ID != 1 ||
		!strings.Contains(damaged.Error, "长度不足") || damaged.Fields == nil || len(damaged.Fields) != 0 {
		t.Fatalf("切回较早的异常记录应保留原文及错误：%+v，%v", damaged, err)
	}
	if !reflect.DeepEqual(c.GetState(), before) {
		t.Fatal("查看详情改变了控制器状态")
	}
	c.ClearLog()
	if err := s.OpenLogDetail(2); err == nil || !strings.Contains(err.Error(), "已清空或已移出") {
		t.Fatalf("已清空的记录应拒绝打开：%v", err)
	}
	s.windowClosing(&detailWindowStub{})
	if got, err := s.GetLogDetail(); err != nil || !reflect.DeepEqual(got, damaged) || len(window.updates) != 2 || window.closed != 0 {
		t.Fatal("失败的选择或旧来源关闭不应覆盖已打开的详情")
	}
	s.windowClosing(log)
	if _, err := s.GetLogDetail(); err == nil || window.closed != 1 || s.window("log-detail") != nil {
		t.Fatal("关闭当前来源后应关闭详情并清除快照")
	}
}

func TestLogDetailWindowLifecycle(t *testing.T) {
	parent, log, detail := &detailWindowStub{}, &detailWindowStub{}, &detailWindowStub{}
	s := &WindowService{logOwner: parent, logWindow: log, detailWindow: detail}
	s.windowClosing(detail)
	if log.closed != 0 || parent.closed != 0 || detail.closed != 0 || s.detailWindow != nil {
		t.Fatal("单独关闭详情不应影响其他窗口或重复关闭")
	}
	reopened := &detailWindowStub{}
	s.detailWindow = reopened
	s.windowClosing(detail)
	if s.detailWindow != reopened {
		t.Fatal("旧窗口的迟到关闭事件不应清除新窗口")
	}
	s.windowClosing(parent)
	s.windowClosing(log)
	if log.closed != 1 || reopened.closed != 1 || s.detailWindow != nil || s.logWindow != nil {
		t.Fatal("关闭主窗口应一并关闭附属日志和详情，且只关闭一次")
	}
}

func TestLogDetailOptions(t *testing.T) {
	defaults := logDetailOptions(nil)
	if defaults.Name != "log-detail" || defaults.URL != "/log-detail.html" || !defaults.Frameless ||
		defaults.DisableResize || defaults.Width != 940 || defaults.Height != 740 {
		t.Fatalf("详情窗口默认设置错误：%+v", defaults)
	}
	screen := &application.Screen{WorkArea: application.Rect{X: -800, Width: 800, Height: 600}}
	small := logDetailOptions(screen)
	if small.Screen != screen || small.Width > 800 || small.Height > 600 || small.Width < 640 || small.Height < 480 {
		t.Fatalf("详情窗口超出来源屏幕工作区：%+v", small)
	}
}
