package clients

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
)

func (s *Service) Directory(target string) (string, bool) {
	var x *client
	switch target {
	case "okproxy-install", "okproxy-logs":
		x = s.proxy
	case "switch-install", "switch-logs":
		x = s.sw
	default:
		return "", false
	}
	if strings.HasSuffix(target, "-logs") {
		return filepath.Dir(x.log), true
	}
	if !s.cfg.Mock && exists(x.install) {
		return x.install, true
	}
	return filepath.Dir(x.install), true
}

func (s *Service) State(_ url.Values) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{s.proxy.key: s.snapshot(s.proxy), s.sw.key: s.snapshot(s.sw)}
}

func (s *Service) snapshot(x *client) map[string]any {
	settings := x.settings.fields()
	missing := x.settings.missing()
	settings["missingRequiredFieldNames"] = missing
	settings["hasRequiredRuntimeFields"] = len(missing) == 0
	configure := s.node.usable() && x.installed
	var detail any
	title := strings.ToUpper(x.kind[:1]) + x.kind[1:]
	if x.kind == "failed" {
		detail = x.message
	}
	if x.kind == "busy" {
		title = x.message
	}
	return map[string]any{
		"isEnabled": x.enabled, "isRunning": x.stop != nil, "isInstalled": x.installed, "isBusy": x.busy,
		"canConfigure": configure, "canRun": configure && len(missing) == 0,
		"status":   map[string]any{"kind": x.kind, "title": title, "detail": detail},
		"settings": settings, "paths": x.paths(), "nodeStatus": s.node.state(x.name),
		"latestLogLines": x.logFile.tail(), "lastOperationOutput": x.output.snapshot(),
	}
}

func object(body io.Reader) map[string]any {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil
	}
	if len(data) == 0 {
		return map[string]any{}
	}
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	return m
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	fail := func(code int, message string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
	}
	prefix, action, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/"), "/")
	if !ok || !strings.HasPrefix(r.URL.Path, "/api/") || r.Method != "POST" || (prefix != "okproxy" && prefix != "switch") {
		fail(404, "API route not found.")
		return
	}
	x := s.proxy
	if prefix == "switch" {
		x = s.sw
	}
	var patch map[string]any
	var enabled bool
	switch action {
	case "settings":
		patch = object(r.Body)
		if patch == nil {
			fail(400, "Invalid JSON body.")
			return
		}
	case "enabled", "start":
		body := object(r.Body)
		if action == "enabled" {
			enabled, ok = body["enabled"].(bool)
			if !ok {
				fail(400, "Expected { enabled: boolean }.")
				return
			}
		}
		if enabled || action == "start" {
			patch, _ = body["settings"].(map[string]any)
		}
	case "stop", "refresh", "setup", "update", "install-node", "update-node":
	default:
		fail(404, "API route not found.")
		return
	}
	state, err := s.handle(x, action, patch, enabled)
	if err != nil {
		fail(500, err.Error())
		return
	}
	if state == nil {
		fail(503, "Shutting down.")
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, x.key: state})
}

func (s *Service) handle(x *client, action string, patch map[string]any, enabled bool) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return nil, nil
	}
	if patch != nil {
		if err := s.apply(x, patch); err != nil {
			return nil, err
		}
	}
	switch action {
	case "enabled":
		if err := s.enable(x, enabled); err != nil {
			return nil, err
		}
	case "start":
		if !x.busy && x.stop == nil {
			s.refresh(x)
			s.start(x)
		}
	case "stop":
		s.stop(x)
	case "refresh":
		s.refresh(x)
	case "setup", "update", "install-node", "update-node":
		s.operate(x, action)
	}
	return s.snapshot(x), nil
}
