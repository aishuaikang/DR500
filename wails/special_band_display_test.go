package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func TestSpecialPreviewIntegerBandEdgesPreserveRouting(t *testing.T) {
	c := NewController()
	for _, test := range []struct{ centerMHz, pa, lowMHz, displayHighMHz int }{
		{70, 1, 70, 1000}, {999, 1, 70, 1000}, {1000, 2, 1000, 2000},
		{1999, 2, 1000, 2000}, {2000, 3, 2000, 4000},
		{3999, 3, 2000, 4000}, {4000, 4, 4000, 6000}, {5999, 4, 4000, 6000},
	} {
		for _, mode := range []int{49, 50, 51, 40} {
			preview := c.PreviewSpecial(SpecialRequest{
				Source: 6, Mode: mode, CenterMHz: test.centerMHz, OffsetKHz: 1000,
				FrequenciesText: strconv.Itoa(test.centerMHz), BandwidthsText: "1", DurationSeconds: 60,
			})
			want := fmt.Sprintf("功放%d（%d～%d MHz）", test.pa, test.lowMHz, test.displayHighMHz)
			if preview.Error != "" || !strings.Contains(preview.RouteHint, want) {
				t.Fatalf("%dMHz模式%d的显示分界或实际路由错误：%+v，预期%s", test.centerMHz, mode, preview, want)
			}
		}
	}
	if preview := c.PreviewSpecial(SpecialRequest{Source: 6, Mode: 49, CenterMHz: 6000}); preview.Error == "" {
		t.Fatal("预览因整千显示边界接受了Signal06的6000MHz")
	}
}

func TestCombDefenseDisplayedEdgesKeepSourceSelection(t *testing.T) {
	c := NewController()
	for _, test := range [][3]int{{70, 6, 1}, {1000, 6, 2}, {2000, 6, 3}, {4000, 6, 4}, {6000, 5, 4}} {
		plan, err := PlanOutput(OutputRequest{
			Kind: "defense", Name: "comb", FrequenciesText: strconv.Itoa(test[0]), BandwidthsText: "1",
			DurationSeconds: 60, NarrowChannels: []int{},
		})
		if err != nil || plan.Special == nil || plan.Special.Source != test[1] || plan.Special.Mode != 40 {
			t.Fatalf("梳状防御在%dMHz边界选错信号源：%+v / %v", test[0], plan, err)
		}
		preview := c.PreviewSpecial(*plan.Special)
		if preview.Error != "" || !strings.Contains(preview.RouteHint, fmt.Sprintf("功放%d", test[2])) {
			t.Fatalf("梳状防御在%dMHz边界选错物理功放：%+v", test[0], preview)
		}
	}
}
