package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// Menu is a private, newline-delimited JSON channel over inherited pipes. The
// shell owns the sole write end of stdin. Closing it (including on crash)
// cancels the server, without a PID file, public quit endpoint or polling.
type Menu struct {
	output  *json.Encoder
	writeMu sync.Mutex
	wake    chan struct{}
	picking sync.Mutex
	nextID  uint64
	replies chan reply
}

type reply struct {
	ID   uint64 `json:"id"`
	Path string `json:"path"`
	Wake bool   `json:"wake"`
}

func Connect(ctx context.Context, cancel context.CancelFunc, in io.Reader, out io.Writer) *Menu {
	m := &Menu{output: json.NewEncoder(out), wake: make(chan struct{}, 1), replies: make(chan reply, 1)}
	go func() {
		defer cancel()
		decoder := json.NewDecoder(in)
		for {
			var r reply
			if decoder.Decode(&r) != nil {
				return
			}
			if r.Wake {
				select {
				case m.wake <- struct{}{}:
				default:
				}
			} else {
				select {
				case m.replies <- r:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return m
}

func (m *Menu) Send(event any) {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	_ = m.output.Encode(event)
}

func (s *Server) pickPath(w http.ResponseWriter, r *http.Request, obj map[string]any) {
	kind, ok := obj["kind"].(string)
	if !ok {
		fail(w, 400, "Expected { kind: 'okrun-app' | 'file' | 'directory' }.")
		return
	}
	current, _ := obj["currentPath"].(string)
	switch kind {
	case "file", "directory":
	case "okrun-app":
		if current == "" {
			current = s.okrun.state()["appPath"].(string)
		}
	default:
		fail(w, 400, fmt.Sprintf("Unknown picker kind: %s.", kind))
		return
	}
	cancelled := map[string]any{"cancelled": true, "path": nil}
	if s.cfg.Mock {
		send(w, 200, cancelled)
		return
	}
	m := s.menu
	if m == nil {
		fail(w, 503, "File selection requires the menu bar app.")
		return
	}
	if !m.picking.TryLock() {
		fail(w, 409, "A file picker is already open.")
		return
	}
	defer m.picking.Unlock()
	// Users may spend more than ten seconds in NSOpenPanel.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	m.nextID++
	m.Send(map[string]any{"id": m.nextID, "pick": kind, "currentPath": current})
	for {
		select {
		case <-r.Context().Done():
			return
		case answer := <-m.replies:
			if answer.ID != m.nextID {
				continue
			}
			if answer.Path == "" {
				send(w, 200, cancelled)
			} else {
				send(w, 200, map[string]any{"cancelled": false, "path": answer.Path})
			}
			return
		}
	}
}
