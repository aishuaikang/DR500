package main

import (
	"embed"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed all:frontend
var frontendAssets embed.FS

//go:embed build/appicon.png
var appIcon []byte

func main() {
	assets, err := fs.Sub(frontendAssets, "frontend")
	if err != nil {
		log.Fatal(err)
	}
	controller := NewController()
	configDir, err := os.UserConfigDir()
	if err != nil {
		log.Fatal("无法定位用户配置目录：", err)
	}
	configDir = filepath.Join(configDir, "DR500")
	controller.loadLogPreferences(filepath.Join(configDir, "log-filters.json"))
	interfaces := newInterfaceService(controller, configDir)
	windows := &WindowService{controller: controller}
	app := application.New(application.Options{
		Name: "DR500 功放与信号源控制上位机",
		Icon: appIcon,
		Services: []application.Service{
			application.NewService(controller), application.NewService(windows), application.NewService(interfaces),
		},
		Assets:     application.AssetOptions{Handler: application.BundledAssetFileServer(assets)},
		Mac:        application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: false},
		ShouldQuit: windows.shouldQuit,
	})
	windows.app = app
	windows.installInterfaceTray(interfaces)
	windows.notifyExitBlocked = func() {
		app.Event.Emit("dr500:exit-blocked", exitBlockedMessage)
	}
	windows.setClipboardText = app.Clipboard.SetText
	windows.openOperation()
	interfaces.setEmitters(
		func(state InterfaceState) { app.Event.Emit("dr500:interfaces", state) },
		func(state Snapshot) { app.Event.Emit("dr500:state", state) },
	)
	interfaces.start()
	controller.setSavePath(func() (string, error) {
		dialog := app.Dialog.SaveFile().
			SetMessage("保存通信日志").
			SetFilename("DR500_log_"+time.Now().Format("20060102_150405")+".txt").
			AddFilter("文本文件", "*.txt")
		window := app.Window.Current()
		if window == nil {
			window, _ = app.Window.GetByName("operation")
		}
		if window != nil {
			dialog.AttachToWindow(window)
		}
		return dialog.PromptForSingleSelection()
	})
	app.OnShutdown(func() {
		interfaces.close()
		controller.Disconnect()
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
