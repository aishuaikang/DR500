package main

import (
	"errors"

	"dr500/protocol"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

// Revision orders selections, including a later click on an older log ID.
type LogDetail struct {
	Revision uint64              `json:"revision"`
	ID       uint64              `json:"id"`
	Entry    LogEntry            `json:"entry"`
	Fields   []protocol.LogField `json:"fields"`
	Error    string              `json:"error"`
}

func logDetailOptions(screen *application.Screen) application.WebviewWindowOptions {
	options := application.WebviewWindowOptions{
		Name: "log-detail", Title: "报文详情 · 信号控制系统", URL: "/log-detail.html",
		Width: 940, Height: 740, MinWidth: 640, MinHeight: 480,
		Frameless: true, Mac: glassWindowOptions(), Screen: screen,
	}
	if screen != nil {
		work := screen.WorkArea
		options.Width = min(options.Width, max(options.MinWidth, work.Width-48))
		options.Height = min(options.Height, max(options.MinHeight, work.Height-48))
	}
	return options
}

func (service *WindowService) OpenLogDetail(id uint64) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	source := service.logWindow
	if source == nil {
		return errors.New("无法找到日志所属窗口")
	}
	entry, err := service.controller.retainedLog(id)
	if err != nil {
		return err
	}
	detail := LogDetail{Revision: service.detail.Revision + 1, ID: id, Entry: entry}
	detail.Fields, err = explainLogEntry(entry)
	if err != nil {
		detail.Error = err.Error()
		detail.Fields = []protocol.LogField{}
	}
	service.detail = detail
	if window := service.detailWindow; window != nil {
		window.DispatchWailsEvent(&application.CustomEvent{Name: "dr500:log-detail", Data: detail})
		if window.IsMinimised() {
			window.UnMinimise()
		}
		window.Show()
		window.Focus()
		return nil
	}
	screen, _ := source.GetScreen()
	window := service.app.Window.NewWithOptions(logDetailOptions(screen))
	service.detailWindow = window
	window.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
		service.windowClosing(window)
	})
	window.Focus()
	return nil
}

// The initial page load may miss events. Keep the exact entry that was
// selected, even if the log buffer rolls before the page becomes ready.
func (service *WindowService) GetLogDetail() (LogDetail, error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.detailWindow == nil {
		return LogDetail{}, errors.New("尚未选择日志记录")
	}
	return service.detail, nil
}
