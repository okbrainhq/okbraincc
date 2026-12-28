package localai

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (s *Service) State(_ url.Values) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{"localAI": s.snapshot()}
}

func (s *Service) snapshot() map[string]any {
	var activity, endpointInfo, endpointError, modelPath, failure any
	if s.cfg.ModelPath != nil {
		modelPath = *s.cfg.ModelPath
	}
	if s.failure != nil {
		failure = map[string]any{"step": s.failure.step, "reason": s.failure.reason}
	}
	ep, err := s.cfg.endpoint()
	if s.active != nil {
		ep, err = *s.active, nil
	}
	if err != nil {
		endpointError = err.Error()
	} else {
		endpointInfo = map[string]any{"ip": ep.ip, "port": ep.port, "authority": ep.authority(), "baseURL": ep.baseURL(), "isLoopback": ep.loopback}
	}
	needsConfig := !s.ready || s.cfg.ModelPath == nil
	title, tone, message := "", "blue", s.message
	if s.activity != "" {
		activity = s.activity
	}
	switch s.activity {
	case "serving":
		title, tone, message = "Running", "green", "Accepting API requests."
	case "starting":
		title = "Starting"
	case "stopping":
		title = "Stopping"
	case "checking":
		title = "Checking Runtime"
	case "setup":
		title = "Setting Up Runtime"
	case "download":
		title = "Downloading Model"
	default:
		switch {
		case s.failed:
			title, tone = "Server Failed", "red"
		case needsConfig:
			title, tone = "Setup Required", "amber"
		default:
			title, tone = "Stopped", "muted"
		}
	}
	return map[string]any{
		"supportsMLX": s.local.supportsMLX, "modelRepo": modelRepo, "activity": activity,
		"statusTitle": title, "statusTone": tone, "runtimeReady": s.ready, "needsConfiguration": needsConfig,
		"busy": activity != nil, "canStop": s.canStop(), "serverFailed": s.failed, "setupCancelling": s.cancelling, "message": message,
		"endpoint": endpointInfo, "endpointError": endpointError, "isActive": s.active != nil, "networkWarning": networkWarning,
		"settings":     map[string]any{"bindIP": s.cfg.BindIP, "port": s.cfg.Port, "modelID": s.cfg.ModelID, "modelPath": modelPath},
		"setupFailure": failure, "setupConsole": s.setupLog.text(), "serverConsole": s.serverText(), "logs": s.logs.text(),
	}
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if r.Method == http.MethodPost && r.Body != nil {
		b, err := io.ReadAll(r.Body) // request size is limited by the control center
		if err == nil && len(b) == 0 {
			body = map[string]any{}
		} else if err != nil || json.Unmarshal(b, &body) != nil {
			body = nil
		}
	}
	code, response := s.handle(r.Method, r.URL.Path, body)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(response)
}

func apiError(code int, message string) (int, map[string]any) {
	return code, map[string]any{"error": message}
}

func (s *Service) handle(method, path string, body map[string]any) (int, map[string]any) {
	if method != http.MethodPost {
		return apiError(404, "API route not found.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return apiError(503, "Local AI is shutting down.")
	}
	code := 200
	switch path {
	case "/api/local-ai/check":
		s.check(time.Minute)
	case "/api/local-ai/setup":
		s.setup(0)
	case "/api/local-ai/cancel-setup":
		s.cancelSetup()
	case "/api/local-ai/download":
		s.download()
	case "/api/local-ai/select-model":
		model, _ := body["path"].(string)
		model = strings.TrimSpace(model)
		if model == "" {
			return apiError(400, "Expected { path: string }.")
		}
		if s.activity != "" {
			return apiError(409, "Cannot select model while Local AI is busy.")
		}
		s.setModel(s.local.modelPath(model))
	case "/api/local-ai/settings":
		if body == nil {
			return apiError(400, "Invalid JSON body.")
		}
		if s.activity != "" {
			return apiError(409, "Cannot change settings while Local AI is busy.")
		}
		s.apply(body)
		if v, ok := body["modelPath"].(string); ok {
			s.cfg.ModelPath = nil
			if v = strings.TrimSpace(v); v != "" {
				model := s.local.expand(v)
				s.cfg.ModelPath = &model
			}
		}
		if !s.save() {
			code = 500
		}
	case "/api/local-ai/start":
		if s.activity == "" {
			s.apply(body)
		}
		ep, err := s.cfg.endpoint()
		if err != nil {
			return apiError(400, err.Error())
		}
		if !ep.loopback {
			confirmed, _ := body["confirmNonLoopback"].(bool)
			expected, provided := body["expectedBaseURL"]
			if !confirmed || (provided && expected != ep.baseURL()) {
				return 409, map[string]any{"ok": false, "requiresConfirmation": true, "baseURL": ep.baseURL(), "warning": networkWarning, "localAI": s.snapshot()}
			}
			s.start(&ep)
		} else {
			s.start(nil)
		}
	case "/api/local-ai/stop":
		s.stop()
	default:
		return apiError(404, "API route not found.")
	}
	return code, map[string]any{"ok": code == 200, "localAI": s.snapshot()}
}

func (s *Service) apply(body map[string]any) {
	if v, ok := body["bindIP"].(string); ok {
		s.cfg.BindIP = v
	}
	if v, ok := body["port"].(string); ok {
		s.cfg.Port = v
	}
	if v, ok := body["modelID"].(string); ok {
		s.cfg.ModelID = v
	}
}
