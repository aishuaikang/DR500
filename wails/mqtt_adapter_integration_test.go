//go:build integration

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	broker "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
	brokerpackets "github.com/mochi-mqtt/server/v2/packets"
	"go.uber.org/goleak"
)

type mqttTestBroker struct {
	server  *broker.Server
	address string
	once    sync.Once
}

type mqttCaptured struct {
	topic   string
	payload []byte
	qos     byte
	retain  bool
}

func startMQTTTestBroker(t *testing.T, address string, tlsConfig *tls.Config) *mqttTestBroker {
	t.Helper()
	server := broker.New(&broker.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), InlineClient: true,
	})
	if err := server.AddHook(&auth.AllowHook{}, nil); err != nil {
		t.Fatal(err)
	}
	listener := listeners.NewTCP(listeners.Config{ID: "test", Address: address, TLSConfig: tlsConfig})
	if err := server.AddListener(listener); err != nil {
		t.Fatal(err)
	}
	if err := server.Serve(); err != nil {
		t.Fatal(err)
	}
	result := &mqttTestBroker{server: server, address: listener.Address()}
	t.Cleanup(result.close)
	return result
}

func (b *mqttTestBroker) close() {
	b.once.Do(func() { _ = b.server.Close() })
}

func (b *mqttTestBroker) capture(t *testing.T, topic string) <-chan mqttCaptured {
	t.Helper()
	messages := make(chan mqttCaptured, 256)
	err := b.server.Subscribe(topic, 1, func(_ *broker.Client, _ brokerpackets.Subscription, packet brokerpackets.Packet) {
		captured := mqttCaptured{
			topic: packet.TopicName, payload: append([]byte(nil), packet.Payload...),
			qos: packet.FixedHeader.Qos, retain: packet.FixedHeader.Retain,
		}
		select {
		case messages <- captured:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return messages
}

func mqttWaitCaptured(
	t *testing.T,
	messages <-chan mqttCaptured,
	match func(mqttCaptured) bool,
) mqttCaptured {
	t.Helper()
	timeout := time.NewTimer(8 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case message := <-messages:
			if match(message) {
				return message
			}
		case <-timeout.C:
			t.Fatal("等待 MQTT Broker 消息超时")
			return mqttCaptured{}
		}
	}
}

func mqttWaitValue[T any](t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(8 * time.Second):
		t.Fatal("等待 MQTT 回调超时")
		var zero T
		return zero
	}
}

func mqttPublishRequest(
	t *testing.T,
	b *mqttTestBroker,
	topic string,
	request RemoteRequest,
	retained bool,
) {
	t.Helper()
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.server.Publish(topic, payload, retained, 1); err != nil {
		t.Fatal(err)
	}
}

func mqttResponse(t *testing.T, messages <-chan mqttCaptured, topic, id string) APIMessage {
	t.Helper()
	var response APIMessage
	mqttWaitCaptured(t, messages, func(message mqttCaptured) bool {
		if message.topic != topic || json.Unmarshal(message.payload, &response) != nil {
			return false
		}
		return response.ID == id
	})
	return response
}

func TestMQTTBrokerRoundTripIsolationAndHeartbeat(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	b := startMQTTTestBroker(t, "127.0.0.1:0", nil)
	base := "dr500/v1/device-01"
	messages := b.capture(t, base+"/#")
	events := make(chan APIMessage, 32)
	connected := make(chan struct{}, 8)
	calls := make(chan RemoteRequest, 32)
	peers := make(chan RemotePeer, 32)
	var recordsMu sync.Mutex
	records := []InterfaceLogEntry{}
	var unsubscribed atomic.Int32
	adapter, err := NewMQTTAdapter(
		MQTTSettings{Enabled: true, BrokerURL: "mqtt://" + b.address},
		"device-01",
		RemoteCallbacks{
			Handle: func(peer RemotePeer, request RemoteRequest) APIMessage {
				calls <- request
				peers <- peer
				return APIMessage{Version: 1, Type: "response", ID: request.ID, Code: "OK"}
			},
			Status: func(_ string, status TransportStatus) {
				if status.Phase == "connected" {
					select {
					case connected <- struct{}{}:
					default:
					}
				}
			},
			Snapshot: func() APIMessage {
				return APIMessage{
					Version: 1, Type: "event", Event: "state.changed",
					InstanceID: "instance-01", Seq: 10, Data: map[string]string{"phase": "idle"},
				}
			},
			Subscribe: func() (<-chan APIMessage, func()) {
				return events, func() { unsubscribed.Add(1) }
			},
			Record: func(entry InterfaceLogEntry) {
				recordsMu.Lock()
				records = append(records, entry)
				recordsMu.Unlock()
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	if err := adapter.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	mqttWaitValue(t, connected)
	request := RemoteRequest{
		Version: 1, Type: "request", ID: "query-01", ClientID: "platform-01",
		Method: "state.get", Params: json.RawMessage("{}"), ExpiresAt: time.Now().Add(time.Minute),
	}
	mqttPublishRequest(t, b, base+"/clients/platform-01/request", request, false)
	reply := mqttResponse(t, messages, base+"/clients/platform-01/response", request.ID)
	if reply.Code != "OK" {
		t.Fatalf("query failed: %+v", reply)
	}
	mqttWaitValue(t, calls)
	peer := mqttWaitValue(t, peers)
	if peer.Transport != "mqtt" || peer.ClientID != request.ClientID || !strings.HasPrefix(peer.ID, "mqtt/1/") {
		t.Fatalf("wrong peer identity: %+v", peer)
	}
	request.ID, request.Method = "heart-01", "session.heartbeat"
	mqttPublishRequest(t, b, base+"/clients/platform-01/heartbeat", request, false)
	reply = mqttResponse(t, messages, base+"/clients/platform-01/heartbeat_ack", request.ID)
	if reply.Code != "OK" {
		t.Fatalf("heartbeat failed: %+v", reply)
	}
	mqttWaitValue(t, calls)
	mqttWaitValue(t, peers)

	for _, test := range []struct {
		name      string
		clientID  string
		retained  bool
		expiresAt time.Time
		code      string
	}{
		{name: "identity", clientID: "platform-02", expiresAt: time.Now().Add(time.Minute), code: "UNAUTHENTICATED"},
		{name: "retained", clientID: "platform-01", retained: true, code: "RETAINED_REQUEST"},
		{name: "expired", clientID: "platform-01", expiresAt: time.Now().Add(-time.Second), code: "EXPIRED"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request.ID, request.Method = test.name, "output.start"
			request.ClientID, request.ExpiresAt = test.clientID, test.expiresAt
			mqttPublishRequest(t, b, base+"/clients/platform-01/request", request, test.retained)
			reply := mqttResponse(t, messages, base+"/clients/platform-01/response", request.ID)
			if reply.Code != test.code {
				t.Fatalf("rejection = %+v; want %s", reply, test.code)
			}
			select {
			case got := <-calls:
				t.Fatalf("rejected request reached control handler: %+v", got)
			default:
			}
		})
	}

	request.ID, request.Method, request.ClientID = "other-device", "state.get", "platform-01"
	request.ExpiresAt = time.Now().Add(time.Minute)
	mqttPublishRequest(t, b, "dr500/v1/other-device/clients/platform-01/request", request, false)
	request.ID = "nested"
	mqttPublishRequest(t, b, base+"/clients/platform-01/nested/request", request, false)
	request.ID = "barrier"
	mqttPublishRequest(t, b, base+"/clients/platform-01/request", request, false)
	mqttResponse(t, messages, base+"/clients/platform-01/response", request.ID)
	if got := mqttWaitValue(t, calls); got.ID != "barrier" {
		t.Fatalf("unrelated topic reached control handler: %+v", got)
	}
	mqttWaitValue(t, peers)

	for _, seq := range []uint64{11, 9, 12} {
		events <- APIMessage{
			Version: 1, Type: "event", Event: "state.changed", InstanceID: "instance-01", Seq: seq,
			Data: map[string]uint64{"revision": seq},
		}
	}
	mqttWaitCaptured(t, messages, func(message mqttCaptured) bool {
		if message.topic != base+"/state" {
			return false
		}
		var state APIMessage
		if err := json.Unmarshal(message.payload, &state); err != nil {
			t.Fatal(err)
		}
		if state.Seq == 9 {
			t.Fatal("old state overwrote newer state")
		}
		return state.Seq == 12
	})
	adapter.Close()
	if unsubscribed.Load() != 1 {
		t.Fatalf("event subscription closed %d times", unsubscribed.Load())
	}
	mqttWaitCaptured(t, messages, func(message mqttCaptured) bool {
		return message.topic == base+"/availability" && strings.Contains(string(message.payload), "\"online\":false")
	})
	recordsMu.Lock()
	defer recordsMu.Unlock()
	if len(records) == 0 {
		t.Fatal("no readable MQTT activity recorded")
	}
}

func TestMQTTBrokerReconnectInvalidatesOldPeer(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	b := startMQTTTestBroker(t, "127.0.0.1:0", nil)
	address := b.address
	base := "dr500/v1/device-02"
	messages := b.capture(t, base+"/#")
	connected := make(chan struct{}, 8)
	disconnected := make(chan string, 8)
	peers := make(chan RemotePeer, 8)
	var calls atomic.Int32
	var sequence atomic.Uint64
	var statusMu sync.Mutex
	lastConnectedAt := ""
	sequence.Store(5)
	adapter, err := NewMQTTAdapter(
		MQTTSettings{Enabled: true, BrokerURL: "mqtt://" + address},
		"device-02",
		RemoteCallbacks{
			Handle: func(peer RemotePeer, request RemoteRequest) APIMessage {
				calls.Add(1)
				peers <- peer
				return APIMessage{Version: 1, Type: "response", ID: request.ID, Code: "OK"}
			},
			Disconnected: func(_ string, peerID, _ string) { disconnected <- peerID },
			Status: func(_ string, status TransportStatus) {
				statusMu.Lock()
				defer statusMu.Unlock()
				if status.Phase == "connected" && status.ConnectedAt != lastConnectedAt {
					lastConnectedAt = status.ConnectedAt
					select {
					case connected <- struct{}{}:
					default:
					}
				}
			},
			Snapshot: func() APIMessage {
				return APIMessage{Version: 1, Type: "event", Event: "state.changed", InstanceID: "instance", Seq: sequence.Load()}
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	if err := adapter.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	mqttWaitValue(t, connected)
	request := RemoteRequest{
		Version: 1, Type: "request", ClientID: "platform-01", ID: "first", Method: "session.open",
		Params: json.RawMessage("{}"), ExpiresAt: time.Now().Add(time.Minute),
	}
	mqttPublishRequest(t, b, base+"/clients/platform-01/request", request, false)
	mqttResponse(t, messages, base+"/clients/platform-01/response", request.ID)
	oldPeer := mqttWaitValue(t, peers)
	b.close()
	if got := mqttWaitValue(t, disconnected); got != oldPeer.ID {
		t.Fatalf("disconnect for %s; want %s", got, oldPeer.ID)
	}
	sequence.Store(20)
	restarted := startMQTTTestBroker(t, address, nil)
	newMessages := restarted.capture(t, base+"/#")
	request.ID, request.Method = "stale-retained-start", "output.start"
	mqttPublishRequest(t, restarted, base+"/clients/platform-01/request", request, true)
	mqttWaitValue(t, connected)
	mqttWaitCaptured(t, newMessages, func(message mqttCaptured) bool {
		var snapshot APIMessage
		return message.topic == base+"/state" &&
			json.Unmarshal(message.payload, &snapshot) == nil && snapshot.Seq == 20
	})
	if err := oldPeer.Send(APIMessage{Version: 1, Type: "result", ID: "late-result"}); err == nil {
		t.Fatal("old peer sent a result through a new connection")
	}
	request.ID, request.Method = "new-session", "session.open"
	mqttPublishRequest(t, restarted, base+"/clients/platform-01/request", request, false)
	mqttResponse(t, newMessages, base+"/clients/platform-01/response", request.ID)
	newPeer := mqttWaitValue(t, peers)
	if newPeer.ID == oldPeer.ID {
		t.Fatalf("peer identity survived reconnect: %s", newPeer.ID)
	}
	if calls.Load() != 2 {
		t.Fatalf("reconnect replayed a retained or old command: %d calls", calls.Load())
	}
	adapter.Close()
	if got := mqttWaitValue(t, disconnected); got != newPeer.ID {
		t.Fatalf("shutdown did not invalidate new peer: %s", got)
	}
}

func mqttTestCertificates(t *testing.T) (tls.Certificate, string, string, string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "MQTT test"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		IsCA:        true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certificate, certFile, certFile, keyFile
}

func TestMQTTBrokerTLSValidatesCertificateAndClientCertificate(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	certificate, caFile, certFile, keyFile := mqttTestCertificates(t)
	clientCAs := x509.NewCertPool()
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	clientCAs.AppendCertsFromPEM(caPEM)
	b := startMQTTTestBroker(t, "127.0.0.1:0", &tls.Config{
		MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clientCAs,
	})
	connected := make(chan struct{}, 8)
	adapter, err := NewMQTTAdapter(
		MQTTSettings{
			Enabled: true, BrokerURL: "mqtts://" + b.address, CAFile: caFile,
			CertFile: certFile, KeyFile: keyFile,
		},
		"tls-device",
		RemoteCallbacks{Status: func(_ string, status TransportStatus) {
			if status.Phase == "connected" {
				select {
				case connected <- struct{}{}:
				default:
				}
			}
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	if err := adapter.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	mqttWaitValue(t, connected)
	adapter.Close()

	failed := make(chan struct{}, 8)
	untrusted, err := NewMQTTAdapter(
		MQTTSettings{Enabled: true, BrokerURL: "mqtts://" + b.address},
		"untrusted-device",
		RemoteCallbacks{Status: func(_ string, status TransportStatus) {
			if status.Phase == "connected" {
				t.Error("untrusted certificate was accepted")
			}
			if status.Phase == "reconnecting" {
				select {
				case failed <- struct{}{}:
				default:
				}
			}
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(untrusted.Close)
	if err := untrusted.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	mqttWaitValue(t, failed)
	untrusted.Close()
}

func TestMQTTParentCancellationClosesSession(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	b := startMQTTTestBroker(t, "127.0.0.1:0", nil)
	base := "dr500/v1/cancel-device"
	messages := b.capture(t, base+"/#")
	connected := make(chan struct{}, 8)
	disconnected := make(chan string, 8)
	peers := make(chan RemotePeer, 8)
	events := make(chan APIMessage)
	var unsubscribed atomic.Int32
	adapter, err := NewMQTTAdapter(
		MQTTSettings{Enabled: true, BrokerURL: "mqtt://" + b.address},
		"cancel-device",
		RemoteCallbacks{
			Handle: func(peer RemotePeer, request RemoteRequest) APIMessage {
				peers <- peer
				return APIMessage{Version: 1, Type: "response", ID: request.ID, Code: "OK"}
			},
			Disconnected: func(_ string, peerID, _ string) { disconnected <- peerID },
			Status: func(_ string, status TransportStatus) {
				if status.Phase == "connected" {
					select {
					case connected <- struct{}{}:
					default:
					}
				}
			},
			Subscribe: func() (<-chan APIMessage, func()) {
				return events, func() { unsubscribed.Add(1) }
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if err := adapter.Start(ctx); err != nil {
		t.Fatal(err)
	}
	mqttWaitValue(t, connected)
	request := RemoteRequest{
		Version: 1, Type: "request", ID: "open", ClientID: "platform-01",
		Method: "session.open", Params: json.RawMessage("{}"),
	}
	mqttPublishRequest(t, b, base+"/clients/platform-01/request", request, false)
	mqttResponse(t, messages, base+"/clients/platform-01/response", request.ID)
	peer := mqttWaitValue(t, peers)
	cancel()
	if got := mqttWaitValue(t, disconnected); got != peer.ID {
		t.Fatalf("wrong disconnected peer: %s", got)
	}
	adapter.Close()
	select {
	case duplicate := <-disconnected:
		t.Fatalf("peer disconnected twice: %s", duplicate)
	default:
	}
	if unsubscribed.Load() != 1 {
		t.Fatalf("event subscription not released: %d", unsubscribed.Load())
	}
}

func TestMQTTBrokerSubscriptionPushesDoNotCreateTransportAudit(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	b := startMQTTTestBroker(t, "127.0.0.1:0", nil)
	base := "dr500/v1/audit-device"
	messages := b.capture(t, base+"/#")
	connected := make(chan struct{}, 8)
	peers := make(chan RemotePeer, 8)
	audits := make(chan InterfaceLogEntry, 32)
	adapter, err := NewMQTTAdapter(
		MQTTSettings{Enabled: true, BrokerURL: "mqtt://" + b.address},
		"audit-device",
		RemoteCallbacks{
			Handle: func(peer RemotePeer, request RemoteRequest) APIMessage {
				peers <- peer
				return APIMessage{Version: 1, Type: "response", ID: request.ID, Code: "OK"}
			},
			Status: func(_ string, status TransportStatus) {
				if status.Phase == "connected" {
					select {
					case connected <- struct{}{}:
					default:
					}
				}
			},
			Record: func(entry InterfaceLogEntry) {
				if entry.Direction == "TX" {
					audits <- entry
				}
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	if err := adapter.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	mqttWaitValue(t, connected)
	request := RemoteRequest{
		Version: 1, Type: "request", ID: "initial", ClientID: "observer", Method: "state.get",
		Params: json.RawMessage("{}"), ExpiresAt: time.Now().Add(time.Minute),
	}
	mqttPublishRequest(t, b, base+"/clients/observer/request", request, false)
	mqttResponse(t, messages, base+"/clients/observer/response", request.ID)
	peer := mqttWaitValue(t, peers)
	mqttWaitValue(t, audits)
	for _, event := range []string{"state.changed", "log"} {
		if err := peer.Send(APIMessage{Version: 1, Type: "event", Event: event, ID: event}); err != nil {
			t.Fatal(err)
		}
	}
	// This ordinary reply follows both subscription pushes in the same FIFO.
	// Its audit is a deterministic barrier after publication of both events.
	if err := peer.Send(APIMessage{Version: 1, Type: "response", ID: "barrier", Code: "OK"}); err != nil {
		t.Fatal(err)
	}
	mqttResponse(t, messages, base+"/clients/observer/response", "barrier")
	entry := mqttWaitValue(t, audits)
	var audited APIMessage
	if err := json.Unmarshal([]byte(entry.Payload), &audited); err != nil {
		t.Fatal(err)
	}
	if audited.ID != "barrier" || audited.Type != "response" {
		t.Fatalf("订阅推送产生了可再次触发订阅的审计记录：%s", entry.Payload)
	}
	select {
	case extra := <-audits:
		t.Fatalf("订阅事件额外产生了审计记录：%+v", extra)
	default:
	}
}
