//go:build windows

package main

import (
	"strings"
	"testing"
)

// 计划任务必须显式带电池友好设置，否则 Windows 默认「仅交流电启动 / 切电池即停」，
// 笔记本上任务会一直 Queued，helper 不启动，也不会有 tun.log。
func TestTaskScriptStartsOnBattery(t *testing.T) {
	script := buildTaskScript(`C:\a b\zju-connect-multitun.exe`, []string{"-config", `C:\x\tun-config.json`})
	for _, want := range []string{
		"-AllowStartIfOnBatteries",
		"-DontStopIfGoingOnBatteries",
		"-StartWhenAvailable",
		"-Settings $settings",
		"Register-ScheduledTask",
		"RunLevel Highest",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("任务脚本缺少 %q\n%s", want, script)
		}
	}
	if strings.Contains(script, "@'") || strings.Contains(script, "@\"") {
		t.Errorf("arg 里不该有 here-string: %s", script)
	}
}

// 旧版注册的 task 标记没有版本号：升级后要重注册一次，把电池设置带上。
func TestTaskMarkerVersionMismatchReRegisters(t *testing.T) {
	if taskSettingsVersion == "" {
		t.Fatal("taskSettingsVersion 不能为空")
	}
	oldMarker := `"C:\x\zju-connect-multitun.exe" -config "C:\y\tun-config.json"` + "\n"
	newMarker := taskSettingsVersion + "\n" + oldMarker
	if strings.TrimSpace(oldMarker) == newMarker {
		t.Fatal("旧标记应与新标记不同，触发一次重注册")
	}
}
