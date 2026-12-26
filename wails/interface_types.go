package main

import (
	"encoding/json"
	"time"
)

const maxAPIFrameBytes = 256 * 1024

type InterfaceSettings struct {
	DeviceID                 string       `json:"deviceId"`
	HeartbeatIntervalSeconds int          `json:"heartbeatIntervalSeconds"`
	HeartbeatTimeoutSeconds  int          `json:"heartbeatTimeoutSeconds"`
	PollIntervalSeconds      int          `json:"pollIntervalSeconds"`
	TCP                      TCPSettings  `json:"tcp"`
	MQTT                     MQTTSettings `json:"mqtt"`
}

type TCPSettings struct {
	Enabled    bool   `json:"enabled"`
	Mode       string `json:"mode"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Token      string `json:"token,omitempty"`
	HasToken   bool   `json:"hasToken"`
	ClearToken bool   `json:"clearToken,omitempty"`
	MaxClients int    `json:"maxClients"`
	TLS        bool   `json:"tls"`
	CertFile   string `json:"certFile"`
	KeyFile    string `json:"keyFile"`
}

type MQTTSettings struct {
	Enabled          bool   `json:"enabled"`
	BrokerURL        string `json:"brokerUrl"`
	ClientID         string `json:"clientId"`
	Username         string `json:"username"`
	Password         string `json:"password,omitempty"`
	HasPassword      bool   `json:"hasPassword"`
	ClearPassword    bool   `json:"clearPassword,omitempty"`
	TopicPrefix      string `json:"topicPrefix"`
	CAFile           string `json:"caFile"`
	CertFile         string `json:"certFile"`
	KeyFile          string `json:"keyFile"`
	KeepAliveSeconds int    `json:"keepAliveSeconds"`
}

type TransportStatus struct {
	Phase          string `json:"phase"`
	Address        string `json:"address"`
	Message        string `json:"message"`
	ConnectedAt    string `json:"connectedAt"`
	LastReceivedAt string `json:"lastReceivedAt"`
	LastSentAt     string `json:"lastSentAt"`
	ClientCount    int    `json:"clientCount"`
}

type RemoteRequest struct {
	Version   int             `json:"version"`
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	ClientID  string          `json:"clientId"`
	SessionID string          `json:"sessionId"`
	Method    string          `json:"method"`
	ExpiresAt time.Time       `json:"expiresAt,omitzero"`
	Params    json.RawMessage `json:"params"`
}

type APIMessage struct {
	Version     int    `json:"version"`
	Type        string `json:"type"`
	ID          string `json:"id,omitempty"`
	Method      string `json:"method,omitempty"`
	Code        string `json:"code,omitempty"`
	Message     string `json:"message,omitempty"`
	InstanceID  string `json:"instanceId,omitempty"`
	Seq         uint64 `json:"seq,omitempty"`
	Time        string `json:"time,omitempty"`
	OperationID string `json:"operationId,omitempty"`
	RunID       string `json:"runId,omitempty"`
	Event       string `json:"event,omitempty"`
	Data        any    `json:"data,omitempty"`
}

type RemotePeer struct {
	Transport string
	ID        string
	ClientID  string
	Send      func(APIMessage) error
}

type InterfaceLogEntry struct {
	ID        uint64 `json:"id"`
	Time      string `json:"time"`
	Source    string `json:"source"`
	Direction string `json:"direction"`
	ClientID  string `json:"clientId"`
	RequestID string `json:"requestId"`
	RunID     string `json:"runId"`
	Level     string `json:"level"`
	Meaning   string `json:"meaning"`
	Payload   string `json:"payload"`
}

type RemoteCallbacks struct {
	Handle       func(RemotePeer, RemoteRequest) APIMessage
	Disconnected func(transport, peerID, reason string)
	Status       func(transport string, status TransportStatus)
	Record       func(InterfaceLogEntry)
	Snapshot     func() APIMessage
	Subscribe    func() (<-chan APIMessage, func())
}

type ControlClient struct {
	Transport       string `json:"transport"`
	ClientID        string `json:"clientId"`
	SessionID       string `json:"sessionId"`
	ConnectedAt     string `json:"connectedAt"`
	LastHeartbeatAt string `json:"lastHeartbeatAt"`
	ExpiresAt       string `json:"expiresAt"`
	Controls        bool   `json:"controls"`
}

type ControlRun struct {
	ID         string        `json:"id"`
	Phase      string        `json:"phase"`
	Source     string        `json:"source"`
	ClientID   string        `json:"clientId"`
	SessionID  string        `json:"sessionId"`
	Request    OutputRequest `json:"request"`
	Plan       OutputPlan    `json:"plan"`
	Error      string        `json:"error"`
	StartedAt  string        `json:"startedAt"`
	UpdatedAt  string        `json:"updatedAt"`
	DeviceHost string        `json:"deviceHost"`
	DevicePort int           `json:"devicePort"`
}

type InterfaceState struct {
	InstanceID       string              `json:"instanceId"`
	Seq              uint64              `json:"seq"`
	Settings         InterfaceSettings   `json:"settings"`
	TCP              TransportStatus     `json:"tcp"`
	MQTT             TransportStatus     `json:"mqtt"`
	Clients          []ControlClient     `json:"clients"`
	Owner            *ControlClient      `json:"owner"`
	Run              *ControlRun         `json:"run"`
	Device           Snapshot            `json:"device"`
	DeviceFeedbackAt string              `json:"deviceFeedbackAt"`
	Logs             []InterfaceLogEntry `json:"logs"`
	StorageError     string              `json:"storageError"`
}
