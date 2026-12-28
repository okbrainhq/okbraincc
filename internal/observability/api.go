package observability

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"okbraincc/internal/config"
)

const preference = "observability.ssh.v1"

type settings struct {
	Host    string `json:"host"`
	Enabled bool   `json:"enabled"`
}

// The handler deliberately has no scheduler, startup hook, or /api/state data.
type Handler struct {
	cfg      config.Config
	read     func(context.Context, string) (*snapshot, error)
	mu       sync.Mutex
	cancel   context.CancelFunc
	revision int
}

func New(c config.Config) *Handler {
	h := &Handler{cfg: c, read: readSSH, revision: 1}
	if c.Mock {
		h.read = demo
	}
	return h
}

func (h *Handler) current() settings {
	raw, _ := h.cfg.Get(preference).([]byte)
	var s settings
	if json.Unmarshal(raw, &s) != nil || !validHost(s.Host) {
		if h.cfg.Mock {
			return settings{Host: "demo"}
		}
		return settings{}
	}
	return s
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	enc := json.NewEncoder(w)
	fail := func(status int, message string) {
		w.WriteHeader(status)
		enc.Encode(map[string]string{"error": message})
	}
	var body map[string]any
	if r.URL.RawQuery != "" || (r.Method == "POST" && (r.ContentLength > 1024 || json.NewDecoder(r.Body).Decode(&body) != nil)) {
		fail(400, "Invalid observability request.")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.current()
	switch r.Method + " " + r.URL.Path {
	case "POST /api/observability/settings":
		host, hok := body["host"].(string)
		enabled, eok := body["enabled"].(bool)
		if !hok || !eok || len(body) != 2 || ((enabled || host != "") && !validHost(host)) {
			fail(400, "Use a hostname or SSH alias only. Configure the user and port in SSH config.")
			return
		}
		s = settings{host, enabled}
		raw, _ := json.Marshal(s)
		if err := h.cfg.Set(preference, raw); err != nil {
			fail(500, "Could not save observability preferences.")
			return
		}
		if h.cancel != nil {
			h.cancel()
		}
		h.revision++
		fallthrough
	case "GET /api/observability/settings":
		enc.Encode(map[string]any{"host": s.Host, "enabled": s.Enabled, "mock": h.cfg.Mock, "revision": h.revision})
	case "POST /api/observability/snapshot":
		// Require the revision the tab actually saw; never silently follow another tab's host change.
		if !s.Enabled || body["revision"] != float64(h.revision) || len(body) != 1 {
			fail(409, "Observability settings changed or disabled.")
			return
		}
		if h.cancel != nil {
			fail(429, "A read is already in progress.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 7*time.Second)
		defer cancel()
		h.cancel = cancel
		h.mu.Unlock()
		data, err := h.read(ctx, s.Host)
		h.mu.Lock()
		h.cancel = nil
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			fail(504, "Snapshot read timed out.")
		case ctx.Err() != nil:
			fail(409, "Read cancelled.")
		case errors.Is(err, errInvalid):
			fail(422, "Invalid, oversized or unsupported snapshot.")
		case err != nil:
			fail(502, "Snapshot unavailable.")
		default:
			enc.Encode(map[string]any{"status": data.status(time.Now()), "snapshot": data})
		}
	default:
		fail(404, "API route not found.")
	}
}
