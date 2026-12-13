package main

import (
	"net"
	"strings"
	"testing"
	"time"
)

func TestDeviceHandshakeAndVersion(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	c := NewController()
	defer c.Disconnect()
	if err := c.QueryDeviceVersion(); err == nil {
		t.Fatal("离线查询应被拒绝")
	}
	if err := c.SetHeartbeat(HeartbeatSettings{Auto: false, IntervalSeconds: 30, LogFrames: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.Connect("127.0.0.1", listener.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	device, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	send := func(raw []byte) {
		t.Helper()
		if _, err := device.Write(raw); err != nil {
			t.Fatal(err)
		}
	}
	query := func() {
		t.Helper()
		if err := c.QueryDeviceVersion(); err != nil {
			t.Fatal(err)
		}
		if got := readDeviceFrame(t, device).Hex(); got != "7E 15 00 0B 00 00 E0 7F" {
			t.Fatalf("版本查询报文 = %s", got)
		}
	}
	heartbeat := readDeviceFrame(t, device)
	send(heartbeat.Raw)
	waitForState(t, c, func(s Snapshot) bool {
		return strings.Contains(s.Logs[len(s.Logs)-1].Message, "回显")
	})
	if c.GetState().Connection.DeviceStatus != "● 等待心跳应答" {
		t.Fatal("心跳请求回显被当成了有效应答")
	}
	writeDeviceFrame(t, device, 0, 0x0A, []byte{0})
	waitForState(t, c, func(s Snapshot) bool { return s.Connection.DeviceStatus == "● 心跳异常" })

	query()
	if err := c.QueryDeviceVersion(); err != nil {
		t.Fatalf("重复请求应共用本次查询: %v", err)
	}
	if err := c.SendHeartbeat(); err != nil {
		t.Fatal(err)
	}
	if f := readDeviceFrame(t, device); f.Function != 0x0A {
		t.Fatalf("重复发送版本查询: %s", f.Hex())
	}
	writeDeviceFrame(t, device, 0, 0x0B, nil)
	writeDeviceFrame(t, device, 1, 0x0B, []byte{9, 8})
	send([]byte{0x7E, 0x15, 0})
	send([]byte{0x0A, 0, 0, 0xE1, 0x7F, 0x7E, 0x15, 0, 0x0B, 0, 2, 3, 1, 0xDA, 0x7F})
	s := waitForState(t, c, func(s Snapshot) bool { return s.Connection.DeviceVersion == "3.1" })
	if s.Connection.DeviceStatus != "● 设备正常" || s.Connection.VersionPending || s.Connection.VersionError != "" {
		t.Fatalf("异常连接状态: %+v", s.Connection)
	}
	query()
	writeDeviceFrame(t, device, 0, 0x0B, []byte{3})
	waitForState(t, c, func(s Snapshot) bool { return strings.Contains(s.Connection.VersionError, "2字节") })
	query()
	send([]byte{0x7E, 0x15, 0, 0x0B, 1, 0, 0xDF, 0x7F})
	waitForState(t, c, func(s Snapshot) bool { return strings.Contains(s.Connection.VersionError, "不支持") })
	query()
	c.mu.Lock()
	session := c.active
	session.versionDeadline = time.Now().Add(-time.Second)
	c.mu.Unlock()
	c.checkVersionTimeout(session)
	if conn := c.GetState().Connection; conn.VersionPending || conn.VersionError != "查询超时" || conn.Phase != "connected" {
		t.Fatalf("版本查询超时不应断开 TCP: %+v", conn)
	}
	writeDeviceFrame(t, device, 0, 0x0B, []byte{7, 9})
	waitForState(t, c, func(s Snapshot) bool {
		return strings.Contains(s.Logs[len(s.Logs)-1].Message, "非本次")
	})
	if c.GetState().Connection.DeviceVersion != "" {
		t.Fatal("迟到的版本号不应覆盖超时状态")
	}
	query()
	writeDeviceFrame(t, device, 0, 0x0B, []byte{2, 12})
	waitForState(t, c, func(s Snapshot) bool { return s.Connection.DeviceVersion == "2.12" })
	c.Disconnect()
	if conn := c.GetState().Connection; conn.DeviceVersion != "" || conn.VersionPending || conn.VersionError != "" {
		t.Fatalf("断开后仍有旧设备状态: %+v", conn)
	}
}
