package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func simpleSettingsInput() ConnectionSettings {
	return ConnectionSettings{
		TCP:  TCPConnectionSettings{Host: "127.0.0.1", Port: 9000},
		MQTT: MQTTConnectionSettings{Host: "127.0.0.1", Port: 1883, Username: "operator"},
	}
}

func TestSimpleConnectionSettingsManageInternalFields(t *testing.T) {
	current := defaultInterfaceSettings()
	current.TCP.MaxClients, current.TCP.TLS = 32, true
	current.TCP.CertFile, current.TCP.KeyFile = "old-cert.pem", "old-key.pem"
	current.MQTT.CAFile, current.MQTT.CertFile, current.MQTT.KeyFile = "ca.pem", "client.pem", "client.key"
	current.HeartbeatIntervalSeconds, current.HeartbeatTimeoutSeconds = 3, 9
	input := simpleSettingsInput()
	input.TCP.Host, input.MQTT.Host = "PLATFORM.EXAMPLE", "[::1]"
	input.MQTT.Port = 2883
	next, err := simplifyConnectionSettings(current, input)
	if err != nil {
		t.Fatal(err)
	}
	if next.TCP.Mode != "client" || next.TCP.Host != "platform.example" || next.TCP.MaxClients != 1 || next.TCP.TLS || next.TCP.CertFile != "" || next.TCP.KeyFile != "" {
		t.Fatalf("TCP没有转换为无需证书的单上级主动连接：%+v", next.TCP)
	}
	if next.MQTT.BrokerURL != "mqtt://[::1]:2883" || next.MQTT.CAFile != "" || next.MQTT.CertFile != "" || next.MQTT.KeyFile != "" {
		t.Fatalf("MQTT的IP、端口没有转换为普通连接：%+v", next.MQTT)
	}
	if next.MQTT.ClientID != current.MQTT.ClientID || next.MQTT.TopicPrefix != current.MQTT.TopicPrefix || next.MQTT.KeepAliveSeconds != 30 || next.DeviceID != current.DeviceID || next.HeartbeatIntervalSeconds != 3 || next.HeartbeatTimeoutSeconds != 9 {
		t.Fatal("精简表单覆盖了稳定身份、心跳或主题等内部配置")
	}
	other := defaultInterfaceSettings()
	if current.MQTT.ClientID == other.MQTT.ClientID || current.MQTT.ClientID == current.DeviceID {
		t.Fatal("MQTT Client ID未独立自动随机生成")
	}
}

func TestSimpleConnectionSettingsPasswordScope(t *testing.T) {
	for _, test := range []struct {
		name  string
		edit  func(*ConnectionSettings)
		clear bool
	}{
		{name: "same-endpoint", edit: func(*ConnectionSettings) {}},
		{name: "new-host", edit: func(s *ConnectionSettings) { s.MQTT.Host = "192.0.2.10" }, clear: true},
		{name: "new-port", edit: func(s *ConnectionSettings) { s.MQTT.Port = 2883 }, clear: true},
		{name: "new-account", edit: func(s *ConnectionSettings) { s.MQTT.Username = "new-operator" }, clear: true},
		{name: "new-password", edit: func(s *ConnectionSettings) { s.MQTT.Host = "192.0.2.10"; s.MQTT.Password = "replacement" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			current := defaultInterfaceSettings()
			current.MQTT.BrokerURL, current.MQTT.Username, current.MQTT.Password = "mqtt://127.0.0.1:1883", "operator", "saved-password"
			input := simpleSettingsInput()
			test.edit(&input)
			next, err := simplifyConnectionSettings(current, input)
			if err != nil {
				t.Fatal(err)
			}
			if next.MQTT.ClearPassword != test.clear {
				t.Fatalf("凭据跨地址/账号复用的处理错误：clear=%v want=%v", next.MQTT.ClearPassword, test.clear)
			}
		})
	}
}

func TestSimpleConnectionSettingsPersistAndMaskSecrets(t *testing.T) {
	dir := t.TempDir()
	service := newInterfaceService(NewController(), dir)
	t.Cleanup(service.close)
	input := simpleSettingsInput()
	input.TCP.Token, input.MQTT.Password = "operator-token-12345", "broker-secret"
	if err := service.SaveConnectionSettings(input); err != nil {
		t.Fatal(err)
	}
	firstID := service.GetInterfaceState().Settings.MQTT.ClientID
	input.TCP.Token, input.MQTT.Password = "", ""
	if err := service.SaveConnectionSettings(input); err != nil {
		t.Fatal(err)
	}
	stored, err := loadInterfaceSettings(filepath.Join(dir, "interfaces.json"))
	if err != nil || stored.TCP.Token != "operator-token-12345" || stored.MQTT.Password != "broker-secret" || stored.MQTT.ClientID != firstID {
		t.Fatalf("留空保存没有保留同一目标的身份凭据：%v", err)
	}
	encoded, err := json.Marshal(service.GetInterfaceState())
	if err != nil || strings.Contains(string(encoded), "operator-token-12345") || strings.Contains(string(encoded), "broker-secret") {
		t.Fatal("简化保存后状态包含凭据明文")
	}
	input.MQTT.Username = ""
	if err := service.SaveConnectionSettings(input); err != nil {
		t.Fatal(err)
	}
	stored, err = loadInterfaceSettings(filepath.Join(dir, "interfaces.json"))
	if err != nil || stored.MQTT.Password != "" || service.GetInterfaceState().Settings.MQTT.HasPassword {
		t.Fatal("清除账号后仍沿用了旧Broker密码")
	}
}

func TestSimpleConnectionSettingsRejectInvalidEndpointsWithoutWriting(t *testing.T) {
	service := newInterfaceService(NewController(), t.TempDir())
	t.Cleanup(service.close)
	before, err := os.ReadFile(filepath.Join(service.dir, "interfaces.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"mqtt://broker.example", "user@broker.example", "broker.example/path", "127.0.0.1:1883", "300.1.2.3"} {
		input := simpleSettingsInput()
		input.MQTT.Host = host
		if err := service.SaveConnectionSettings(input); err == nil {
			t.Errorf("接受了带协议、嵌入账号或无效IP的地址：%s", host)
		}
	}
	input := simpleSettingsInput()
	input.TCP.Port = 65536
	if err := service.SaveConnectionSettings(input); err == nil {
		t.Fatal("接受了越界上级端口")
	}
	after, err := os.ReadFile(filepath.Join(service.dir, "interfaces.json"))
	if err != nil || string(before) != string(after) {
		t.Fatal("无效的简化表单覆盖了配置文件")
	}
}

func TestSimpleConnectionSettingsDoNotBypassOutputLock(t *testing.T) {
	service := newInterfaceService(NewController(), t.TempDir())
	t.Cleanup(service.close)
	service.mu.Lock()
	service.run = &ControlRun{ID: "existing-run", Phase: "running"}
	service.mu.Unlock()
	if err := service.SaveConnectionSettings(simpleSettingsInput()); err == nil || !strings.Contains(err.Error(), "关闭") {
		t.Fatalf("输出中仍应用了会断开控制链路的配置：%v", err)
	}
}

func TestSimpleConnectionSettingsMigrateListeningRoleWithoutDialing(t *testing.T) {
	settings := defaultInterfaceSettings()
	settings.TCP.Enabled, settings.TCP.Token = true, "previous-server-token"
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	var previous map[string]any
	if err := json.Unmarshal(encoded, &previous); err != nil {
		t.Fatal(err)
	}
	delete(previous["tcp"].(map[string]any), "mode")
	path := filepath.Join(t.TempDir(), "interfaces.json")
	if err := writeInterfaceJSON(path, previous); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadInterfaceSettings(path)
	if err != nil || loaded.TCP.Mode != "client" || loaded.TCP.Enabled || loaded.TCP.Token != settings.TCP.Token {
		t.Fatalf("把旧监听地址直接当成上报目标启用了：%+v / %v", loaded.TCP, err)
	}
	if err := writeInterfaceJSON(path, settings); err != nil {
		t.Fatal(err)
	}
	loaded, err = loadInterfaceSettings(path)
	if err != nil || !loaded.TCP.Enabled {
		t.Fatalf("已配置主动连接的启用状态没有保留：%v", err)
	}
}
