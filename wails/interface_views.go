package main

import (
	_ "embed"
	"errors"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed build/appicon.png
var appIcon []byte

func interfaceWindowOptions(name string, screen *application.Screen) application.WebviewWindowOptions {
	options := application.WebviewWindowOptions{
		Name: name, Width: 1280, Height: 820, MinWidth: 940, MinHeight: 640,
		Frameless: true, Mac: glassWindowOptions(), Screen: screen,
	}
	switch name {
	case "maintenance":
		options.Title, options.URL = "运维台 · 信号控制系统", "/maintenance.html"
	case "interface-settings":
		options.Title, options.URL = "接口设置 · 信号控制系统", "/interface-settings.html"
		options.Width, options.Height = 1040, 780
	}
	if screen != nil {
		work := screen.WorkArea
		options.Width = min(options.Width, max(options.MinWidth, work.Width-48))
		options.Height = min(options.Height, max(options.MinHeight, work.Height-48))
	}
	return options
}

func (service *WindowService) OpenOperation() error {
	if service.app == nil {
		return errors.New("操作台尚未就绪")
	}
	if window := service.window("operation"); window != nil {
		if window.IsMinimised() {
			window.UnMinimise()
		}
		window.Show()
		window.Focus()
		service.followLogOwner(window)
		return nil
	}
	service.openOperation()
	return nil
}

func (service *WindowService) OpenMaintenance() error {
	return service.openInterfaceWindow("maintenance")
}

func (service *WindowService) OpenInterfaceSettings() error {
	return service.openInterfaceWindow("interface-settings")
}

func (service *WindowService) openInterfaceWindow(name string) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.app == nil {
		return errors.New("接口服务窗口尚未就绪")
	}
	if window := service.window(name); window != nil {
		if window.IsMinimised() {
			window.UnMinimise()
		}
		window.Show()
		window.Focus()
		return nil
	}
	var screen *application.Screen
	if owner := service.window("operation"); owner != nil {
		screen, _ = owner.GetScreen()
	}
	window := service.app.Window.NewWithOptions(interfaceWindowOptions(name, screen))
	window.Focus()
	return nil
}

func (service *WindowService) hideOperation() {
	if service.app == nil {
		return
	}
	service.mu.Lock()
	log, detail := service.logWindow, service.detailWindow
	service.mu.Unlock()
	if detail != nil {
		detail.Hide()
	}
	if log != nil {
		log.Hide()
	}
	if window := service.window("operation"); window != nil {
		window.Hide()
	}
}

func (service *WindowService) installInterfaceTray(interfaces *InterfaceService) {
	service.mu.Lock()
	service.interfaces = interfaces
	service.background = true
	service.mu.Unlock()
	menu := application.NewMenu()
	menu.Add("打开操作台").OnClick(func(*application.Context) {
		service.reportInterfaceError(service.OpenOperation())
	})
	menu.Add("打开运维台").OnClick(func(*application.Context) {
		service.reportInterfaceError(service.OpenMaintenance())
	})
	menu.Add("接口设置").OnClick(func(*application.Context) {
		service.reportInterfaceError(service.OpenInterfaceSettings())
	})
	menu.AddSeparator()
	menu.Add("关闭当前输出").OnClick(func(*application.Context) {
		_, err := interfaces.StopOutput()
		service.reportInterfaceError(err)
	})
	menu.AddSeparator()
	menu.Add("退出程序").OnClick(func(*application.Context) {
		if service.shouldQuit() {
			service.app.Quit()
		}
	})
	tray := service.app.SystemTray.New()
	tray.SetIcon(appIcon).SetMenu(menu).OnClick(func() {
		service.reportInterfaceError(service.OpenMaintenance())
	})
	tray.SetLabel("信号控制系统")
	tray.SetTooltip("信号控制系统 · 点击打开运维台")
	service.mu.Lock()
	service.interfaceTray = tray
	service.mu.Unlock()
}

func (service *WindowService) reportInterfaceError(err error) {
	if err != nil && service.app != nil {
		service.app.Event.Emit("dr500:interface-error", err.Error())
	}
}
