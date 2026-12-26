package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// ConnectionSettings contains only the fields operators need to connect.
// Protocol identifiers, routing topics and timing remain managed by the service.
type ConnectionSettings struct {
	TCP  TCPConnectionSettings  `json:"tcp"`
	MQTT MQTTConnectionSettings `json:"mqtt"`
}

type TCPConnectionSettings struct {
	Enabled    bool   `json:"enabled"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Token      string `json:"token"`
	ClearToken bool   `json:"clearToken,omitempty"`
}

type MQTTConnectionSettings struct {
	Enabled       bool   `json:"enabled"`
	Host          string `json:"host"`
	Port          int    `json:"port"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	ClearPassword bool   `json:"clearPassword,omitempty"`
}

func randomMQTTClientID() string { return "dr500-" + interfaceID() }

func connectionHost(value string) (string, error) {
	host := strings.TrimSpace(value)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if parsed := net.ParseIP(host); parsed != nil {
		return parsed.String(), nil
	}
	if host == "" || len(host) > 253 {
		return "", errors.New("请填写IP或主机名")
	}
	labels := strings.Split(strings.TrimSuffix(host, "."), ".")
	allNumeric := len(labels) == 4
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("只需填写IP或主机名，不要填写协议头、端口或路径")
		}
		for _, char := range label {
			digit := char >= '0' && char <= '9'
			letter := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
			if !digit {
				allNumeric = false
			}
			if !digit && !letter && char != '-' {
				return "", errors.New("只需填写IP或主机名，不要填写协议头、端口或路径")
			}
		}
	}
	if allNumeric {
		return "", errors.New("IPv4地址无效")
	}
	return strings.ToLower(host), nil
}

func brokerEndpoint(address string) (string, int) {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Hostname() == "" {
		return "", 0
	}
	port := 1883
	if parsed.Scheme == "mqtts" {
		port = 8883
	}
	if parsed.Port() != "" {
		value, err := strconv.Atoi(parsed.Port())
		if err != nil {
			return "", 0
		}
		port = value
	}
	host, err := connectionHost(parsed.Hostname())
	if err != nil {
		return "", 0
	}
	return host, port
}

func simplifyConnectionSettings(current InterfaceSettings, input ConnectionSettings) (InterfaceSettings, error) {
	next := current
	tcpHost, err := connectionHost(input.TCP.Host)
	if err != nil {
		if input.TCP.Enabled || strings.TrimSpace(input.TCP.Host) != "" {
			return next, fmt.Errorf("上级IP：%w", err)
		}
		tcpHost = "127.0.0.1"
	}
	tcpPort := input.TCP.Port
	if !input.TCP.Enabled && tcpPort == 0 {
		tcpPort = 9000
	}
	if tcpPort < 1 || tcpPort > 65535 {
		return next, errors.New("上级端口必须在1～65535之间")
	}
	next.TCP.Enabled, next.TCP.Mode = input.TCP.Enabled, "client"
	next.TCP.Host, next.TCP.Port = tcpHost, tcpPort
	next.TCP.Token, next.TCP.ClearToken = input.TCP.Token, input.TCP.ClearToken
	next.TCP.MaxClients, next.TCP.TLS = 1, false
	next.TCP.CertFile, next.TCP.KeyFile = "", ""

	mqttHost, err := connectionHost(input.MQTT.Host)
	if err != nil && (input.MQTT.Enabled || strings.TrimSpace(input.MQTT.Host) != "") {
		return next, fmt.Errorf("Broker IP：%w", err)
	}
	mqttPort := input.MQTT.Port
	if !input.MQTT.Enabled && mqttPort == 0 {
		mqttPort = 1883
	}
	if mqttPort < 1 || mqttPort > 65535 {
		return next, errors.New("Broker端口必须在1～65535之间")
	}
	oldHost, oldPort := brokerEndpoint(current.MQTT.BrokerURL)
	username := strings.TrimSpace(input.MQTT.Username)
	changed := mqttHost != oldHost || mqttPort != oldPort || username != current.MQTT.Username
	next.MQTT.Enabled = input.MQTT.Enabled
	next.MQTT.BrokerURL = ""
	if mqttHost != "" {
		endpoint := url.URL{Scheme: "mqtt", Host: net.JoinHostPort(mqttHost, strconv.Itoa(mqttPort))}
		next.MQTT.BrokerURL = endpoint.String()
	}
	next.MQTT.Username, next.MQTT.Password = username, input.MQTT.Password
	next.MQTT.ClearPassword = input.MQTT.ClearPassword || changed && input.MQTT.Password == ""
	next.MQTT.CAFile, next.MQTT.CertFile, next.MQTT.KeyFile = "", "", ""
	if next.MQTT.ClientID == "" {
		next.MQTT.ClientID = randomMQTTClientID()
	}
	if next.MQTT.TopicPrefix == "" {
		next.MQTT.TopicPrefix = "dr500/v1"
	}
	if next.MQTT.KeepAliveSeconds == 0 {
		next.MQTT.KeepAliveSeconds = 30
	}
	return next, nil
}

func (s *InterfaceService) SaveConnectionSettings(input ConnectionSettings) error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	current := s.settings
	s.mu.Unlock()
	settings, err := simplifyConnectionSettings(current, input)
	if err != nil {
		return err
	}
	return s.saveInterfaceSettings(settings)
}
