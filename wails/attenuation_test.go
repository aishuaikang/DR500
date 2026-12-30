package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dr500/protocol"
)

func attWrite(source int, value float64) AttenuationCommand {
	return AttenuationCommand{Source: source, Action: "write", Value: &value}
}

func TestSignal05HistoryTracksOnlySuccessfulSendsPerEndpoint(t *testing.T) {
	dir := t.TempDir()
	c, peer := localController(t)
	c.loadSignal05History(filepath.Join(dir, "signal05-attenuation.json"))
	service := &InterfaceService{controller: c}
	connection := c.GetState().Connection
	if c.GetState().Attenuation[4].LastSentDB != nil {
		t.Fatal("unexpected reading before first send")
	}
	if err := service.ConfigureAttenuation(attWrite(5, 12.345)); err != nil {
		t.Fatal(err)
	}
	if f := readDeviceFrame(t, peer); f.Address != 5 || f.Function != 0x90 || protocol.Hex(f.Params) != "00 00 30 39" {
		t.Fatal(f.Hex())
	}
	first := c.GetState().Attenuation[4]
	if first.Phase != "sent" || first.LastSentDB == nil || *first.LastSentDB != 12.345 {
		t.Fatal("missing live Signal05 send", first)
	}
	if err := service.ConfigureAttenuation(attWrite(6, 30)); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, peer)
	if err := c.SetAttenuation(AttenuationRequest{Source: 5, Mode: 0x31, CenterMHz: 6500, DB: 21.75}); err != nil {
		t.Fatal(err)
	}
	readDeviceFrame(t, peer)
	if err := service.ConfigureAttenuation(attWrite(5, 41)); err == nil {
		t.Fatal("invalid value accepted")
	}
	expectOutputQuiet(t, peer, 30*time.Millisecond)
	c.Disconnect()
	check := func(c *Controller) {
		t.Helper()
		rows := c.GetState().Attenuation
		if rows[4].Phase != "" || rows[4].Value != nil || rows[4].LastSentDB == nil || *rows[4].LastSentDB != 21.75 {
			t.Fatalf("history must be distinct from a live setting: %+v", rows[4])
		}
		if rows[5] != (AttenuationState{}) {
			t.Fatal("Signal06 override survived disconnect")
		}
	}
	check(c)
	restarted := NewController()
	restarted.state.Connection.Host = connection.Host
	restarted.state.Connection.Port = connection.Port
	after := newInterfaceService(restarted, dir)
	defer after.close()
	check(restarted)
	if *first.LastSentDB != 12.345 {
		t.Fatal("old snapshot was mutated")
	}
	for _, other := range []ConnectionState{
		{Host: "another-host", Port: connection.Port}, {Host: connection.Host, Port: connection.Port + 1},
	} {
		restarted.state.Connection = other
		if restarted.GetState().Attenuation[4].LastSentDB != nil {
			t.Fatal("history leaked to another endpoint")
		}
	}
	restarted.state.Connection = connection
	local, broken := net.Pipe()
	broken.Close()
	restarted.active = &connectionSession{conn: local, cancel: func() {}, done: make(chan struct{})}
	if err := after.ConfigureAttenuation(attWrite(5, 15)); err == nil {
		t.Fatal("failed write reported as successful")
	}
	check(restarted)
}

func TestSignal05HistoryStorageFailures(t *testing.T) {
	c, peer := localController(t)
	path := filepath.Join(t.TempDir(), "history.json")
	if err := os.WriteFile(path, []byte("invalid JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	c.loadSignal05History(path)
	if c.GetState().Attenuation[4].LastSentDB != nil {
		t.Fatal("bad history shown as a value")
	}
	c.loadSignal05History(filepath.Join(path, "cannot-write.json"))
	if err := c.configureAttenuation(attWrite(5, 26)); err != nil {
		t.Fatal("storage failure disguised a successful send", err)
	}
	readDeviceFrame(t, peer)
	expectOutputQuiet(t, peer, 30*time.Millisecond)
	if value := c.GetState().Attenuation[4].LastSentDB; value == nil || *value != 26 || !strings.Contains(c.logText(), "无法保存下发记录") {
		t.Fatal("missing session value or warning")
	}
}

func TestAttenuationReadWrite(t *testing.T) {
	c, device := localController(t)
	s := &InterfaceService{controller: c}
	for source := 1; source <= 4; source++ {
		if err := s.ConfigureAttenuation(AttenuationCommand{Source: source, Action: "read"}); err != nil {
			t.Fatal(err)
		}
		read := readDeviceFrame(t, device)
		if read.Address != byte(source) || read.Function != 0x24 || read.Ack != 0 || string(read.Params) != string([]byte{0, byte(source), 5}) {
			t.Fatal(read.Hex())
		}
		if err := s.ConfigureAttenuation(attWrite(source, 2)); err == nil {
			t.Fatal("concurrent operation accepted")
		}
		writeDeviceFrame(t, device, source, 0x24, []byte{0, 0})
		state := waitForState(t, c, func(v Snapshot) bool { return v.Attenuation[source-1].Phase == "read" })
		if state.Attenuation[source-1].Value == nil || *state.Attenuation[source-1].Value != 0 {
			t.Fatal("ATT 0 missing")
		}
		value := []byte{0, 5, 7, 10}[source-1]
		if err := s.ConfigureAttenuation(attWrite(source, float64(value))); err != nil {
			t.Fatal(err)
		}
		saved := readDeviceFrame(t, device)
		if saved.Address != byte(source) || saved.Function != 0x24 || string(saved.Params) != string([]byte{1, byte(source), value}) {
			t.Fatal(saved.Hex())
		}
		// A request echo, read result, wrong value or unrelated source cannot confirm this save.
		c.mu.RLock()
		session := c.active
		c.mu.RUnlock()
		for _, params := range [][]byte{saved.Params, {0, value}, {byte(source), value + 1}, {byte(5), value}, nil} {
			c.onFrame(session, protocol.Frame{Address: byte(source), Function: 0x24, Params: params})
		}
		if c.GetState().Attenuation[source-1].Phase != "writing" {
			t.Fatal("incorrect confirmation")
		}
		if response, _ := s.StartOutput(OutputRequest{Kind: "narrow", NarrowChannels: []int{1}, DurationSeconds: 30}); response.Code != "BUSY" {
			t.Fatal(response)
		}
		writeDeviceFrame(t, device, source, 0x24, []byte{byte(source), value})
		state = waitForState(t, c, func(v Snapshot) bool { return v.Attenuation[source-1].Phase == "saved" })
		if *state.Attenuation[source-1].Value != float64(value) {
			t.Fatal("wrong saved value")
		}
	}
}

func TestAttenuationExpiryAndGuards(t *testing.T) {
	c, device := localController(t)
	s := &InterfaceService{controller: c}
	for _, cmd := range []AttenuationCommand{attWrite(1, -1), attWrite(2, 1.2), attWrite(4, 11), attWrite(5, 9.999), attWrite(6, 40.001), attWrite(6, 10.1111), attWrite(7, 10), {Source: 3, Action: "write"}, {Source: 6, Action: "read"}, {Source: 5, Action: "auto"}} {
		if err := s.ConfigureAttenuation(cmd); err == nil {
			t.Fatal("invalid command accepted", cmd)
		}
	}
	s.ownerID = "remote"
	if err := s.ConfigureAttenuation(attWrite(1, 5)); err == nil {
		t.Fatal("overrode remote control")
	}
	s.ownerID = ""
	if err := c.BeginOutputStartup(); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureAttenuation(attWrite(5, 32)); err == nil {
		t.Fatal("changed during startup")
	}
	c.EndOutputStartup()
	expectOutputQuiet(t, device, 30*time.Millisecond)
	c.mu.RLock()
	session := c.active
	c.mu.RUnlock()
	for i := 1; i <= 2; i++ {
		if err := s.ConfigureAttenuation(attWrite(i, 5)); err != nil {
			t.Fatal(err)
		}
		readDeviceFrame(t, device)
	}
	c.onFrame(session, protocol.Frame{Address: 1, Function: 0x24, Ack: 3})
	c.checkReplyTimeouts(session, time.Now().Add(replyTimeout+time.Second))
	c.onFrame(session, protocol.Frame{Address: 2, Function: 0x24, Params: []byte{2, 5}})
	rows := c.GetState().Attenuation
	if rows[0].Phase != "error" || rows[0].Error == "" || !strings.Contains(rows[1].Error, "超时") || rows[1].Value != nil {
		t.Fatal(rows)
	}
	c.Disconnect()
	if err := s.ConfigureAttenuation(attWrite(6, 25)); err == nil {
		t.Fatal("offline write accepted")
	}
	if c.GetState().Attenuation != ([6]AttenuationState{}) {
		t.Fatal("stale value after disconnect")
	}
}

func TestAttenuationDigitalAndStartup(t *testing.T) {
	for _, restore := range []bool{true, false} {
		c, device := localController(t)
		s := &InterfaceService{controller: c}
		for _, src := range []int{5, 6} {
			if err := s.ConfigureAttenuation(attWrite(src, 12.345)); err != nil {
				t.Fatal(err)
			}
			f := readDeviceFrame(t, device)
			if f.Address != byte(src) || f.Function != 0x90 || protocol.Hex(f.Params) != "00 00 30 39" || c.GetState().Attenuation[src-1].Phase != "sent" {
				t.Fatal(f.Hex())
			}
		}
		want := "00 00 30 39"
		if restore {
			if err := s.ConfigureAttenuation(AttenuationCommand{Source: 6, Action: "auto"}); err != nil {
				t.Fatal(err)
			}
			want = "00 00 13 88"
		}
		req := SpecialRequest{Source: 6, Mode: 0x31, CenterMHz: 4500, DurationSeconds: 30}
		if strings.Contains(c.PreviewSpecial(req).RouteHint, "手动") == restore {
			t.Fatal("incorrect attenuation preview")
		}
		if err := c.StartSpecial(req); err != nil {
			t.Fatal(err)
		}
		f := readDeviceFrame(t, device)
		if f.Address != 6 || f.Function != 0x90 || protocol.Hex(f.Params) != want {
			t.Fatal(f.Hex())
		}
		if f = readDeviceFrame(t, device); f.Function != 0x31 {
			t.Fatal("duplicate attenuation frame", f.Hex())
		}
		c.Disconnect()
		if _, active := c.manualSignal06(); active {
			t.Fatal("manual override survived disconnect")
		}
	}
}
