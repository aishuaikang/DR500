//go:build server

package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dr500/internal/gnss"
)

//go:embed frontend web
var webAssets embed.FS

func webHandler(s *InterfaceService, receiver *gnss.Receiver) http.Handler {
	site := http.NewServeMux()
	site.HandleFunc("GET /{$}", webFile("web/map/index.html"))
	site.HandleFunc("GET /index.html", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/", http.StatusFound) })
	site.HandleFunc("GET /favicon.ico", webFile("frontend/assets/signal.svg"))
	site.HandleFunc("GET /api/position", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, receiver.Position(time.Now()), nil)
	})
	maps, _ := fs.Sub(webAssets, "web/map")
	site.Handle("GET /map/", http.StripPrefix("/map/", http.FileServerFS(maps)))

	// The browser adapter reuses the desktop views and exposes only the actions below.
	site.HandleFunc("GET /operation.html", webFile("frontend/index.html"))
	site.HandleFunc("GET /dock.css", webFile("web/dock.css"))
	site.HandleFunc("GET /api.js", webFile("web/console.js"))
	site.HandleFunc("GET /api/state", s.webState)
	site.HandleFunc("POST /api/{action}", s.webAction)
	site.HandleFunc("GET /api/logs.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=signal_log.txt")
		io.WriteString(w, s.controller.logText())
	})
	pages, _ := fs.Sub(webAssets, "frontend")
	site.Handle("GET /", http.FileServerFS(pages))
	protected := http.NewCrossOriginProtection().Handler(site)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		if r.URL.Path == "/operation.html" {
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
		}
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("Cache-Control", "no-cache")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		protected.ServeHTTP(w, r)
	})
}

func webFile(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, webAssets, name) }
}

func sendJSON(w http.ResponseWriter, data any, err error) {
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(data)
}

func (s *InterfaceService) webState(w http.ResponseWriter, r *http.Request) {
	view := r.URL.Query().Get("view")
	s.mu.Lock()
	tag := fmt.Sprintf(`"%s-%d-%d"`, s.instanceID, s.seq, s.latest.Revision)
	if r.Header.Get("If-None-Match") == tag {
		s.mu.Unlock()
		w.WriteHeader(http.StatusNotModified)
		return
	}
	state := s.overviewLocked(view == "logs" || view == "maintenance")
	s.mu.Unlock()
	if view == "logs" {
		state.Logs = nil
	}
	w.Header().Set("ETag", tag)
	w.Header().Set("X-Board-Time", strconv.FormatInt(time.Now().UnixMilli(), 10))
	sendJSON(w, state, nil)
}

func (s *InterfaceService) webAction(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "请求需要 JSON 格式", http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAPIFrameBytes))
	if err != nil || !json.Valid(body) {
		http.Error(w, "请求内容无效", http.StatusBadRequest)
		return
	}
	value, err := s.invokeWeb(r.PathValue("action"), body)
	sendJSON(w, value, err)
}

func (s *InterfaceService) invokeWeb(action string, body []byte) (any, error) {
	c := s.controller
	switch action {
	case "connect":
		var address struct {
			Host string
			Port int
		}
		if err := json.Unmarshal(body, &address); err != nil {
			return nil, err
		}
		return nil, s.ConnectDevice(address.Host, address.Port)
	case "disconnect":
		return nil, s.DisconnectDevice()
	case "version":
		return nil, s.QueryDeviceVersion()
	case "attenuation":
		var request AttenuationCommand
		if err := json.Unmarshal(body, &request); err != nil {
			return nil, err
		}
		return nil, s.ConfigureAttenuation(request)
	case "settings":
		var settings ConnectionSettings
		if err := json.Unmarshal(body, &settings); err != nil {
			return nil, err
		}
		return nil, s.SaveConnectionSettings(settings)
	case "preview", "start":
		var request OutputRequest
		if err := json.Unmarshal(body, &request); err != nil {
			return nil, err
		}
		if action == "preview" {
			return s.PreviewOutput(request)
		}
		return s.StartOutput(request)
	case "stop":
		return s.StopOutput()
	case "clear-logs":
		c.ClearLog()
		return nil, nil
	case "hide-heartbeats", "show-frames":
		var enabled bool
		if err := json.Unmarshal(body, &enabled); err != nil {
			return nil, err
		}
		if action == "hide-heartbeats" {
			return nil, c.SetHideHeartbeatLogs(enabled)
		}
		return nil, c.SetShowLogFrames(enabled)
	case "log-level":
		var level string
		if err := json.Unmarshal(body, &level); err != nil {
			return nil, err
		}
		return nil, c.ToggleLogLevel(level)
	case "log-detail":
		var id uint64
		if err := json.Unmarshal(body, &id); err != nil {
			return nil, err
		}
		entry, err := c.retainedLog(id)
		if err != nil {
			return nil, err
		}
		detail := LogDetail{ID: id, Revision: id, Entry: entry}
		detail.Fields, err = explainLogEntry(entry)
		if err != nil {
			detail.Error = err.Error()
		}
		return detail, nil
	default:
		return nil, errors.New("不支持的操作")
	}
}
