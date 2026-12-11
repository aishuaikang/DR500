package main

import (
	"embed"
	"io/fs"
	"log"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed all:frontend
var frontendAssets embed.FS

func main() {
	assets, err := fs.Sub(frontendAssets, "frontend")
	if err != nil {
		log.Fatal(err)
	}
	controller := NewController()
	windows := &WindowService{}
	app := application.New(application.Options{
		Name:     "DR500 功放与信号源控制上位机",
		Services: []application.Service{application.NewService(controller), application.NewService(windows)},
		Assets:   application.AssetOptions{Handler: application.BundledAssetFileServer(assets)},
		Mac:      application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
	})
	windows.app = app
	windows.OpenOperation()
	controller.setEmitter(func(state Snapshot) {
		app.Event.Emit("dr500:state", state)
	})
	controller.setSavePath(func() (string, error) {
		dialog := app.Dialog.SaveFile().
			SetMessage("保存通信日志").
			SetFilename("DR500_log_"+time.Now().Format("20060102_150405")+".txt").
			AddFilter("文本文件", "*.txt")
		window := app.Window.Current()
		if window == nil {
			window, _ = app.Window.GetByName("details")
		}
		if window != nil {
			dialog.AttachToWindow(window)
		}
		return dialog.PromptForSingleSelection()
	})
	app.OnShutdown(controller.Disconnect)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
