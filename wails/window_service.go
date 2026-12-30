package main

import (
	"errors"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

const operationMinWidth = 940

type WindowService struct {
	mu                sync.Mutex
	app               *application.App
	controller        *Controller
	interfaces        *InterfaceService
	interfaceTray     *application.SystemTray
	background        bool
	notifyExitBlocked func()
	logOwner          application.Window
	logWindow         application.Window
	logLayout         *logLayout
	macNormalBounds   application.Rect
	macZoomPending    bool
	detailWindow      application.Window
	detail            LogDetail

	clipboardMu      sync.Mutex
	setClipboardText func(string) bool
}

// The Wails JS clipboard API discards SetText's result. Serialize both log
// views' writes because Wails lazily initializes the native clipboard.
func (service *WindowService) CopyLogText(text string) error {
	service.clipboardMu.Lock()
	defer service.clipboardMu.Unlock()
	if service.setClipboardText == nil || !service.setClipboardText(text) {
		return errors.New("复制失败，无法写入剪贴板，请重试")
	}
	return nil
}

func glassWindowOptions() application.MacWindow {
	return application.MacWindow{
		Backdrop:                application.MacBackdropTranslucent,
		CornerRadius:            20,
		InvisibleTitleBarHeight: 64,
	}
}

func (service *WindowService) MinimizeWindow(name string) {
	if window := service.window(name); window != nil {
		window.Minimise()
	}
}

func (service *WindowService) ToggleMaximizeWindow(name string) {
	if window := service.window(name); window != nil {
		service.mu.Lock()
		defer service.mu.Unlock()
		if service.logOwner == window && service.logLayout != nil && service.logLayout.maximised && window.Bounds() == service.logLayout.adjusted {
			service.unmaximiseLogOwner(window)
			return
		}
		window.ToggleMaximise()
	}
}

func (service *WindowService) CloseWindow(name string) {
	if window := service.window(name); window != nil {
		window.Close()
	}
}

func (service *WindowService) shouldQuit() bool {
	service.mu.Lock()
	interfaces := service.interfaces
	service.mu.Unlock()
	if interfaces != nil && !interfaces.canQuit() {
		service.quitBlocked()
		return false
	}
	if service.controller.approveExit() {
		return true
	}
	service.quitBlocked()
	return false
}

func (service *WindowService) quitBlocked() {
	if service.notifyExitBlocked != nil {
		service.notifyExitBlocked()
	}
	service.mu.Lock()
	background := service.background
	service.mu.Unlock()
	if background && service.app != nil {
		_ = service.OpenOperation()
	}
}

func (service *WindowService) onOperationClosing(event *application.WindowEvent) {
	service.mu.Lock()
	background := service.background
	service.mu.Unlock()
	if background {
		event.Cancel()
		service.hideOperation()
		return
	}
	if !service.shouldQuit() {
		event.Cancel()
	}
}

func (service *WindowService) window(name string) application.Window {
	if name == "log-detail" {
		service.mu.Lock()
		defer service.mu.Unlock()
		return service.detailWindow
	}
	if name != "operation" && name != "logs" && name != "maintenance" && name != "interface-settings" {
		return nil
	}
	window, _ := service.app.Window.GetByName(name)
	return window
}

func (service *WindowService) openOperation() {
	options := application.WebviewWindowOptions{
		Name: "operation", Title: "操作台 · 信号控制系统", URL: "/index.html",
		Width: 1160, Height: 840, MinWidth: operationMinWidth, MinHeight: 700,
		Frameless: true,
		Mac:       glassWindowOptions(),
	}
	options.Windows.WindowDidMoveDebounceMS = 1
	window := service.app.Window.NewWithOptions(options)
	// Hooks run before Wails' own closing listener, including on Alt+F4.
	window.RegisterHook(events.Common.WindowClosing, service.onOperationClosing)
	for _, event := range []events.WindowEventType{
		events.Common.WindowDidMove, events.Common.WindowDidResize,
		events.Common.WindowRestore, events.Common.WindowMaximise,
		events.Common.WindowMinimise, events.Common.WindowUnMinimise,
		events.Common.WindowFocus, events.Common.WindowShow,
	} {
		window.OnWindowEvent(event, func(*application.WindowEvent) {
			service.followLogOwner(window)
		})
	}
	service.watchLogStack(window)
	window.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
		service.windowClosing(window)
	})
	window.Focus()
}
