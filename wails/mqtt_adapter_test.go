package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMQTTConfigurationValidation(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{name: "plain_default", url: "mqtt://127.0.0.1", want: "mqtt://127.0.0.1:1883"},
		{name: "tls_default", url: "mqtts://broker.example", want: "mqtts://broker.example:8883"},
		{name: "explicit", url: "mqtt://broker.example:1884/", want: "mqtt://broker.example:1884"},
		{name: "ipv6", url: "mqtt://[::1]", want: "mqtt://[::1]:1883"},
		{name: "wrong_scheme", url: "http://broker.example"},
		{name: "url_credentials", url: "mqtt://user:password@broker.example"},
		{name: "topic_path", url: "mqtt://broker.example/commands"},
		{name: "query", url: "mqtt://broker.example?password=secret"},
		{name: "zero_port", url: "mqtt://broker.example:0"},
		{name: "large_port", url: "mqtt://broker.example:65536"},
		{name: "empty", url: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := mqttBrokerURL(test.url)
			if test.want == "" {
				if err == nil {
					t.Fatalf("invalid Broker address accepted: %s", test.url)
				}
				return
			}
			if err != nil || got.String() != test.want {
				t.Fatalf("Broker address = %v, %v; want %s", got, err, test.want)
			}
		})
	}
}

func TestMQTTTopicIsolationAndTLSConfiguration(t *testing.T) {
	adapter, err := NewMQTTAdapter(MQTTSettings{}, "device-01", RemoteCallbacks{})
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range []string{
		"dr500/v1/other/clients/platform-01/request",
		"dr500/v1/device-01/clients/platform-01/request/extra",
		"dr500/v1/device-01/clients/+/request",
		"dr500/v1/device-01/clients/a/b/request",
		"dr500/v1/device-01/clients/platform-01/response",
	} {
		if _, _, ok := adapter.clientTopic(topic); ok {
			t.Fatalf("unrelated or invalid topic accepted: %s", topic)
		}
	}
	client, kind, ok := adapter.clientTopic("dr500/v1/device-01/clients/platform-01/heartbeat")
	if !ok || client != "platform-01" || kind != "heartbeat" {
		t.Fatalf("heartbeat route = %s %s %v", client, kind, ok)
	}
	for _, settings := range []MQTTSettings{
		{Enabled: true, BrokerURL: "mqtt://localhost", CAFile: "/missing"},
		{Enabled: true, BrokerURL: "mqtts://localhost", CAFile: "/missing"},
		{Enabled: true, BrokerURL: "mqtts://localhost", CertFile: "/missing"},
		{TopicPrefix: "dr500/+/control"},
		{KeepAliveSeconds: 65536},
	} {
		if _, err := NewMQTTAdapter(settings, "device-01", RemoteCallbacks{}); err == nil {
			t.Fatalf("invalid configuration accepted: %+v", settings)
		}
	}
}

func TestMQTTDisabledLifecycle(t *testing.T) {
	var mu sync.Mutex
	phases := []string{}
	adapter, err := NewMQTTAdapter(MQTTSettings{}, "device-01", RemoteCallbacks{
		Status: func(_ string, status TransportStatus) {
			mu.Lock()
			phases = append(phases, status.Phase)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	adapter.Close()
	adapter.Close()
	if err := adapter.Start(context.Background()); err == nil {
		t.Fatal("closed adapter restarted")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(phases) == 0 || phases[len(phases)-1] != "disabled" {
		t.Fatalf("unexpected phases: %v", phases)
	}
}

func TestMQTTLogPayloadRedactsCredentials(t *testing.T) {
	input := []byte(`{"params":{"password":"p-one","token":"t-two","nested":[{"authToken":"a-three"}]},"value":42}`)
	got := mqttLogPayload(input)
	for _, secret := range []string{"p-one", "t-two", "a-three"} {
		if strings.Contains(got, secret) {
			t.Fatalf("credential leaked: %s", got)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(got), &decoded); err != nil || decoded["value"] != float64(42) {
		t.Fatalf("redaction damaged non-secret content: %s", got)
	}
	if got := mqttLogPayload([]byte("password=secret")); got != "" {
		t.Fatalf("malformed sensitive input logged: %q", got)
	}
}

func TestMQTTReconnectBackoffBounds(t *testing.T) {
	if got := mqttReconnectBackoff(0); got != 0 {
		t.Fatalf("initial connection delayed by %v", got)
	}
	for attempt := 1; attempt < 100; attempt++ {
		for range 10 {
			got := mqttReconnectBackoff(attempt)
			if got < time.Second || got > 30*time.Second {
				t.Fatalf("backoff %d outside bounds: %v", attempt, got)
			}
		}
	}
}

func TestMQTTStalePeerCannotPublishAfterReconnect(t *testing.T) {
	adapter, err := NewMQTTAdapter(MQTTSettings{}, "device-01", RemoteCallbacks{})
	if err != nil {
		t.Fatal(err)
	}
	adapter.online, adapter.ready, adapter.generation = true, true, 2
	message := APIMessage{Version: 1, Type: "result", ID: "request-01"}
	if err := adapter.sendReply(1, "platform-01", "response", message); err == nil {
		t.Fatal("old generation result entered new connection")
	}
	select {
	case publication := <-adapter.critical:
		t.Fatalf("old result queued: %+v", publication)
	default:
	}
	if err := adapter.sendReply(2, "platform-01", "response", message); err != nil {
		t.Fatal(err)
	}
	got := <-adapter.critical
	if got.topic != "dr500/v1/device-01/clients/platform-01/response" || got.qos != 1 || got.retain {
		t.Fatalf("bad response route: %+v", got)
	}
}

func TestMQTTAlreadyQueuedResponseIsNotSentTwice(t *testing.T) {
	adapter, err := NewMQTTAdapter(MQTTSettings{}, "device-01", RemoteCallbacks{
		Handle: func(peer RemotePeer, request RemoteRequest) APIMessage {
			if err := peer.Send(APIMessage{
				Version: 1, Type: "response", ID: request.ID, Method: request.Method, Code: "OK",
			}); err != nil {
				t.Fatal(err)
			}
			return APIMessage{}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	adapter.online, adapter.ready, adapter.generation = true, true, 1
	adapter.handleIncoming(mqttIncoming{
		generation: 1, topic: "dr500/v1/device-01/clients/platform-01/request",
		payload: []byte(`{"version":1,"type":"request","id":"subscribe","clientId":"platform-01","method":"events.subscribe","params":{}}`),
	})
	if len(adapter.critical) != 1 {
		t.Fatalf("queued response sent %d times", len(adapter.critical))
	}
}
