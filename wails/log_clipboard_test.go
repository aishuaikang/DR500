package main

import (
	"strings"
	"testing"
)

func TestCopyLogTextReportsNativeFailureAndAllowsRetry(t *testing.T) {
	service := &WindowService{}
	if err := service.CopyLogText("未初始化"); err == nil {
		t.Fatal("剪贴板不可用时不能提示复制成功")
	}

	clipboard := "原内容"
	locked := true
	service.setClipboardText = func(text string) bool {
		if locked {
			return false
		}
		clipboard = text
		return true
	}
	const frame = "7E 15 00 0B 00 00 E0 7F"
	if err := service.CopyLogText(frame); err == nil || !strings.Contains(err.Error(), "剪贴板") || clipboard != "原内容" {
		t.Fatalf("写入失败时应返回错误并保留原内容，实际为 %q，%v", clipboard, err)
	}
	locked = false
	for _, text := range []string{frame, "[12:34:56.789] TX 设备版本查询\n    " + frame} {
		if err := service.CopyLogText(text); err != nil || clipboard != text {
			t.Fatalf("复制后应原样保留内容 %q，实际为 %q，%v", text, clipboard, err)
		}
	}
}
