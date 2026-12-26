package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var interfaceIdentity = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func interfaceID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		panic("无法生成安全的会话编号: " + err.Error())
	}
	return hex.EncodeToString(value[:])
}

func defaultInterfaceSettings() InterfaceSettings {
	id := "dr500-" + interfaceID()[:12]
	return InterfaceSettings{
		DeviceID:                 id,
		HeartbeatIntervalSeconds: 2,
		HeartbeatTimeoutSeconds:  6,
		PollIntervalSeconds:      5,
		TCP:                      TCPSettings{Mode: "client", Host: "127.0.0.1", Port: 9000, MaxClients: 1},
		MQTT:                     MQTTSettings{ClientID: randomMQTTClientID(), TopicPrefix: "dr500/v1", KeepAliveSeconds: 30},
	}
}

func publicInterfaceSettings(settings InterfaceSettings) InterfaceSettings {
	settings.TCP.HasToken = settings.TCP.Token != ""
	settings.MQTT.HasPassword = settings.MQTT.Password != ""
	settings.TCP.Token = ""
	settings.MQTT.Password = ""
	settings.TCP.ClearToken = false
	settings.MQTT.ClearPassword = false
	return settings
}

func validateInterfaceSettings(settings InterfaceSettings) error {
	if !interfaceIdentity.MatchString(settings.DeviceID) {
		return errors.New("设备标识只能包含1～64位字母、数字、下划线或连字符")
	}
	if settings.HeartbeatIntervalSeconds < 1 || settings.HeartbeatIntervalSeconds > 60 {
		return errors.New("控制心跳周期必须在1～60秒之间")
	}
	minimumTimeout := settings.HeartbeatIntervalSeconds * 3
	if settings.HeartbeatTimeoutSeconds < minimumTimeout || settings.HeartbeatTimeoutSeconds > 300 {
		return fmt.Errorf("控制心跳超时必须至少为%d秒且不超过300秒", minimumTimeout)
	}
	if settings.PollIntervalSeconds < 1 || settings.PollIntervalSeconds > 300 {
		return errors.New("设备状态查询间隔必须在1～300秒之间")
	}
	if settings.TCP.Port < 1 || settings.TCP.Port > 65535 {
		return errors.New("TCP端口必须在1～65535之间")
	}
	if _, err := connectionHost(settings.TCP.Host); err != nil {
		return fmt.Errorf("上级IP或主机名无效：%w", err)
	}
	if settings.TCP.MaxClients < 1 || settings.TCP.MaxClients > 64 {
		return errors.New("TCP最大客户端数必须在1～64之间")
	}
	if settings.TCP.Enabled && len(settings.TCP.Token) < 16 {
		return errors.New("启用TCP接口前，请设置至少16个字符的访问口令")
	}
	if settings.TCP.Enabled && settings.TCP.TLS {
		return errors.New("当前TCP主动连接使用普通TCP，不使用TLS证书")
	}
	if !settings.MQTT.Enabled {
		return nil
	}
	broker, err := url.Parse(settings.MQTT.BrokerURL)
	if err != nil || broker.Hostname() == "" {
		return errors.New("请输入有效的MQTT Broker地址")
	}
	if broker.Scheme != "mqtt" && broker.Scheme != "mqtts" {
		return errors.New("MQTT地址必须以mqtt://或mqtts://开头")
	}
	if broker.User != nil {
		return errors.New("请在用户名和密码字段填写凭据，不要放入Broker地址")
	}
	if settings.MQTT.ClientID == "" || len(settings.MQTT.ClientID) > 128 {
		return errors.New("MQTT Client ID不能为空且不能超过128个字符")
	}
	prefix := strings.Trim(settings.MQTT.TopicPrefix, "/")
	if prefix == "" || strings.ContainsAny(prefix, "+#\x00") {
		return errors.New("MQTT主题前缀不能为空或包含通配符")
	}
	if settings.MQTT.KeepAliveSeconds < 5 || settings.MQTT.KeepAliveSeconds > 300 {
		return errors.New("MQTT Broker保活周期必须在5～300秒之间")
	}
	return nil
}

func loadInterfaceSettings(path string) (InterfaceSettings, error) {
	settings := defaultInterfaceSettings()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return settings, fmt.Errorf("接口配置无法解析：%w", err)
	}
	// A former listening address is not an approved reporting destination.
	var previous struct {
		TCP struct {
			Mode string `json:"mode"`
		} `json:"tcp"`
	}
	if err := json.Unmarshal(data, &previous); err != nil {
		return settings, err
	}
	if previous.TCP.Mode != "client" {
		settings.TCP.Enabled = false
	}
	settings.TCP.Mode = "client"
	if settings.MQTT.ClientID == "" {
		settings.MQTT.ClientID = randomMQTTClientID()
	}
	return settings, validateInterfaceSettings(settings)
}

func writeInterfaceJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".dr500-*.tmp")
	if err != nil {
		return err
	}
	temp := file.Name()
	defer os.Remove(temp)
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		return err
	}
	// Windows cannot FlushFileBuffers on a directory handle. The temporary
	// file has already been flushed before the atomic replacement.
	if runtime.GOOS == "windows" {
		return nil
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
