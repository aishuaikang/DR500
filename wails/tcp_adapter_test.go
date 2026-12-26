//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type tcpAdapterTestOptions struct {
	Settings  TCPSettings
	Timeout   time.Duration
	Parent    context.Context
	Callbacks RemoteCallbacks
}

func startTCPTestAdapter(t *testing.T, options tcpAdapterTestOptions) *TCPAdapter {
	t.Helper()
	settings := options.Settings
	if settings.Host == "" {
		settings.Host = "127.0.0.1"
	}
	if settings.MaxClients == 0 {
		settings.MaxClients = 8
	}
	parent := options.Parent
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	timeout := options.Timeout
	if timeout == 0 {
		timeout = 2 * time.Second
	}
	callbacks := options.Callbacks
	if callbacks.Handle == nil {
		callbacks.Handle = func(_ RemotePeer, request RemoteRequest) APIMessage {
			return APIMessage{Version: 1, Type: "response", ID: request.ID, Method: request.Method, Code: "OK"}
		}
	}
	adapter := NewTCPAdapter(settings, timeout, callbacks)
	if err := adapter.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		assertTCPTestClosed(t, adapter)
	})
	return adapter
}

func assertTCPTestClosed(t *testing.T, adapter *TCPAdapter) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		adapter.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Error("TCP关闭没有回收监听、读取、写入与取消线程")
	}
}

func dialTCPTestAdapter(t *testing.T, adapter *TCPAdapter) net.Conn {
	t.Helper()
	connection, err := net.DialTimeout("tcp", adapter.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	return connection
}

func encodeTCPTestRequest(t *testing.T, request RemoteRequest) []byte {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	frame := make([]byte, len(body)+4)
	binary.BigEndian.PutUint32(frame, uint32(len(body)))
	copy(frame[4:], body)
	return frame
}

func writeTCPTestBytes(t *testing.T, connection net.Conn, frame []byte) {
	t.Helper()
	if err := connection.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for len(frame) > 0 {
		count, err := connection.Write(frame)
		if err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			t.Fatal("写入没有进展")
		}
		frame = frame[count:]
	}
}

func readTCPTestMessage(t *testing.T, connection net.Conn) APIMessage {
	t.Helper()
	if err := connection.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 4)
	if _, err := io.ReadFull(connection, header); err != nil {
		t.Fatal(err)
	}
	length := binary.BigEndian.Uint32(header)
	if length == 0 || length > maxAPIFrameBytes {
		t.Fatalf("应答长度不合法：%d", length)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(connection, body); err != nil {
		t.Fatal(err)
	}
	var message APIMessage
	if err := json.Unmarshal(body, &message); err != nil {
		t.Fatal(err)
	}
	return message
}

func expectTCPTestEOF(t *testing.T, connection net.Conn) {
	t.Helper()
	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var first [1]byte
	count, err := connection.Read(first[:])
	if count != 0 || err == nil {
		t.Fatalf("连接没有关闭，读取 %d 字节，错误 %v", count, err)
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		t.Fatal("服务器没有及时关闭连接")
	}
}

func tcpTestRequest(id, method string) RemoteRequest {
	return RemoteRequest{
		Version: 1, Type: "request", ID: id, ClientID: "平台01", Method: method,
		Params: json.RawMessage(`{"text":"中文"}`),
	}
}

func TestTCPAdapterFramingAndEmptyResponse(t *testing.T) {
	var calls atomic.Int32
	adapter := startTCPTestAdapter(t, tcpAdapterTestOptions{
		Callbacks: RemoteCallbacks{Handle: func(peer RemotePeer, request RemoteRequest) APIMessage {
			calls.Add(1)
			if peer.Transport != "tcp" || peer.ID == "" {
				t.Error("上级连接来源未传给协调层")
			}
			reply := APIMessage{Version: 1, Type: "response", ID: request.ID, Method: request.Method, Code: "OK"}
			if request.Method == "direct" {
				if err := peer.Send(reply); err != nil {
					t.Error(err)
				}
				return APIMessage{}
			}
			return reply
		}},
	})
	connection := dialTCPTestAdapter(t, adapter)
	frame := encodeTCPTestRequest(t, tcpTestRequest("split", "state.get"))
	// Split both the big-endian header and a UTF-8 code point.
	insideUTF8 := bytes.Index(frame, []byte("平台")) + 1
	if insideUTF8 < 5 {
		t.Fatal("测试帧没有包含中文身份")
	}
	for _, chunk := range [][]byte{frame[:1], frame[1:4], frame[4:insideUTF8], frame[insideUTF8:]} {
		writeTCPTestBytes(t, connection, chunk)
	}
	if reply := readTCPTestMessage(t, connection); reply.ID != "split" || reply.Code != "OK" {
		t.Fatalf("拆包应答错误：%+v", reply)
	}
	first := encodeTCPTestRequest(t, tcpTestRequest("glued-1", "state.get"))
	second := encodeTCPTestRequest(t, tcpTestRequest("glued-2", "session.heartbeat"))
	writeTCPTestBytes(t, connection, append(first, second...))
	for _, id := range []string{"glued-1", "glued-2"} {
		if reply := readTCPTestMessage(t, connection); reply.ID != id {
			t.Fatalf("粘包次序错误：期望 %s，得到 %+v", id, reply)
		}
	}
	writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("direct", "direct")))
	if reply := readTCPTestMessage(t, connection); reply.ID != "direct" {
		t.Fatalf("回调直接发送应答失败：%+v", reply)
	}
	if err := connection.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var extra [1]byte
	count, err := connection.Read(extra[:])
	var networkError net.Error
	if count != 0 || !errors.As(err, &networkError) || !networkError.Timeout() {
		t.Fatalf("空返回被重复发送或连接被关闭：%d/%v", count, err)
	}
	writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("after-empty", "session.heartbeat")))
	if reply := readTCPTestMessage(t, connection); reply.ID != "after-empty" {
		t.Fatalf("空返回后不能继续使用会话：%+v", reply)
	}
	if calls.Load() != 5 {
		t.Fatalf("请求重复或遗漏：%d", calls.Load())
	}
}

func TestTCPAdapterNonLogEventsAndRepliesKeepFIFO(t *testing.T) {
	adapter := startTCPTestAdapter(t, tcpAdapterTestOptions{
		Callbacks: RemoteCallbacks{Handle: func(peer RemotePeer, request RemoteRequest) APIMessage {
			if err := peer.Send(APIMessage{
				Version: 1, Type: "event", Event: "state.changed", Seq: 1,
			}); err != nil {
				t.Error(err)
			}
			return APIMessage{Version: 1, Type: "response", ID: request.ID, Seq: 2}
		}},
	})
	connection := dialTCPTestAdapter(t, adapter)
	writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("fifo", "state.get")))
	first := readTCPTestMessage(t, connection)
	second := readTCPTestMessage(t, connection)
	if first.Type != "event" || first.Seq != 1 || second.Type != "response" || second.ID != "fifo" {
		t.Fatalf("非日志事件被后续应答超越：%+v，%+v", first, second)
	}
}

func TestTCPAdapterLogBackpressureDoesNotBlockHeartbeats(t *testing.T) {
	producerTime := make(chan time.Duration, 1)
	data := strings.Repeat("x", 16*1024)
	adapter := startTCPTestAdapter(t, tcpAdapterTestOptions{
		Callbacks: RemoteCallbacks{Handle: func(peer RemotePeer, request RemoteRequest) APIMessage {
			if request.Method == "logs.flood" {
				startedAt := time.Now()
				for index := range 5000 {
					if err := peer.Send(APIMessage{
						Version: 1, Type: "event", Event: "log", Seq: uint64(index + 1), Data: data,
					}); err != nil {
						t.Error(err)
						break
					}
				}
				producerTime <- time.Since(startedAt)
			}
			return APIMessage{Version: 1, Type: "response", ID: request.ID, Method: request.Method, Code: "OK"}
		}},
	})
	connection := dialTCPTestAdapter(t, adapter)
	writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("flood", "logs.flood")))
	select {
	case elapsed := <-producerTime:
		if elapsed > 500*time.Millisecond {
			t.Fatalf("日志反压阻塞生产者：%v", elapsed)
		}
	case <-time.After(time.Second):
		t.Fatal("日志生产者被慢客户端阻塞")
	}
	writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("heartbeat", "session.heartbeat")))
	startedAt := time.Now()
	logs := 0
	for {
		message := readTCPTestMessage(t, connection)
		if message.ID == "heartbeat" {
			break
		}
		if message.Event == "log" {
			logs++
		}
		if time.Since(startedAt) > time.Second {
			t.Fatal("日志占用了心跳和控制应答通道")
		}
	}
	if logs >= 5000 {
		t.Fatalf("心跳排在整个日志洪峰之后：%d", logs)
	}
}

func TestTCPAdapterRejectsInvalidFrames(t *testing.T) {
	tests := []struct {
		name  string
		frame []byte
	}{
		{name: "零长度", frame: []byte{0, 0, 0, 0}},
		{name: "超大长度", frame: []byte{0, 4, 0, 1}},
		{name: "最大整数长度", frame: []byte{255, 255, 255, 255}},
		{name: "无效JSON", frame: []byte{0, 0, 0, 1, '{'}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			records := make(chan InterfaceLogEntry, 1)
			adapter := startTCPTestAdapter(t, tcpAdapterTestOptions{
				Callbacks: RemoteCallbacks{
					Handle: func(_ RemotePeer, _ RemoteRequest) APIMessage {
						requests.Add(1)
						return APIMessage{}
					},
					Record: func(entry InterfaceLogEntry) { records <- entry },
				},
			})
			connection := dialTCPTestAdapter(t, adapter)
			writeTCPTestBytes(t, connection, test.frame)
			expectTCPTestEOF(t, connection)
			if requests.Load() != 0 {
				t.Fatal("非法帧进入了业务处理器")
			}
			select {
			case record := <-records:
				if record.Source != "tcp" || record.Level != "WARN" || record.Meaning == "" {
					t.Fatalf("非法帧没有留下诊断记录：%+v", record)
				}
			case <-time.After(time.Second):
				t.Fatal("缺少非法帧诊断记录")
			}
		})
	}
}

func TestTCPAdapterCapacityIdleTimeoutAndReconnect(t *testing.T) {
	disconnected := make(chan string, 4)
	adapter := startTCPTestAdapter(t, tcpAdapterTestOptions{
		Settings: TCPSettings{MaxClients: 1},
		Callbacks: RemoteCallbacks{Disconnected: func(_ string, peerID string, _ string) {
			disconnected <- peerID
		}},
	})
	first := dialTCPTestAdapter(t, adapter)
	writeTCPTestBytes(t, first, encodeTCPTestRequest(t, tcpTestRequest("first", "state.get")))
	readTCPTestMessage(t, first)
	second := dialTCPTestAdapter(t, adapter)
	expectTCPTestEOF(t, second)
	writeTCPTestBytes(t, first, encodeTCPTestRequest(t, tcpTestRequest("still-first", "session.heartbeat")))
	if reply := readTCPTestMessage(t, first); reply.ID != "still-first" {
		t.Fatal("超出连接数时影响了现有会话")
	}
	first.Close()
	var firstID string
	select {
	case firstID = <-disconnected:
	case <-time.After(time.Second):
		t.Fatal("关闭客户端后没有回收会话")
	}
	third := dialTCPTestAdapter(t, adapter)
	writeTCPTestBytes(t, third, encodeTCPTestRequest(t, tcpTestRequest("third", "state.get")))
	if reply := readTCPTestMessage(t, third); reply.ID != "third" {
		t.Fatal("回收后不能建立新会话")
	}
	third.Close()
	select {
	case id := <-disconnected:
		if id == "" || id == firstID {
			t.Fatal("复用了断开的传输会话编号")
		}
	case <-time.After(time.Second):
		t.Fatal("新客户端没有回收")
	}

	t.Run("静默与不完整消息超时", func(t *testing.T) {
		for _, partial := range [][]byte{{}, {0, 0, 0, 20, '{'}} {
			server := startTCPTestAdapter(t, tcpAdapterTestOptions{Timeout: 60 * time.Millisecond})
			client := dialTCPTestAdapter(t, server)
			if len(partial) > 0 {
				writeTCPTestBytes(t, client, partial)
			}
			expectTCPTestEOF(t, client)
		}
	})
}

func tcpTestCertificate(t *testing.T) (string, string, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "DR500 TCP integration test"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"},
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(
		rand.Reader,
		template,
		template,
		&key.PublicKey,
		key,
	)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	privateKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	directory := t.TempDir()
	certFile := filepath.Join(directory, "server.pem")
	keyFile := filepath.Join(directory, "server-key.pem")
	if err := os.WriteFile(certFile, certificate, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, privateKey, 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certificate) {
		t.Fatal("测试证书不能加入信任池")
	}
	return certFile, keyFile, pool
}

func TestTCPAdapterTLS(t *testing.T) {
	certificate, key, roots := tcpTestCertificate(t)
	adapter := startTCPTestAdapter(t, tcpAdapterTestOptions{
		Settings: TCPSettings{TLS: true, CertFile: certificate, KeyFile: key},
	})
	connection, err := tls.DialWithDialer(
		&net.Dialer{Timeout: time.Second},
		"tcp",
		adapter.Addr().String(),
		&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("tls", "state.get")))
	if reply := readTCPTestMessage(t, connection); reply.ID != "tls" || reply.Code != "OK" {
		t.Fatalf("TLS业务应答错误：%+v", reply)
	}
	if connection.ConnectionState().Version < tls.VersionTLS12 {
		t.Fatal("TLS版本低于配置下限")
	}
}

func TestTCPAdapterParentCancellationAndCloseJoinWorkers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	disconnected := make(chan string, 4)
	adapter := startTCPTestAdapter(t, tcpAdapterTestOptions{
		Parent: ctx,
		Callbacks: RemoteCallbacks{Disconnected: func(_ string, peerID string, _ string) {
			disconnected <- peerID
		}},
	})
	connections := []net.Conn{}
	for _, id := range []string{"one", "two"} {
		connection := dialTCPTestAdapter(t, adapter)
		connections = append(connections, connection)
		writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest(id, "state.get")))
		readTCPTestMessage(t, connection)
	}
	cancel()
	assertTCPTestClosed(t, adapter)
	for _, connection := range connections {
		expectTCPTestEOF(t, connection)
	}
	seen := map[string]bool{}
	for range connections {
		select {
		case id := <-disconnected:
			if id == "" || seen[id] {
				t.Fatal("断开通知遗漏身份或重复")
			}
			seen[id] = true
		case <-time.After(time.Second):
			t.Fatal("缺少连接退出通知")
		}
	}
	if state := adapter.currentStatus(); state.ClientCount != 0 {
		t.Fatalf("关闭后仍保留客户端：%+v", state)
	}
	assertTCPTestClosed(t, adapter)
}

func TestTCPAdapterRejectsRestartAndDuplicateStart(t *testing.T) {
	t.Run("关闭后不能重新启动", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		adapter := NewTCPAdapter(
			TCPSettings{Host: "127.0.0.1", Port: 0, MaxClients: 1},
			time.Second,
			RemoteCallbacks{Handle: func(_ RemotePeer, _ RemoteRequest) APIMessage { return APIMessage{} }},
		)
		adapter.Close()
		err := adapter.Start(ctx)
		cancel()
		if err == nil {
			// Ensure a failing implementation does not leave its new workers alive.
			joined := make(chan struct{})
			go func() { adapter.wg.Wait(); close(joined) }()
			select {
			case <-joined:
			case <-time.After(time.Second):
				t.Error("关闭后启动泄漏了线程")
			}
			t.Fatal("关闭后再次启动没有被拒绝")
		}
	})
	t.Run("不能重复启动监听", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		adapter := startTCPTestAdapter(t, tcpAdapterTestOptions{Parent: ctx})
		adapter.mu.Lock()
		original := adapter.listener
		adapter.mu.Unlock()
		defer original.Close()
		err := adapter.Start(ctx)
		if err == nil {
			cancel()
			t.Fatal("重复启动没有被拒绝")
		}
		connection := dialTCPTestAdapter(t, adapter)
		writeTCPTestBytes(t, connection, encodeTCPTestRequest(t, tcpTestRequest("original", "state.get")))
		if reply := readTCPTestMessage(t, connection); reply.ID != "original" {
			t.Fatal("重复启动失败影响了原监听")
		}
	})
}
