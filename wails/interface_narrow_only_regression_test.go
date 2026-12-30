package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func assertNarrowOnlyPlan(t *testing.T, plan OutputPlan, channels []int, seconds int) {
	t.Helper()
	if plan.Label != "窄带" || plan.Waveform != 0 || plan.Special != nil || len(plan.Noise) != 0 {
		t.Fatalf("仅窄带请求包含了信号源输出：%+v", plan)
	}
	if plan.DurationSeconds != seconds || !slices.Equal(plan.NarrowChannels, channels) {
		t.Fatalf("窄带选择或时长没有完整保留：%+v", plan)
	}
	if len(plan.Targets.Legacy) != 0 || len(plan.Targets.Special) != 0 || !slices.Equal(plan.Targets.Narrow, channels) {
		t.Fatalf("仅窄带计划的恢复关闭目标错误：%+v", plan.Targets)
	}
}

func readNarrowOnlyJournal(t *testing.T, rig *interfaceTestRig) interfaceJournal {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(rig.dir, "interface-tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var journal interfaceJournal
	if err := json.Unmarshal(body, &journal); err != nil {
		t.Fatal(err)
	}
	return journal
}

func assertNarrowOnlyJournal(
	t *testing.T,
	rig *interfaceTestRig,
	request OutputRequest,
	accepted APIMessage,
	phase string,
) interfaceJournal {
	t.Helper()
	journal := readNarrowOnlyJournal(t, rig)
	if journal.Run == nil || journal.Run.ID != accepted.RunID || journal.Run.Phase != phase {
		t.Fatalf("窄带任务阶段没有正确落盘：%+v", journal.Run)
	}
	if !reflect.DeepEqual(journal.Run.Request, request) {
		t.Fatalf("落盘请求与前端完整DTO不同：%+v / %+v", journal.Run.Request, request)
	}
	assertNarrowOnlyPlan(t, journal.Run.Plan, request.NarrowChannels, request.DurationSeconds)
	return journal
}

func narrowOnlyStateConfirmed(state Snapshot, channels []int, enabled bool) bool {
	for _, channel := range state.Narrow {
		selected := slices.Contains(channels, channel.Address)
		if selected {
			if channel.Enabled != enabled || !channel.Confirmed || channel.Pending || channel.Closing {
				return false
			}
		} else if channel.Enabled || channel.Pending {
			return false
		}
	}
	return true
}

// These literal DTOs match the operation page's narrow-only output request.
// The mock device accepts only the selected GPIO ON/OFF and four read-only PA
// queries, so any frequency write or signal-source ON fails this regression.
func TestInterfaceNarrowOnlyCanonicalFrontendRequests(t *testing.T) {
	tests := []struct {
		name     string
		listJSON string
		channels []int
		reject   bool
	}{
		{name: "PA1", listJSON: "[1]", channels: []int{1}},
		{name: "拒绝旧PA2", listJSON: "[2]", reject: true},
		{name: "拒绝旧双通道", listJSON: "[1,2]", reject: true},
	}
	for _, test := range tests {
		for _, seconds := range []int{10, 120} {
			t.Run(fmt.Sprintf("%s/%d秒", test.name, seconds), func(t *testing.T) {
				rig := newInterfaceTestRig(t, "")
				body := fmt.Sprintf(
					`{"kind":"narrow","name":"","waveform":0,"durationSeconds":%d,"narrowChannels":%s,"noise":[]}`,
					seconds,
					test.listJSON,
				)
				var request OutputRequest
				if err := json.Unmarshal([]byte(body), &request); err != nil {
					t.Fatal(err)
				}
				before := rig.controller.GetState()
				if len(before.Narrow) != 1 || before.Narrow[0].Address != 1 {
					t.Fatalf("设备应仅提供窄带 PA1：%+v", before.Narrow)
				}
				preview, err := rig.service.PreviewOutput(request)
				if test.reject {
					if err == nil {
						t.Fatalf("预览接受了旧通道：%s", body)
					}
					if reply, err := rig.service.StartOutput(request); err == nil || reply.Code != "INVALID_ARGUMENT" {
						t.Fatalf("启动接受了旧通道：%+v / %v", reply, err)
					}
					if rig.service.GetInterfaceState().Run != nil {
						t.Fatal("旧通道请求创建了输出任务")
					}
					expectOutputQuiet(t, rig.device, 20*time.Millisecond)
					return
				}
				if err != nil {
					t.Fatalf("窄带完整请求不能预览：%s / %v", body, err)
				}
				assertNarrowOnlyPlan(t, preview, test.channels, seconds)
				if rig.controller.GetState().Revision != before.Revision || rig.service.GetInterfaceState().Run != nil {
					t.Fatal("只读预览改变了设备状态或创建了输出任务")
				}
				expectOutputQuiet(t, rig.device, 20*time.Millisecond)

				accepted, err := rig.service.StartOutput(request)
				if err != nil || accepted.Type != "accepted" || accepted.Code != "OK" {
					t.Fatalf("仅窄带启动未受理：%+v / %v", accepted, err)
				}
				expectEngineFrame(
					t,
					rig.device,
					0xFF,
					0x2C,
					"01 01 01 01",
				)
				journal := assertNarrowOnlyJournal(t, rig, request, accepted, "starting")
				operation, exists := journal.Operations[operationKey("local", accepted.ID)]
				if !exists || operation.RunID != accepted.RunID || operation.Method != "output.start" {
					t.Fatal("首条窄带ON到达前未保存启动操作和目标")
				}
				waitForState(t, rig.controller, func(state Snapshot) bool {
					for _, address := range test.channels {
						if !state.Narrow[address-1].Pending || state.Narrow[address-1].Confirmed {
							return false
						}
					}
					return true
				})
				if state := rig.service.GetInterfaceState(); state.Run.Phase != "starting" {
					t.Fatal("窄带ON尚未应答就宣布运行")
				}
				acknowledgedAfter := time.Now()
				writeDeviceFrame(t, rig.device, 0xFF, 0x2C, nil)
				running := waitInterfaceState(t, rig.service, func(state InterfaceState) bool {
					return state.Run != nil && state.Run.Phase == "running" &&
						narrowOnlyStateConfirmed(state.Device, test.channels, true)
				})
				for _, address := range test.channels {
					stopAt, err := time.Parse(time.RFC3339Nano, running.Device.Narrow[address-1].AutoStopAt)
					if err != nil || stopAt.Before(acknowledgedAfter.Add(time.Duration(seconds)*time.Second)) || stopAt.After(time.Now().Add(time.Duration(seconds)*time.Second)) {
						t.Fatalf("窄带开启确认没有建立%d秒本机定时：%s / %v", seconds, running.Device.Narrow[address-1].AutoStopAt, err)
					}
				}
				rig.controller.mu.RLock()
				timerStarted := rig.controller.narrowTimer != nil
				rig.controller.mu.RUnlock()
				if !timerStarted {
					t.Fatal("确认开启后没有创建窄带自动关闭定时器")
				}
				assertNarrowOnlyJournal(t, rig, request, accepted, "running")
				acknowledgeInterfacePowerRefresh(t, rig, true)
				expectOutputQuiet(t, rig.device, 20*time.Millisecond)

				stopping, err := rig.service.StopOutput()
				if err != nil || stopping.Type != "accepted" || stopping.Code != "OK" {
					t.Fatalf("本地关闭窄带未受理：%+v / %v", stopping, err)
				}
				expectEngineFrame(
					t,
					rig.device,
					0xFF,
					0x2C,
					"01 01 01 00",
				)
				assertNarrowOnlyJournal(t, rig, request, accepted, "stopping")
				writeDeviceFrame(t, rig.device, 0xFF, 0x2C, nil)
				waitInterfaceState(t, rig.service, func(state InterfaceState) bool {
					return state.Run != nil && state.Run.Phase == "stopped" && !state.Device.OutputLocked &&
						narrowOnlyStateConfirmed(state.Device, test.channels, false)
				})
				journal = assertNarrowOnlyJournal(t, rig, request, accepted, "stopped")
				storedStop, exists := journal.Operations[operationKey("local", stopping.ID)]
				var stopResult APIMessage
				if !exists || json.Unmarshal(storedStop.Reply, &stopResult) != nil || stopResult.Type != "result" || stopResult.Code != "OK" {
					t.Fatal("窄带关闭确认没有作为最终结果落盘")
				}
				rig.controller.mu.RLock()
				timerCanceled := rig.controller.narrowTimer == nil
				rig.controller.mu.RUnlock()
				if !timerCanceled || !ControllerOutputTargets(rig.controller.GetState()).Empty() {
					t.Fatal("手动OFF确认后还残留自动定时或待关闭目标")
				}
				acknowledgeInterfacePowerRefresh(t, rig, false)
				expectOutputQuiet(t, rig.device, 20*time.Millisecond)
			})
		}
	}
}
