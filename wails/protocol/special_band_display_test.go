package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSpecialBandDisplayEdgesPreserveAcceptedMetadata(t *testing.T) {
	for index, expected := range [][3]int{
		{70, 999, 1000}, {1000, 1999, 2000}, {2000, 3999, 4000},
		{4000, 5999, 6000}, {6000, 8000, 8000},
	} {
		band := SpecialBands()[index]
		if band.LowMHz != expected[0] || band.HighMHz != expected[1] || band.DisplayHighMHz() != expected[2] {
			t.Fatalf("实际频段与显示分界混淆：%+v，显示上界%d", band, band.DisplayHighMHz())
		}
	}
	band := SpecialBands()[0]
	body, err := json.Marshal(band)
	if err != nil || !strings.Contains(string(body), `"highMHz":999`) || strings.Contains(string(body), "displayHighMHz") {
		t.Fatalf("显示方法改变了公共频段JSON：%s / %v", body, err)
	}
	for _, band := range []SourceBand{{Source: 6, HighMHz: 1000}, {Source: 5, HighMHz: 6999}} {
		if band.DisplayHighMHz() != band.HighMHz {
			t.Fatalf("非Signal06末尾999的上界被误改：%+v", band)
		}
	}
}

func TestSpecialBandDisplayEdgesKeepUniqueHardwareRouting(t *testing.T) {
	for _, test := range [][2]int{
		{70, 1}, {299, 1}, {999, 1}, {1000, 2}, {1999, 2}, {2000, 3},
		{3999, 3}, {4000, 4}, {5999, 4},
	} {
		pa, _, err := Signal6RouteForFrequency(test[0])
		if err != nil || pa != test[1] {
			t.Fatalf("整千显示边界改变了%dMHz的物理功放归属：%d / %v", test[0], pa, err)
		}
	}
	if _, err := Signal6PAForFrequency(6000); err == nil {
		t.Fatal("Signal06因显示6000而接受了Signal05的频点")
	}
	if _, err := ChooseExternalSource([]int{6000}, 6); err == nil {
		t.Fatal("显式Signal06错误接受6000MHz")
	}
	source, err := ChooseExternalSource([]int{6000}, 0)
	if err != nil || source != 5 {
		t.Fatalf("6000MHz自动选源未归Signal05：%d / %v", source, err)
	}
	command, err := ExternalCommandFrequencies(source, []int{6000})
	if err != nil || len(command) != 1 || command[0] != 1000 {
		t.Fatalf("6000MHz的Signal05变频命令改变：%v / %v", command, err)
	}
}
