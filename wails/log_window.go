package main

import (
	"errors"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

const (
	logWidth    = 436
	logMinWidth = 320
	logGap      = 6
)

type logLayout struct {
	original, adjusted application.Rect
	maximised          bool
}

func logBounds(owner, work application.Rect) application.Rect {
	r := application.Rect{X: owner.X + owner.Width + logGap, Y: owner.Y, Width: logWidth, Height: owner.Height}
	if work.Width > 0 {
		right := work.X + work.Width
		r.Width = min(logWidth, max(logMinWidth, right-r.X))
		// Once the pair is open, keep the same gap even while crossing a display edge.
	}
	return r
}

func windowWorkArea(owner application.Window) application.Rect {
	screen, err := owner.GetScreen()
	if err != nil || screen == nil {
		return application.Rect{}
	}
	work := screen.WorkArea
	// Wails 3.0 on macOS returns physical pixels from GetScreen, while
	// Bounds and SetBounds use points, including the display origin.
	if runtime.GOOS == "darwin" && screen.ScaleFactor > 1 && work == screen.PhysicalWorkArea {
		points := func(px int) int { return int(float64(px) / float64(screen.ScaleFactor)) }
		work.X, work.Y = points(work.X), points(work.Y)
		work.Width, work.Height = points(work.Width), points(work.Height)
	}
	return work
}

// Reserve the right edge when opening the log or maximising the pair.
func makeLogSpace(owner, work application.Rect, minWidth int) application.Rect {
	if work.Width <= 0 {
		return owner
	}
	width := min(logWidth, max(logMinWidth, work.Width-minWidth-logGap))
	owner.Width = min(owner.Width, max(minWidth, work.Width-width-logGap))
	owner.X = max(work.X, min(owner.X, work.X+work.Width-owner.Width-logGap-width))
	return owner
}

func (service *WindowService) fitLogOwner(owner application.Window, work application.Rect) {
	if work.Width <= 0 || owner.IsFullscreen() {
		return
	}
	maximised := owner.IsMaximised()
	if maximised {
		owner.UnMaximise()
	}
	original := owner.Bounds()
	if maximised && !service.macNormalBounds.IsEmpty() {
		// UnMaximise returns before the macOS animation has restored the frame.
		original = service.macNormalBounds
		service.macZoomPending = true
		// A title-bar double-click zooms the owner directly, even when
		// the pair already fills the work area.
		if service.logLayout != nil && service.logLayout.maximised {
			service.unmaximiseLogOwner(owner)
			return
		}
	}
	target := original
	if maximised {
		target = work
	}
	adjusted := makeLogSpace(target, work, operationMinWidth)
	if adjusted != original || maximised {
		owner.SetBounds(adjusted)
		service.logLayout = &logLayout{original: original, adjusted: owner.Bounds(), maximised: maximised}
	}
}

func (service *WindowService) unmaximiseLogOwner(owner application.Window) {
	layout := service.logLayout
	adjusted := layout.original
	if runtime.GOOS == "darwin" {
		// The pre-zoom frame may have been flush against the right edge.
		adjusted = makeLogSpace(adjusted, windowWorkArea(owner), operationMinWidth)
	}
	owner.SetBounds(adjusted)
	if adjusted == layout.original {
		service.logLayout = nil
	} else {
		layout.adjusted = owner.Bounds()
		layout.maximised = false
	}
}

func (service *WindowService) restoreLogOwner() {
	owner, layout := service.logOwner, service.logLayout
	service.logLayout = nil
	if owner == nil || layout == nil || owner.IsMinimised() || owner.Bounds() != layout.adjusted {
		return
	}
	owner.SetBounds(layout.original)
	if layout.maximised {
		owner.Maximise()
	}
}

func (service *WindowService) OpenLogs() error {
	service.mu.Lock()
	defer service.mu.Unlock()
	owner := service.window("operation")
	if owner == nil {
		return errors.New("无法找到日志所属窗口")
	}
	service.logOwner = owner
	work := windowWorkArea(owner)
	service.fitLogOwner(owner, work)
	rect := logBounds(owner.Bounds(), work)
	if log := service.logWindow; log != nil {
		showDockedLog(log, rect)
		log.Focus()
		return nil
	}
	log := service.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name: "logs", Title: "通信日志 · 信号控制系统", URL: "/logs.html",
		InitialPosition: application.WindowXY, X: rect.X, Y: rect.Y,
		Width: rect.Width, Height: rect.Height, DisableResize: true,
		Frameless: true, Mac: glassWindowOptions(),
	})
	service.logWindow = log
	log.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
		service.windowClosing(log)
	})
	log.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) {
		service.followLogOwner(owner)
	})
	log.Focus()
	return nil
}

func (service *WindowService) followLogOwner(owner application.Window) {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.observeOperationZoom(owner)
	log := service.logWindow
	if log == nil || service.logOwner != owner {
		return
	}
	if owner.IsMinimised() {
		if log.IsVisible() {
			log.Hide()
		}
		return
	}
	work := windowWorkArea(owner)
	if owner.IsMaximised() {
		service.fitLogOwner(owner, work)
	}
	bounds := owner.Bounds()
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return
	}
	wasFocused := owner.IsFocused()
	if showDockedLog(log, logBounds(bounds, work)) && wasFocused && log.IsFocused() {
		owner.Focus()
	}
}

func showDockedLog(log application.Window, rect application.Rect) bool {
	// Windows can report WS_VISIBLE for a minimised window parked off-screen.
	// Restore it before positioning, and re-show the WebView if Hide hid it.
	hidden := !log.IsVisible()
	minimised := log.IsMinimised()
	if minimised {
		log.UnMinimise()
	}
	if log.Bounds() != rect {
		log.SetBounds(rect)
	}
	if hidden {
		log.Show()
	}
	return hidden || minimised
}

// Detach children by window identity before closing them. Close also posts a
// WindowClosing event, possibly after a new window has taken the same name.
func (service *WindowService) windowClosing(window application.Window) {
	var log, detail application.Window
	service.mu.Lock()
	if window == service.logWindow || window == service.logOwner {
		if window == service.logWindow {
			service.restoreLogOwner()
		} else {
			log = service.logWindow
		}
		detail = service.detailWindow
		service.logOwner, service.logWindow, service.logLayout = nil, nil, nil
	}
	if window == service.detailWindow || detail != nil {
		service.detailWindow = nil
		service.detail = LogDetail{Revision: service.detail.Revision}
	}
	service.mu.Unlock()
	if detail != nil {
		detail.Close()
	}
	if log != nil {
		log.Close()
	}
}
