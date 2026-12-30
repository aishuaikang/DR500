package main

import (
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestInterfaceWindowRoutes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		title string
		url   string
	}{
		{name: "maintenance", title: "运维台 · 信号控制系统", url: "/maintenance.html"},
		{name: "interface-settings", title: "接口设置 · 信号控制系统", url: "/interface-settings.html"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := interfaceWindowOptions(tc.name, nil)
			if options.Name != tc.name || options.Title != tc.title || options.URL != tc.url {
				t.Fatalf("窗口路由不匹配：%+v", options)
			}
			if options.MinWidth < 940 || options.MinHeight < 640 {
				t.Fatal("运维窗口需保留足够的可用区域")
			}
		})
	}
}

func TestBackgroundCloseKeepsControllerAvailable(t *testing.T) {
	controller, _ := localController(t)
	windows := WindowService{controller: controller, background: true}
	event := application.NewWindowEvent()
	windows.onOperationClosing(event)
	if !event.IsCancelled() {
		t.Fatal("后台模式应取消真正关闭窗口")
	}
	if err := controller.BeginOutputStartup(); err != nil {
		t.Fatalf("收起窗口不能批准进程退出或禁用控制器：%v", err)
	}
	controller.EndOutputStartup()
}
