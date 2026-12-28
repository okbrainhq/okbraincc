package localai

import (
	"strconv"
	"strings"
)

const (
	readyPrefix = "OKBRAINCC_LOCAL_AI_READY "
	eventPrefix = "OKBRAINCC_LOCAL_AI_EVENT "
	serverLimit = 300
)

var events = map[string]string{
	"binding":               "Preparing listener…",
	"loading":               "Loading model and tokenizer…",
	"health":                "Checking the bound listener…",
	"generating":            "Chat request accepted; generating…",
	"chat-disconnected":     "Chat response interrupted by a disconnect or timeout.",
	"chat-failed":           "Chat generation failed.",
	"request-interrupted":   "Request handling was interrupted.",
	"model-id":              "Invalid API model ID. Use 1–128 letters, numbers, or . _ : / - characters.",
	"model-missing":         "Download or select a model first.",
	"model-folder":          "Choose an MLX LM chat folder with config, tokenizer and safetensors weights.",
	"model-template":        "This model has no chat template; choose a chat/instruction model.",
	"model-load":            "Could not load the model or tokenizer. Check that the model is compatible with MLX LM.",
	"runtime-unavailable":   "MLX runtime is unavailable. Check or reinstall the MLX runtime.",
	"health-failed":         "Startup health check failed.",
	"configuration-invalid": "Invalid server configuration.",
	"server-failed":         "Local AI server failed unexpectedly.",
}
var actions = map[string]string{"create": "create a listener for", "bind": "bind", "listen": "listen at"}
var reasons = map[string]string{"in-use": "Address already in use", "unavailable": "Address not available", "denied": "Permission denied", "failed": "Socket operation failed"}

func render(event, baseURL string) string {
	if msg := events[event]; msg != "" {
		return msg
	}
	action, reason, _ := strings.Cut(event, "-")
	if actions[action] != "" && reasons[reason] != "" {
		return "Could not " + actions[action] + " " + baseURL + ": " + reasons[reason] + "."
	}
	for _, route := range []string{"GET /health", "GET /v1/models", "POST /v1/chat/completions", "Other request"} {
		digits, ok := strings.CutPrefix(event, "http "+route+" ")
		if !ok || len(digits) != 3 {
			continue
		}
		status, err := strconv.Atoi(digits)
		if err == nil && status >= 100 && status <= 599 && !(route == "GET /health" && status == 200) {
			return route + " → " + digits
		}
	}
	return ""
}

// Only complete, printable ASCII records are eligible for the allowlist.
// Never log arbitrary Python output, even for an error or mismatched listener.
type serverStream struct {
	service               *Service
	line                  []byte
	discarded, mismatched bool
}

func (p *serverStream) Write(data []byte) (int, error) {
	for _, b := range data {
		if b == '\n' {
			if !p.discarded && len(p.line) > 0 {
				p.receive(string(p.line))
			}
			p.line = p.line[:0]
			p.discarded = false
		} else if !p.discarded {
			if len(p.line) == 256 || b < 32 || b > 126 {
				p.discarded = true
			} else {
				p.line = append(p.line, b)
			}
		}
	}
	return len(data), nil
}

func (p *serverStream) receive(record string) {
	s := p.service
	s.mu.Lock()
	defer s.mu.Unlock()
	baseURL := s.active.baseURL()
	if value, ok := strings.CutPrefix(record, readyPrefix); ok {
		if s.activity == "stopping" || p.mismatched {
			return
		}
		if value != baseURL {
			p.mismatched = true
			s.serverLine("Unexpected listener endpoint; expected " + baseURL + ". Stopping the server.")
			s.cancel()
		} else if s.activity == "starting" {
			s.serverLine("Ready · " + baseURL)
			s.activity = "serving"
			s.message = "Local AI is running at " + baseURL + "."
		}
	} else if event, ok := strings.CutPrefix(record, eventPrefix); ok {
		if text := render(event, baseURL); text != "" {
			s.serverLine(text)
		}
	}
}

func (s *Service) serverLine(text string) {
	s.lines = append(s.lines, text)
	if len(s.lines) > serverLimit {
		s.lines = s.lines[1:]
		s.trimmed = true
	}
}

func (s *Service) serverText() string {
	text := strings.Join(s.lines, "\n")
	if s.trimmed {
		return "[Earlier server output was trimmed.]\n" + text
	}
	return text
}

func (s *Service) start(approved *endpoint) {
	if s.activity != "" || !s.ready || s.cfg.ModelPath == nil {
		return
	}
	ep, err := s.cfg.endpoint()
	if err != nil {
		s.message = err.Error()
		return
	}
	if approved != nil && *approved != ep {
		s.message = "The endpoint changed to " + ep.baseURL() + ". Review it before starting Local AI."
		return
	}
	if !ep.loopback && approved == nil {
		s.message = "Confirm trusted-network access before starting Local AI at " + ep.baseURL() + "."
		return
	}
	if !s.save() {
		return
	}
	s.failed = false
	s.active = &ep
	s.activity = "starting"
	s.message = "Starting Local AI and loading the model…"
	s.serverLine("Starting Local AI at " + ep.baseURL() + "…")
	cmd, err := s.local.serve(s.cfg, approved, false)
	if err == nil {
		cmd.Env = append(cmd.Env, "OKBRAINCC_SERVER_CONSOLE=1")
		if s.launch(cmd, 0, &serverStream{service: s}, s.finishServer) == nil {
			return
		}
	}
	reason := "Could not launch the server process."
	if err != nil {
		reason = err.Error()
	}
	s.message = "Could not start Local AI at " + ep.baseURL() + ": " + reason
	s.serverLine(s.message)
	s.failed = true
	s.active = nil
	s.activity = ""
}

func (s *Service) canStop() bool { return s.activity == "starting" || s.activity == "serving" }

func (s *Service) stop() {
	if !s.canStop() {
		return
	}
	s.activity = "stopping"
	s.message = "Stopping Local AI…"
	s.serverLine(s.message)
	s.cancel()
}

func (s *Service) finishServer(r result) {
	if r.readFailed {
		s.serverLine("Could not read all server output.")
	}
	if s.activity == "stopping" {
		s.message = "Local AI stopped at " + s.active.baseURL() + "."
		s.serverLine("Local AI stopped (" + r.description() + ").")
	} else {
		problem := "Local AI exited unexpectedly"
		if s.activity == "starting" {
			problem = "Local AI could not start"
		}
		s.message = problem + " at " + s.active.baseURL() + ". See the Server Console."
		s.serverLine(problem + " (" + r.description() + ").")
		s.failed = true
	}
	s.active = nil
}
