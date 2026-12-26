package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func tcpClientTestSnapshot(seq uint64) APIMessage {
	return APIMessage{
		Version: 1, Type: "event", Event: "state.changed", InstanceID: "instance-test", Seq: seq,
		Data: InterfaceState{
			InstanceID: "instance-test", Seq: seq,
			Settings: InterfaceSettings{
				DeviceID: "DR500-test", HeartbeatIntervalSeconds: 2, HeartbeatTimeoutSeconds: 6,
			},
		},
	}
}

func TestTCPClientReconnectBackoff(t *testing.T) {
	t.Parallel()
	tests := []struct {
		attempt int
		seconds int
	}{
		{attempt: -1, seconds: 1}, {attempt: 0, seconds: 1}, {attempt: 1, seconds: 2},
		{attempt: 2, seconds: 4}, {attempt: 3, seconds: 8}, {attempt: 4, seconds: 16},
		{attempt: 5, seconds: 30}, {attempt: 1000, seconds: 30},
	}
	for _, test := range tests {
		if delay := tcpClientBackoff(test.attempt); delay != time.Duration(test.seconds)*time.Second {
			t.Errorf("重连第%d次延迟错误：%v", test.attempt, delay)
		}
	}
}

func TestTCPClientHelloUsesPublicIdentityAndOriginalStateSequence(t *testing.T) {
	t.Parallel()
	snapshot := tcpClientTestSnapshot(25)
	state := snapshot.Data.(InterfaceState)
	state.Settings.TCP.Token = "never-send-this-token"
	state.Settings.HeartbeatIntervalSeconds, state.Settings.HeartbeatTimeoutSeconds = 3, 9
	for _, data := range []any{state, &state, map[string]any{
		"instanceId": state.InstanceID,
		"settings":   map[string]any{"deviceId": "DR500-test", "heartbeatIntervalSeconds": 3, "heartbeatTimeoutSeconds": 9},
	}} {
		snapshot.Data = data
		hello := tcpClientHelloMessage(snapshot)
		metadata, ok := hello.Data.(tcpClientHello)
		if !ok || metadata.DeviceID != "DR500-test" || metadata.InstanceID != "instance-test" {
			t.Fatalf("身份信息错误：%+v", hello)
		}
		if hello.Type != "event" || hello.Event != "service.hello" || hello.InstanceID != snapshot.InstanceID {
			t.Fatalf("握手事件错误：%+v", hello)
		}
		if metadata.Role != "client" || metadata.AuthenticationMethod != "session.open" || metadata.HeartbeatMethod != "session.heartbeat" {
			t.Fatalf("握手创造了不同的认证或心跳协议：%+v", metadata)
		}
		if metadata.HeartbeatIntervalSeconds != 3 || metadata.HeartbeatTimeoutSeconds != 9 || snapshot.Seq != 25 {
			t.Fatal("握手改变了心跳参数或原始状态序号")
		}
		body, err := json.Marshal(hello)
		if err != nil || strings.Contains(string(body), "never-send-this-token") {
			t.Fatalf("握手编码失败或泄露认证口令：%s/%v", body, err)
		}
	}
	snapshot.InstanceID = ""
	snapshot.Data = state
	if hello := tcpClientHelloMessage(snapshot); hello.InstanceID != state.InstanceID {
		t.Fatal("没有使用快照数据中的实例身份")
	}
	defaults := tcpClientHelloMessage(APIMessage{}).Data.(tcpClientHello)
	if defaults.HeartbeatIntervalSeconds != 2 || defaults.HeartbeatTimeoutSeconds != 6 {
		t.Fatalf("空心跳设置的默认值错误：%+v", defaults)
	}
}

func TestTCPClientStartValidationAndRepeatedClose(t *testing.T) {
	tests := []TCPSettings{
		{Enabled: true, Host: "", Port: 9999},
		{Enabled: true, Host: "127.0.0.1", Port: 0},
		{Enabled: true, Host: "127.0.0.1", Port: 65536},
		{Enabled: true, Host: "127.0.0.1", Port: 9999, TLS: true},
		{Enabled: true, Host: "127.0.0.1", Port: 9999},
	}
	for _, settings := range tests {
		adapter := NewTCPClientAdapter(settings, 0, RemoteCallbacks{})
		if err := adapter.Start(context.Background()); err == nil {
			t.Fatalf("接受无效设置或缺失回调：%+v", settings)
		}
		adapter.Close()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	adapter := NewTCPClientAdapter(TCPSettings{}, 0, RemoteCallbacks{})
	if err := adapter.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("启动忽略父上下文取消：%v", err)
	}
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := adapter.Start(context.Background()); err == nil {
		t.Fatal("允许重复启动同一适配器")
	}
	var workers sync.WaitGroup
	for range 12 {
		workers.Add(1)
		go func() { defer workers.Done(); adapter.Close() }()
	}
	joined := make(chan struct{})
	go func() { workers.Wait(); close(joined) }()
	select {
	case <-joined:
	case <-time.After(time.Second):
		t.Fatal("并发重复Close没有完成")
	}
	if err := adapter.Start(context.Background()); err == nil {
		t.Fatal("关闭后重新使用了同一适配器")
	}
	if state := adapter.currentStatus(); state.Phase != "disabled" || state.ClientCount != 0 {
		t.Fatalf("关闭状态错误：%+v", state)
	}
}

func TestTCPClientPeerQueueKeepsFIFOAndRejectsOldGeneration(t *testing.T) {
	local, remote := net.Pipe()
	t.Cleanup(func() { local.Close(); remote.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	peer := &tcpClientPeer{
		conn: local, ctx: ctx, cancel: cancel, queue: make(chan APIMessage, 3),
	}
	hello := tcpClientHelloMessage(tcpClientTestSnapshot(10))
	for _, message := range []APIMessage{
		hello, tcpClientTestSnapshot(10), tcpClientTestSnapshot(9), tcpClientTestSnapshot(10),
		{Version: 1, Type: "response", ID: "after-state"}, {},
	} {
		if err := peer.send(message); err != nil {
			t.Fatal(err)
		}
	}
	if len(peer.queue) != 3 {
		t.Fatalf("重复状态或空回应进入了队列：%d", len(peer.queue))
	}
	startedAt := time.Now()
	if err := peer.send(tcpClientTestSnapshot(11)); err == nil {
		t.Fatal("发送队列满后没有断开慢上级")
	}
	if time.Since(startedAt) > 100*time.Millisecond || peer.ctx.Err() == nil {
		t.Fatal("慢上级阻塞了业务发送者")
	}
	first, second, third := <-peer.queue, <-peer.queue, <-peer.queue
	if first.Event != "service.hello" || second.Seq != 10 || third.ID != "after-state" {
		t.Fatalf("状态和回应没有使用同一FIFO：%+v/%+v/%+v", first, second, third)
	}
	if err := peer.send(APIMessage{Version: 1, Type: "result", ID: "old"}); !errors.Is(err, errTCPClientClosed) {
		t.Fatalf("旧世代发送器仍可发送消息：%v", err)
	}
}

func TestTCPClientCanceledRequestWorkerDoesNotInvokeBusiness(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	requests := make(chan RemoteRequest, 1)
	requests <- RemoteRequest{Version: 1, Type: "request", ID: "old", Method: "output.start"}
	called := false
	peer := &tcpClientPeer{
		ctx: ctx,
		adapter: &TCPClientAdapter{callbacks: RemoteCallbacks{Handle: func(_ RemotePeer, _ RemoteRequest) APIMessage {
			called = true
			return APIMessage{}
		}}},
	}
	cancel()
	peer.requestLoop(requests)
	if called {
		t.Fatal("已取消的请求worker仍进入业务Handle")
	}
}
