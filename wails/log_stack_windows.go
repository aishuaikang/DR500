package main

import (
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"golang.org/x/sys/windows"
)

var setLogWindowPos = windows.NewLazySystemDLL("user32.dll").NewProc("SetWindowPos")

// Keep the log directly behind its owner in the normal desktop stacking order.
// Neither window should become topmost or steal focus from another application.
func (service *WindowService) watchLogStack(owner application.Window) {
	align := func(*application.WindowEvent) {
		service.mu.Lock()
		defer service.mu.Unlock()
		log := service.logWindow
		if log == nil || service.logOwner != owner || owner.IsMinimised() || !log.IsVisible() || log.IsMinimised() || log.IsFocused() {
			return
		}
		application.InvokeSync(func() {
			const noSize, noMove, noActivate, noOwnerZOrder = 0x0001, 0x0002, 0x0010, 0x0200
			parent, child := owner.NativeWindow(), log.NativeWindow()
			if parent != nil && child != nil {
				setLogWindowPos.Call(uintptr(child), uintptr(parent), 0, 0, 0, 0, noSize|noMove|noActivate|noOwnerZOrder)
			}
		})
	}
	owner.OnWindowEvent(events.Windows.WindowZOrderChanged, align)
	owner.OnWindowEvent(events.Common.WindowFocus, align)
}
