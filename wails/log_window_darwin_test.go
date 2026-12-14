package main

import (
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type macLogOwner struct {
	testDockedLog
	screen    application.Screen
	maximised bool
}

func (w *macLogOwner) GetScreen() (*application.Screen, error) { return &w.screen, nil }
func (w *macLogOwner) IsFullscreen() bool                      { return false }
func (w *macLogOwner) IsMaximised() bool                       { return w.maximised }
func (w *macLogOwner) UnMaximise() {
	// AppKit returns before the window has resized.
	w.maximised = false
}
func (w *macLogOwner) Maximise() application.Window {
	w.maximised = true
	return w
}

func TestMacLogDockPreservesNormalBoundsDuringZoom(t *testing.T) {
	work := application.Rect{Y: 30, Width: 2560, Height: 1363}
	normal := application.Rect{X: 326, Y: 310, Width: 1267, Height: 894}
	owner := &macLogOwner{}
	owner.rect = normal
	service := &WindowService{}
	service.followLogOwner(owner)

	owner.rect, owner.maximised = work, true
	service.logOwner = owner
	service.fitLogOwner(owner, work)
	service.restoreLogOwner()
	if !owner.maximised || owner.rect != normal {
		t.Fatalf("关闭日志后应从原窗口 %+v 重新最大化，实际为 %+v", normal, owner.rect)
	}
}

func TestMacLogPairRestoresNearRightEdge(t *testing.T) {
	work := application.Rect{Y: 30, Width: 2560, Height: 1363}
	normal := application.Rect{X: 1281, Y: 310, Width: 1267, Height: 894}
	owner := &macLogOwner{screen: application.Screen{WorkArea: work}}
	owner.rect = normal
	service := &WindowService{logOwner: owner}
	service.followLogOwner(owner)
	service.fitLogOwner(owner, work)
	service.followLogOwner(owner)

	// Each title-bar double-click asks AppKit to zoom the operation window.
	for range 2 {
		owner.maximised = true
		service.fitLogOwner(owner, work)
		service.followLogOwner(owner)
	}
	log := logBounds(owner.rect, work)
	if owner.rect.Size() != normal.Size() || log.Intersect(work) != log {
		t.Fatalf("还原后操作台 %+v 和日志 %+v 应在工作区内", owner.rect, log)
	}
	service.restoreLogOwner()
	if owner.rect != normal || owner.maximised {
		t.Fatalf("关闭日志后应回到 %+v，实际为 %+v", normal, owner.rect)
	}
}

func TestMaximisedLogPairFitsMacScreen(t *testing.T) {
	retina := application.Rect{Y: 60, Width: 5120, Height: 2726}
	left := application.Rect{X: -5120, Y: -660, Width: 5120, Height: 2820}
	primary := application.Rect{Y: 30, Width: 2560, Height: 1363}
	secondary := application.Rect{X: -1920, Y: 390, Width: 1920, Height: 1050}
	for _, tc := range []struct {
		name                 string
		scale                float32
		work, physical, want application.Rect
	}{
		{"Retina", 2, retina, retina, primary},
		{"Retina left of primary", 2, left, left, application.Rect{X: -2560, Y: -330, Width: 2560, Height: 1410}},
		{"already in points", 2, primary, retina, primary},
		{"external display", 1, secondary, secondary, secondary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := &macLogOwner{screen: application.Screen{
				ScaleFactor: tc.scale, WorkArea: tc.work, PhysicalWorkArea: tc.physical,
			}}
			work := windowWorkArea(window)
			owner := makeLogSpace(work, work, operationMinWidth)
			log := logBounds(owner, work)
			if owner.Origin() != tc.want.Origin() || log.Corner() != tc.want.Corner() {
				t.Fatalf("操作台 %+v 和日志 %+v 未铺满当前屏幕工作区 %+v", owner, log, tc.want)
			}
		})
	}
}
