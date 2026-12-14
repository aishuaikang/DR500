package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit
#import <AppKit/AppKit.h>

static bool hasSizeConstraints(void *window) {
	return [(NSWindow *)window contentMinSize].width > 0;
}
*/
import "C"

import "github.com/wailsapp/wails/v3/pkg/application"

func (service *WindowService) observeOperationZoom(owner application.Window) {
	if owner.IsMinimised() || owner.IsFullscreen() {
		return
	}
	if !owner.IsMaximised() {
		bounds := owner.Bounds()
		if !bounds.IsEmpty() && (service.logLayout == nil || bounds != service.logLayout.adjusted) {
			service.macNormalBounds = bounds
			service.logLayout = nil
		}
		return
	}
	if !service.macZoomPending || service.logWindow != nil {
		return
	}
	// Wails 3.0 removes the minimum size on zoom and restores it on unzoom.
	// If docking interrupted the animation, the unzoom can leave the window
	// at its maximised frame. Apply the saved frame once, for either entry point.
	if application.InvokeSyncWithResult(func() bool { return bool(C.hasSizeConstraints(owner.NativeWindow())) }) {
		service.macZoomPending = false
		owner.SetBounds(service.macNormalBounds)
	}
}
