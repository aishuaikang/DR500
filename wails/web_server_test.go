//go:build server

package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"dr500/internal/gnss"
)

func TestWebEntryAndAccess(t *testing.T) {
	controller := NewController()
	s := newInterfaceService(controller, t.TempDir())
	defer s.close()
	s.settings.TCP.Token = "never-export-this"
	s.settings.MQTT.Password = "never-export-this"
	server := webHandler(s, new(gnss.Receiver))
	request := func(method, path, content, origin, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://192.0.2.1"+path, strings.NewReader(body))
		if content != "" {
			req.Header.Set("Content-Type", content)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code == 401 || response.Header().Get("WWW-Authenticate") != "" {
			t.Fatalf("%s %s requested login", method, path)
		}
		return response
	}
	for _, path := range []string{"/", "/map/leaflet/leaflet.js", "/map/map.css", "/map/map.js", "/map/layers.js", "/assets/signal.svg", "/api/position"} {
		res := request("GET", path, "", "", "")
		if res.Code != 200 {
			t.Fatalf("public %s: %d", path, res.Code)
		}
		if path == "/" && (!strings.Contains(res.Body.String(), "/map/map.js") || !strings.Contains(res.Body.String(), "#operation")) {
			t.Fatal("missing map or console entry")
		}
		if path == "/" && (!strings.Contains(res.Body.String(), "信号控制系统") || strings.Contains(res.Body.String(), "DR500")) {
			t.Fatal("unexpected map branding")
		}
		if path == "/api/position" {
			var position gnss.Position
			if err := json.Unmarshal(res.Body.Bytes(), &position); err != nil || position.Status != "disconnected" || position.Fix != nil || res.Header().Get("Cache-Control") != "no-store" {
				t.Fatal(res.Body.String(), err)
			}
		}
	}
	for _, path := range []string{"/operation.html", "/maintenance.html", "/interface-settings.html", "/logs.html", "/log-detail.html", "/api.js", "/dock.css", "/api/state", "/api/logs.txt"} {
		r := request("GET", path, "", "", "")
		if r.Code != 200 || strings.Contains(r.Body.String(), "never-export-this") {
			t.Fatalf("anonymous %s: %d or exposed a transport secret", path, r.Code)
		}
		if path == "/operation.html" && r.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
			t.Fatal("console must be embeddable only by this board")
		}
		if strings.HasSuffix(path, ".html") && (!strings.Contains(r.Body.String(), "信号控制系统") || strings.Contains(r.Body.String(), "DR500")) {
			t.Fatalf("unexpected branding in %s", path)
		}
		if path == "/api.js" && strings.Contains(r.Body.String(), "/wails/runtime.js") {
			t.Fatal("browser loaded desktop runtime")
		}
	}
	for _, tc := range []struct {
		content, origin string
		want            int
	}{
		{"application/json", "", 200},
		{"application/json", "http://other.example", 403},
		{"text/plain", "", 415},
		{"application/json", "http://192.0.2.1", 200},
	} {
		r := request("POST", "/api/preview", tc.content, tc.origin, `{"kind":"narrow","durationSeconds":30,"narrowChannels":[1]}`)
		if r.Code != tc.want {
			t.Fatalf("%+v: %d %s", tc, r.Code, r.Body)
		}
	}
	if res := request("POST", "/api/StartSpecial", "application/json", "", "{}"); res.Code != 400 {
		t.Fatal("unexpected direct method access")
	}
	if state := controller.GetState(); state.OutputLocked || state.Connection.Phase != "disconnected" {
		t.Fatal("web preview must not connect or change output")
	}
}
