package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestInterfaceSettingsPersistIdentityAndProtectSecrets(t *testing.T) {
	dir := t.TempDir()
	service := newInterfaceService(NewController(), dir)
	t.Cleanup(service.close)
	original := service.GetInterfaceState().Settings
	if original.TCP.Enabled || original.MQTT.Enabled || original.DeviceID == "" {
		t.Fatalf("首次配置应生成身份且默认关闭接口：%+v", original)
	}
	stored, err := loadInterfaceSettings(filepath.Join(dir, "interfaces.json"))
	if err != nil || stored.DeviceID != original.DeviceID || stored.MQTT.ClientID != original.MQTT.ClientID {
		t.Fatalf("重启后身份不能保持：%+v / %v", stored, err)
	}
	settings := original
	settings.TCP.Token = "local-test-token-12345"
	settings.MQTT.Password = "local-test-password"
	if err := service.SaveInterfaceSettings(settings); err != nil {
		t.Fatal(err)
	}
	public := service.GetInterfaceState().Settings
	if !public.TCP.HasToken || !public.MQTT.HasPassword || public.TCP.Token != "" || public.MQTT.Password != "" {
		t.Fatal("公开快照泄漏或错误清除凭据")
	}
	public.HeartbeatTimeoutSeconds = 9
	if err := service.SaveInterfaceSettings(public); err != nil {
		t.Fatal(err)
	}
	stored, err = loadInterfaceSettings(filepath.Join(dir, "interfaces.json"))
	if err != nil || stored.TCP.Token != settings.TCP.Token || stored.MQTT.Password != settings.MQTT.Password {
		t.Fatalf("留空保存丢失已有凭据：%v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "interfaces.json"))
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatalf("配置文件权限不应向其他用户开放：%v / %v", info, err)
	}
	service.record(InterfaceLogEntry{
		Meaning: "认证 " + settings.TCP.Token,
		Payload: `{"params":{"token":"invalid-new-token","password":"local-test-password"}}`,
	})
	encoded, err := json.Marshal(service.GetInterfaceState())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{settings.TCP.Token, settings.MQTT.Password, "invalid-new-token"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatal("日志或状态中含有认证明文")
		}
	}
	public.TCP.ClearToken, public.MQTT.ClearPassword = true, true
	if err := service.SaveInterfaceSettings(public); err != nil {
		t.Fatal(err)
	}
	stored, err = loadInterfaceSettings(filepath.Join(dir, "interfaces.json"))
	if err != nil || stored.TCP.Token != "" || stored.MQTT.Password != "" {
		t.Fatalf("显式移除凭据失败：%v", err)
	}
}

func TestInterfaceInvalidSettingsLeavePersistedConfigurationUnchanged(t *testing.T) {
	dir := t.TempDir()
	service := newInterfaceService(NewController(), dir)
	t.Cleanup(service.close)
	path := filepath.Join(dir, "interfaces.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	settings := service.GetInterfaceState().Settings
	settings.HeartbeatTimeoutSeconds = 5
	if err := service.SaveInterfaceSettings(settings); err == nil {
		t.Fatal("超时短于三个心跳周期仍被应用")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("非法配置覆盖了生效文件：%v", err)
	}
}

func TestInterfaceCorruptJournalCannotEnableOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "interface-tasks.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"run":`), 0600); err != nil {
		t.Fatal(err)
	}
	controller, device := enginePipeController(t)
	service := newInterfaceService(controller, dir)
	t.Cleanup(service.close)
	if service.GetInterfaceState().StorageError == "" {
		t.Fatal("损坏任务记录未显示故障")
	}
	reply, err := service.StartOutput(interfaceTestNarrowRequest())
	if reply.Code != "STORAGE_ERROR" || err == nil {
		t.Fatalf("损坏任务记录仍允许新启动：%+v / %v", reply, err)
	}
	expectOutputQuiet(t, device, 20*time.Millisecond)
}

func TestInterfaceTCPConnectionBindsOneClientIdentity(t *testing.T) {
	rig := newInterfaceTestRig(t, "")
	client := newInterfaceTestClient(t, rig.service, "tcp", "first-client", false)
	request := client.request(t, "session.open", map[string]string{"token": interfaceTestToken})
	request.ClientID = "second-client"
	peer := client.peer
	peer.ClientID = "" // TCP identifies the connection; MQTT also binds its topic.
	if reply := rig.service.handleRemote(peer, request); reply.Code != "CLIENT_IN_USE" {
		t.Fatalf("同一连接可以无限创建不同身份会话：%+v", reply)
	}
	if count := len(rig.service.GetInterfaceState().Clients); count != 1 {
		t.Fatalf("连接绑定后仍增加会话：%d", count)
	}
}

func TestInterfaceHeartbeatCannotRenewAfterValidationRace(t *testing.T) {
	rig := newInterfaceTestRig(t, "")
	client := newInterfaceTestClient(t, rig.service, "tcp", "late-heartbeat", true)
	request := client.request(t, "session.heartbeat", map[string]int{"seq": 1})
	if !rig.service.validSession(client.peer, request) {
		t.Fatal("测试请求未通过首次校验")
	}
	rig.service.mu.Lock()
	rig.service.sessions[client.sessionID].lastHeartbeat = time.Now().Add(-7 * time.Second)
	rig.service.mu.Unlock()
	if reply := rig.service.dispatchRemote(client.peer, request); reply.Code != "SESSION_EXPIRED" {
		t.Fatalf("排队期间过期的会话被心跳复活：%+v", reply)
	}
}

func TestInterfaceEventReplayFitsOneFrame(t *testing.T) {
	service := newInterfaceService(NewController(), t.TempDir())
	t.Cleanup(service.close)
	service.settings.TCP.Token = interfaceTestToken
	client := newInterfaceTestClient(t, service, "tcp", "replay-reader", false)
	service.mu.Lock()
	after := service.seq
	for offset := uint64(1); offset <= 3; offset++ {
		service.events = append(service.events, APIMessage{
			Version: 1, Type: "event", Event: "state.changed", InstanceID: service.instanceID,
			Seq: after + offset, Data: strings.Repeat("x", 140*1024),
		})
	}
	instanceID := service.instanceID
	service.mu.Unlock()
	reply := client.call(t, "events.get", map[string]any{"instanceId": instanceID, "after": after})
	encoded, err := json.Marshal(reply)
	if err != nil || len(encoded) > maxAPIFrameBytes || reply.Code != "OK" {
		t.Fatalf("事件补取超出TCP/MQTT帧上限：len=%d code=%s err=%v", len(encoded), reply.Code, err)
	}
	messages, ok := reply.Data.([]APIMessage)
	if !ok || len(messages) != 1 || messages[0].Seq != after+1 {
		t.Fatalf("分页截断未保持事件顺序：%+v", messages)
	}
}

func TestInterfaceDeviceLogsKeepMeaningDirectionAndRawFrames(t *testing.T) {
	service := newInterfaceService(NewController(), t.TempDir())
	t.Cleanup(service.close)
	snapshot := service.controller.GetState()
	snapshot.Revision++
	snapshot.LogRevision = 2
	snapshot.Logs = []LogEntry{
		{Time: "12:00:00.000", Level: "TX", Message: "ADDR=0x02 频段设置 · 1550–1650 MHz\n    7E 15 02 28"},
		{Time: "12:00:00.001", Level: "ERROR", Received: true, Message: "ADDR=0x02 频段设置 ACK=0x01 拒绝\n    7E 15 02 28 01"},
	}
	service.processDeviceSnapshot(snapshot)
	service.processDeviceSnapshot(snapshot)
	state := service.GetInterfaceState()
	if len(state.Logs) != 2 {
		t.Fatalf("设备收发记录丢失或重复：%+v", state.Logs)
	}
	if state.Logs[0].Source != "device" || state.Logs[0].Direction != "TX" ||
		!strings.Contains(state.Logs[0].Meaning, "1550–1650 MHz") ||
		!strings.Contains(state.Logs[0].Payload, "7E 15 02 28") {
		t.Fatalf("设备命令未保留含义和原始报文：%+v", state.Logs[0])
	}
	if state.Logs[1].Direction != "RX" || state.Logs[1].Level != "ERROR" || state.Logs[1].RequestID != "" {
		t.Fatalf("错误应答方向或关联信息不准确：%+v", state.Logs[1])
	}
}
