package main

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
)

type TCPAdapter struct {
	mu        sync.Mutex
	settings  TCPSettings
	timeout   time.Duration
	callbacks RemoteCallbacks
	listener  net.Listener
	clients   map[string]*tcpAPIPeer
	started   bool
	closed    bool
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	status    TransportStatus
}

type tcpAPIPeer struct {
	adapter *TCPAdapter
	id      string
	conn    net.Conn
	ctx     context.Context
	cancel  context.CancelFunc
	control chan APIMessage
	events  chan APIMessage
	once    sync.Once
}

func NewTCPAdapter(settings TCPSettings, timeout time.Duration, callbacks RemoteCallbacks) *TCPAdapter {
	return &TCPAdapter{
		settings: settings, timeout: timeout, callbacks: callbacks,
		clients: map[string]*tcpAPIPeer{},
	}
}

func (adapter *TCPAdapter) Start(ctx context.Context) error {
	adapter.mu.Lock()
	if adapter.closed || adapter.started {
		adapter.mu.Unlock()
		return errors.New("TCP接口已启动或已关闭，请创建新实例")
	}
	if err := ctx.Err(); err != nil {
		adapter.mu.Unlock()
		return err
	}
	address := net.JoinHostPort(adapter.settings.Host, strconv.Itoa(adapter.settings.Port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		adapter.mu.Unlock()
		adapter.setStatus(TransportStatus{Phase: "error", Address: address, Message: err.Error()})
		return fmt.Errorf("TCP监听失败：%w", err)
	}
	if adapter.settings.TLS {
		certificate, err := tls.LoadX509KeyPair(adapter.settings.CertFile, adapter.settings.KeyFile)
		if err != nil {
			listener.Close()
			adapter.mu.Unlock()
			return fmt.Errorf("TCP证书读取失败：%w", err)
		}
		listener = tls.NewListener(listener, &tls.Config{
			MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate},
		})
	}
	adapter.started = true
	adapter.ctx, adapter.cancel = context.WithCancel(ctx)
	adapter.listener = listener
	adapter.status = TransportStatus{
		Phase: "listening", Address: listener.Addr().String(), Message: "正在监听上级连接",
		ConnectedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	adapter.wg.Add(2)
	adapter.mu.Unlock()
	adapter.setStatus(adapter.currentStatus())
	go adapter.acceptLoop()
	go func() {
		defer adapter.wg.Done()
		<-adapter.ctx.Done()
		adapter.listener.Close()
		adapter.mu.Lock()
		for _, peer := range adapter.clients {
			peer.terminate()
		}
		adapter.mu.Unlock()
	}()
	return nil
}

func (adapter *TCPAdapter) Addr() net.Addr {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	if adapter.listener == nil {
		return nil
	}
	return adapter.listener.Addr()
}

func (adapter *TCPAdapter) currentStatus() TransportStatus {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	status := adapter.status
	status.ClientCount = len(adapter.clients)
	return status
}

func (adapter *TCPAdapter) setStatus(status TransportStatus) {
	if adapter.callbacks.Status != nil {
		adapter.callbacks.Status("tcp", status)
	}
}

func (adapter *TCPAdapter) acceptLoop() {
	defer adapter.wg.Done()
	for {
		conn, err := adapter.listener.Accept()
		if err != nil {
			if adapter.ctx.Err() == nil {
				adapter.setStatus(TransportStatus{Phase: "error", Message: "TCP接入失败：" + err.Error()})
			}
			return
		}
		adapter.mu.Lock()
		full := len(adapter.clients) >= adapter.settings.MaxClients
		if adapter.closed || full {
			adapter.mu.Unlock()
			conn.Close()
			continue
		}
		ctx, cancel := context.WithCancel(adapter.ctx)
		peer := &tcpAPIPeer{
			adapter: adapter, id: interfaceID(), conn: conn, ctx: ctx, cancel: cancel,
			control: make(chan APIMessage, 64), events: make(chan APIMessage, 128),
		}
		adapter.clients[peer.id] = peer
		adapter.wg.Add(2)
		adapter.mu.Unlock()
		adapter.setStatus(adapter.currentStatus())
		go peer.readLoop()
		go peer.writeLoop()
	}
}

func (adapter *TCPAdapter) Close() {
	adapter.mu.Lock()
	if adapter.closed {
		adapter.mu.Unlock()
		return
	}
	adapter.closed = true
	if adapter.cancel != nil {
		adapter.cancel()
	}
	if adapter.listener != nil {
		adapter.listener.Close()
	}
	for _, client := range adapter.clients {
		client.terminate()
	}
	adapter.mu.Unlock()
	adapter.wg.Wait()
	adapter.setStatus(TransportStatus{Phase: "disabled", Message: "TCP接口已停止"})
}

func (peer *tcpAPIPeer) terminate() {
	peer.once.Do(func() {
		peer.cancel()
		peer.conn.Close()
	})
}

func (peer *tcpAPIPeer) send(message APIMessage) error {
	if message.Version == 0 || message.Type == "" {
		return nil
	}
	select {
	case <-peer.ctx.Done():
		return errors.New("TCP会话已关闭")
	default:
	}
	queue := peer.control
	if message.Event == "log" {
		queue = peer.events
	}
	select {
	case queue <- message:
		return nil
	default:
		if message.Event == "log" {
			return nil
		}
		peer.terminate()
		return errors.New("TCP客户端处理过慢，请重新连接并同步状态")
	}
}

func (peer *tcpAPIPeer) readLoop() {
	defer peer.adapter.wg.Done()
	defer func() {
		peer.terminate()
		peer.adapter.mu.Lock()
		delete(peer.adapter.clients, peer.id)
		peer.adapter.mu.Unlock()
		if peer.adapter.callbacks.Disconnected != nil {
			peer.adapter.callbacks.Disconnected("tcp", peer.id, "上级TCP控制连接断开")
		}
		peer.adapter.setStatus(peer.adapter.currentStatus())
	}()
	header := make([]byte, 4)
	for {
		if err := peer.conn.SetReadDeadline(time.Now().Add(peer.adapter.timeout)); err != nil {
			return
		}
		if _, err := io.ReadFull(peer.conn, header); err != nil {
			return
		}
		length := binary.BigEndian.Uint32(header)
		if length == 0 || length > maxAPIFrameBytes {
			peer.recordInvalid("TCP消息长度无效")
			return
		}
		body := make([]byte, int(length))
		if _, err := io.ReadFull(peer.conn, body); err != nil {
			return
		}
		var request RemoteRequest
		if err := json.Unmarshal(body, &request); err != nil {
			peer.recordInvalid("TCP业务JSON无法解析")
			return
		}
		peer.adapter.mu.Lock()
		peer.adapter.status.LastReceivedAt = time.Now().UTC().Format(time.RFC3339Nano)
		peer.adapter.mu.Unlock()
		remote := RemotePeer{Transport: "tcp", ID: peer.id, Send: peer.send}
		message := peer.adapter.callbacks.Handle(remote, request)
		if err := peer.send(message); err != nil {
			return
		}
	}
}

func (peer *tcpAPIPeer) recordInvalid(meaning string) {
	if peer.adapter.callbacks.Record != nil {
		peer.adapter.callbacks.Record(InterfaceLogEntry{Source: "tcp", Level: "WARN", Meaning: meaning})
	}
}

func (peer *tcpAPIPeer) writeLoop() {
	defer peer.adapter.wg.Done()
	defer peer.terminate()
	for {
		var message APIMessage
		select {
		case <-peer.ctx.Done():
			return
		case message = <-peer.control:
		default:
			select {
			case <-peer.ctx.Done():
				return
			case message = <-peer.control:
			case message = <-peer.events:
			}
		}
		body, err := json.Marshal(message)
		if err != nil || len(body) > maxAPIFrameBytes {
			peer.recordInvalid("TCP应答过大或编码失败")
			return
		}
		frame := make([]byte, len(body)+4)
		binary.BigEndian.PutUint32(frame[:4], uint32(len(body)))
		copy(frame[4:], body)
		if err := peer.conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			return
		}
		for len(frame) > 0 {
			written, err := peer.conn.Write(frame)
			if err != nil || written == 0 {
				return
			}
			frame = frame[written:]
		}
		peer.adapter.mu.Lock()
		peer.adapter.status.LastSentAt = time.Now().UTC().Format(time.RFC3339Nano)
		peer.adapter.mu.Unlock()
	}
}
