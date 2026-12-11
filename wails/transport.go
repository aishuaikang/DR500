package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"dr500/protocol"
)

func (c *Controller) Connect(host string, port int) error {
	host = strings.TrimSpace(host)
	if host == "" {
		return c.reportError(errors.New("请输入设备IP地址"))
	}
	if port < 1 || port > 65535 {
		return c.reportError(errors.New("端口必须在1～65535之间"))
	}

	c.mu.Lock()
	if c.intent != nil {
		c.mu.Unlock()
		return c.reportError(errors.New("连接已建立或正在连接"))
	}
	ctx, cancel := context.WithCancel(context.Background())
	intent := &connectionIntent{ctx: ctx, cancel: cancel}
	c.intent = intent
	c.state.Connection.Phase = "connecting"
	c.state.Connection.Status = "connecting"
	c.state.Connection.Host = host
	c.state.Connection.Port = port
	c.state.StatusMessage = "正在连接"
	c.logLocked("INFO", fmt.Sprintf("正在连接 %s:%d", host, port))
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)

	go c.runConnectionLoop(intent, net.JoinHostPort(host, strconv.Itoa(port)))
	return nil
}

func (c *Controller) runConnectionLoop(intent *connectionIntent, address string) {
	retryDelay := time.Second
	for intent.ctx.Err() == nil {
		ctx, cancel := context.WithCancel(intent.ctx)
		session := &connectionSession{
			ctx: ctx, cancel: cancel, heartbeatChanged: make(chan struct{}, 1), done: make(chan struct{}),
		}
		c.mu.Lock()
		if c.intent != intent {
			c.mu.Unlock()
			cancel()
			return
		}
		c.active = session
		c.mu.Unlock()

		c.runConnection(session, address)
		if session.conn != nil {
			retryDelay = time.Second
		}
		select {
		case <-session.done:
		case <-intent.ctx.Done():
			return
		}
		if intent.ctx.Err() != nil {
			return
		}
		timer := time.NewTimer(retryDelay)
		select {
		case <-timer.C:
		case <-intent.ctx.Done():
			timer.Stop()
			return
		}
		if retryDelay < 30*time.Second {
			retryDelay = min(2*retryDelay, 30*time.Second)
		}
	}
}

func (c *Controller) runConnection(session *connectionSession, address string) {
	dialContext, cancelDial := context.WithTimeout(session.ctx, 5*time.Second)
	var dialer net.Dialer
	conn, err := dialer.DialContext(dialContext, "tcp", address)
	cancelDial()
	if err != nil {
		if session.ctx.Err() == nil {
			c.mu.Lock()
			if c.active == session {
				c.logLocked("ERROR", fmt.Sprintf("网络错误：%v", err))
				snapshot := c.changedLocked()
				c.mu.Unlock()
				c.publish(snapshot)
			} else {
				c.mu.Unlock()
			}
			c.closeSession(session, fmt.Sprintf("网络错误：%v", err))
		}
		return
	}

	c.mu.Lock()
	if c.active != session {
		c.mu.Unlock()
		conn.Close()
		return
	}
	session.conn = conn
	session.connectedAt = time.Now()
	c.state.Connection.Phase = "connected"
	c.state.Connection.Status = "connected"
	c.state.Connection.DeviceStatus = "● 等待心跳应答"
	c.state.Heartbeat.Status = "心跳已发送，等待应答…"
	c.state.Special.Status = "当前输出：状态未知"
	c.state.Special.Tone = "neutral"
	c.state.StatusMessage = "TCP连接成功"
	c.lastHeartbeatAck = time.Time{}
	c.lastHeartbeatSent = time.Time{}
	c.logLocked("INFO", "TCP连接成功")
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)

	go c.readLoop(session)
	_ = c.sendHeartbeatForSession(session, true)
	go c.heartbeatLoop(session)
}

func (c *Controller) Disconnect() {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	c.mu.Lock()
	intent := c.intent
	session := c.active
	if intent == nil {
		c.mu.Unlock()
		return
	}
	c.intent = nil
	c.active = nil
	c.state.Connection.Phase = "disconnected"
	c.state.Connection.Status = "disconnected"
	c.resetDisconnectedStateLocked()
	c.state.StatusMessage = "连接已断开"
	c.logLocked("WARN", "连接已断开")
	snapshot := c.changedLocked()
	c.mu.Unlock()
	intent.cancel()
	if session != nil {
		session.cancel()
		if session.conn != nil {
			_ = session.conn.Close()
		}
		close(session.done)
	}
	c.publish(snapshot)
}

func (c *Controller) closeSession(session *connectionSession, reason string) {
	if session == nil {
		return
	}
	c.mu.Lock()
	if c.active != session {
		c.mu.Unlock()
		return
	}
	c.active = nil
	wasConnected := c.state.Connection.Phase == "connected"
	c.state.Connection.Phase = "reconnecting"
	c.state.Connection.Status = "reconnecting"
	c.resetDisconnectedStateLocked()
	if wasConnected {
		if reason == "心跳应答超时" {
			c.state.Connection.DeviceStatus = "● 心跳应答超时"
			c.state.StatusMessage = "心跳超时，正在自动重连"
		} else {
			c.state.StatusMessage = "连接中断，正在自动重连"
		}
	} else {
		c.state.StatusMessage = "连接失败，正在自动重连"
	}
	c.logLocked("WARN", reason)
	snapshot := c.changedLocked()
	c.mu.Unlock()
	session.cancel()
	if session.conn != nil {
		_ = session.conn.Close()
	}
	c.publish(snapshot)
	close(session.done)
}

func (c *Controller) resetDisconnectedStateLocked() {
	c.cancelOutputTimerLocked()
	c.state.Connection.DeviceStatus = "● 设备离线"
	c.state.Heartbeat.Status = "未连接"
	c.lastHeartbeatAck = time.Time{}
	c.lastHeartbeatSent = time.Time{}
	c.state.Special.ActiveSource = 0
	c.state.Special.ActivePA = 0
	c.state.Special.Status = "当前输出：连接已断开，状态未知"
	c.state.Special.Tone = "neutral"
	c.pendingSpecialStarts = nil
	c.pendingSpecialStatus = 0
	c.state.Special.PAStatus = "功放状态：连接已断开，当前链路未知"
	c.state.Special.PATone = "neutral"
}

func (c *Controller) readLoop(session *connectionSession) {
	parser := protocol.NewFrameStreamParser()
	buffer := make([]byte, 4096)
	for {
		count, err := session.conn.Read(buffer)
		if count > 0 {
			for _, frame := range parser.Feed(buffer[:count]) {
				c.onFrame(session, frame)
			}
		}
		if err != nil {
			if session.ctx.Err() != nil {
				return
			}
			c.commandMu.Lock()
			if errors.Is(err, io.EOF) {
				c.closeSession(session, "设备主动断开连接")
			} else {
				c.mu.Lock()
				if c.active == session {
					c.logLocked("ERROR", fmt.Sprintf("网络错误：%v", err))
					snapshot := c.changedLocked()
					c.mu.Unlock()
					c.publish(snapshot)
					c.closeSession(session, fmt.Sprintf("网络错误：%v", err))
				} else {
					c.mu.Unlock()
				}
			}
			c.commandMu.Unlock()
			return
		}
	}
}

// sendRaw is called with commandMu held so writes and response updates stay ordered.
func (c *Controller) sendRaw(frame []byte, silentWhenDisconnected bool) (*connectionSession, error) {
	c.mu.RLock()
	session := c.active
	connected := session != nil && session.conn != nil && c.state.Connection.Phase == "connected"
	c.mu.RUnlock()
	if !connected {
		if silentWhenDisconnected {
			return nil, errors.New("尚未连接设备")
		}
		return nil, c.reportError(errors.New("尚未连接设备"))
	}

	remaining := frame
	var err error
	if deadlineErr := session.conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond)); deadlineErr != nil {
		err = deadlineErr
	}
	for err == nil && len(remaining) > 0 {
		var count int
		count, err = session.conn.Write(remaining)
		remaining = remaining[count:]
		if err != nil || count == 0 {
			break
		}
	}
	if err == nil && len(remaining) > 0 {
		err = io.ErrShortWrite
	}
	if err != nil {
		err = fmt.Errorf("发送失败：%w", err)
		c.reportError(err)
		c.closeSession(session, "连接已断开")
		return nil, err
	}
	c.mu.RLock()
	stillConnected := c.active == session && c.state.Connection.Phase == "connected"
	c.mu.RUnlock()
	if !stillConnected {
		return nil, errors.New("连接已关闭")
	}
	return session, nil
}

func (c *Controller) sendCommand(address, function int, params []byte, description string) error {
	frame, err := protocol.BuildFrame(address, function, params, 0)
	if err != nil {
		return c.reportError(err)
	}
	if _, err := c.sendRaw(frame, false); err != nil {
		return err
	}
	name := protocol.FunctionText[byte(function)]
	if name == "" {
		name = fmt.Sprintf("0x%02X", function)
	}
	suffix := ""
	if description != "" {
		suffix = " · " + description
	}
	c.mu.Lock()
	c.logLocked("TX", fmt.Sprintf("ADDR=0x%02X %s%s\n    %s", address, name, suffix, protocol.Hex(frame)))
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func (c *Controller) heartbeatLoop(session *connectionSession) {
	watch := time.NewTicker(time.Second)
	defer watch.Stop()
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		c.mu.RLock()
		auto := c.state.Heartbeat.Auto
		interval := c.state.Heartbeat.IntervalSeconds
		c.mu.RUnlock()
		var next <-chan time.Time
		if auto {
			if timer == nil {
				timer = time.NewTimer(time.Duration(interval) * time.Second)
			}
			next = timer.C
		} else if timer != nil {
			timer.Stop()
			timer = nil
		}
		select {
		case <-session.ctx.Done():
			return
		case <-session.heartbeatChanged:
			if timer != nil {
				timer.Stop()
				timer = nil
			}
		case <-next:
			_ = c.sendHeartbeatForSession(session, false)
			if timer != nil {
				timer.Reset(time.Duration(interval) * time.Second)
			}
		case <-watch.C:
			c.refreshHeartbeatAge(session)
		}
	}
}

func (c *Controller) refreshHeartbeatAge(session *connectionSession) {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	c.mu.RLock()
	if c.active != session || c.state.Connection.Phase != "connected" || !c.state.Heartbeat.Auto {
		c.mu.RUnlock()
		return
	}
	reference := c.lastHeartbeatAck
	if reference.IsZero() {
		reference = session.connectedAt
	}
	age := time.Since(reference)
	limit := max(15, c.state.Heartbeat.IntervalSeconds*2)
	c.mu.RUnlock()
	if age <= time.Duration(limit)*time.Second {
		return
	}
	c.closeSession(session, "心跳应答超时")
}

func (c *Controller) sendHeartbeat(forceLog bool) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	return c.sendHeartbeatLocked(forceLog)
}

func (c *Controller) sendHeartbeatForSession(session *connectionSession, forceLog bool) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	c.mu.RLock()
	current := c.active == session && c.state.Connection.Phase == "connected"
	c.mu.RUnlock()
	if !current {
		return nil
	}
	return c.sendHeartbeatLocked(forceLog)
}

func (c *Controller) sendHeartbeatLocked(forceLog bool) error {
	frame := protocol.HeartbeatFrame()
	session, err := c.sendRaw(frame, !forceLog)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.active != session {
		c.mu.Unlock()
		return nil
	}
	c.lastHeartbeatSent = time.Now()
	c.state.Heartbeat.Status = "心跳已发送，等待应答…"
	if forceLog || c.state.Heartbeat.LogFrames {
		c.logLocked("TX", "心跳\n    "+protocol.Hex(frame))
	}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func (c *Controller) SendHeartbeat() error {
	return c.sendHeartbeat(true)
}

func (c *Controller) SetHeartbeat(settings HeartbeatSettings) error {
	if settings.IntervalSeconds < 2 || settings.IntervalSeconds > 30 {
		return c.reportError(errors.New("心跳间隔必须在2～30秒之间"))
	}
	c.mu.Lock()
	c.state.Heartbeat.Auto = settings.Auto
	c.state.Heartbeat.IntervalSeconds = settings.IntervalSeconds
	c.state.Heartbeat.LogFrames = settings.LogFrames
	session := c.active
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	if session != nil {
		select {
		case session.heartbeatChanged <- struct{}{}:
		default:
		}
	}
	return nil
}

type HeartbeatSettings struct {
	Auto            bool `json:"auto"`
	IntervalSeconds int  `json:"intervalSeconds"`
	LogFrames       bool `json:"logFrames"`
}
