package main

import (
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type WindowService struct {
	mu  sync.Mutex
	app *application.App
}

func (service *WindowService) OpenOperation() {
	service.open(application.WebviewWindowOptions{
		Name: "operation", Title: "DR500 设备控制", URL: "/operation.html",
		Width: 1160, Height: 840, MinWidth: 940, MinHeight: 700,
		Frameless: true,
		Mac:       glassWindowOptions(),
	})
}

func (service *WindowService) OpenAdvanced() {
	service.open(application.WebviewWindowOptions{
		Name: "details", Title: "DR500 详细控制", URL: "/index.html",
		Width: 1500, Height: 950, MinWidth: 1100, MinHeight: 720,
		Frameless: true,
		Mac:       glassWindowOptions(),
	})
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
		window.ToggleMaximise()
	}
}

func (service *WindowService) CloseWindow(name string) {
	if window := service.window(name); window != nil {
		window.Close()
	}
}

func (service *WindowService) window(name string) application.Window {
	if name != "operation" && name != "details" {
		return nil
	}
	window, _ := service.app.Window.GetByName(name)
	return window
}

func (service *WindowService) open(options application.WebviewWindowOptions) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if window, exists := service.app.Window.GetByName(options.Name); exists {
		window.Show()
		window.Focus()
		return
	}
	service.app.Window.NewWithOptions(options).Focus()
}
