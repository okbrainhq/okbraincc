// Package control serves the local Control Center. The same handler is used by
// the app bundle, the standalone server and the loopback integration tests.
package control

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"okbraincc/internal/config"
	"okbraincc/internal/observability"
)

type Service interface {
	http.Handler
	Start()
	Close()
	State(url.Values) map[string]any
}

type DirectoryService interface {
	Service
	Directory(string) (string, bool)
}

type Services struct {
	Backup, Clients      DirectoryService
	Maintenance, LocalAI Service
}

type Server struct {
	Services
	cfg            config.Config
	assets         fs.FS
	port           int
	address, token string
	menu           *Menu
	okrun          *launcher
	observability  http.Handler
	// Drain calls which entered a store before closing it. Don't hold the
	// lock while waiting for request bodies or a user at a native panel.
	gate     sync.RWMutex
	stopping bool
}

func New(c config.Config, services Services, assets fs.FS, port int, menu *Menu) *Server {
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		panic(err)
	}
	return &Server{Services: services, cfg: c, assets: assets, menu: menu, port: port,
		address: "127.0.0.1:" + strconv.Itoa(port), token: hex.EncodeToString(token[:]), okrun: newLauncher(c), observability: observability.New(c)}
}

func (s *Server) URL() string { return "http://" + s.address + "/" }

// Run owns both the listener and the lifetime of all managed services. No
// shutdown HTTP route: only signals and EOF on the private menu pipe can quit.
func (s *Server) Run(ctx context.Context, listener net.Listener, ready func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := &http.Server{
		Handler: s, MaxHeaderBytes: 64 << 10, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
		DisableGeneralOptionsHandler: true,
		BaseContext:                  func(net.Listener) context.Context { return ctx },
	}
	server.SetKeepAlivesEnabled(false)
	var wake <-chan struct{}
	if s.menu != nil {
		wake = s.menu.wake
	}
	s.Backup.Start()
	s.Maintenance.Start()
	s.Clients.Start()
	s.LocalAI.Start()
	launched := make(chan struct{})
	go func() { defer close(launched); s.okrun.autorun(ctx) }()
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	ready()
	var err error
running:
	for {
		select {
		case err = <-result:
			break running
		case <-ctx.Done():
			break running
		case <-wake:
			for _, service := range []Service{s.Backup, s.Maintenance} {
				if w, ok := service.(interface{ Wake() }); ok {
					w.Wake()
				}
			}
		}
	}
	cancel()
	server.Close()
	s.gate.Lock()
	s.stopping = true
	s.gate.Unlock()
	// No short SIGKILL timeout: cancelling maintenance may have to restore
	// writers remotely before its transport is safe to reap.
	if active, ok := s.Maintenance.(interface{ IsRunning() bool }); ok && active.IsRunning() && s.menu != nil {
		s.menu.Send(map[string]string{"shutdown": "Stopping maintenance and restoring configured writers…"})
	}
	var wg sync.WaitGroup
	for _, service := range []Service{s.Maintenance, s.Backup, s.LocalAI, s.Clients} {
		wg.Add(1)
		go func() { defer wg.Done(); service.Close() }()
	}
	wg.Wait()
	<-launched
	return err
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'")
	if len(r.TransferEncoding) > 0 {
		fail(w, 501, "Chunked requests are not supported.")
		return
	}
	const maxBody = 1 << 20
	if r.ContentLength > maxBody {
		fail(w, 413, "Request body exceeds 1 MiB limit.")
		return
	}
	if err := s.authorize(r); err != nil {
		fail(w, 403, err.Error())
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		fail(w, 400, "Truncated request body.")
		return
	}
	path := r.URL.Path
	if !strings.HasPrefix(path, "/api/") && (r.Method == "GET" || r.Method == "HEAD") {
		s.asset(w, r)
		return
	}
	obj := map[string]any{}
	if r.Method == "POST" && len(body) > 0 {
		if json.Unmarshal(body, &obj) != nil || obj == nil {
			fail(w, 400, "Invalid JSON body.")
			return
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if path == "/api/system/pick-path" && r.Method == "POST" {
		s.pickPath(w, r, obj)
		return
	}
	s.gate.RLock()
	defer s.gate.RUnlock()
	if s.stopping || r.Context().Err() != nil {
		fail(w, 503, "Shutting down…")
		return
	}
	switch {
	case path == "/api/health" && r.Method == "GET":
		info := s.appState()
		info["app"], info["ok"] = info["name"], true
		delete(info, "name")
		delete(info, "address")
		delete(info, "shutdownMessage")
		send(w, 200, info)
	case path == "/api/state" && r.Method == "GET":
		state := map[string]any{"app": s.appState(), "okrun": s.okrun.state()}
		q := r.URL.Query()
		for _, service := range []Service{s.Clients, s.Backup, s.Maintenance, s.LocalAI} {
			maps.Copy(state, service.State(q))
		}
		send(w, 200, state)
	case path == "/api/okrun/settings" && r.Method == "POST":
		s.okrun.settings(w, obj)
	case path == "/api/okrun/start" && r.Method == "POST":
		s.okrun.start(w, r.Context())
	case path == "/api/system/open-dir" && r.Method == "POST":
		s.openDir(w, r.Context(), obj)
	case strings.HasPrefix(path, "/api/observability/"):
		s.observability.ServeHTTP(w, r)
	case strings.HasPrefix(path, "/api/backups/"):
		s.Backup.ServeHTTP(w, r)
	case strings.HasPrefix(path, "/api/db-maintenance/"):
		s.Maintenance.ServeHTTP(w, r)
	case strings.HasPrefix(path, "/api/local-ai/"):
		s.LocalAI.ServeHTTP(w, r)
	case strings.HasPrefix(path, "/api/okproxy/"), strings.HasPrefix(path, "/api/switch/"):
		s.Clients.ServeHTTP(w, r)
	default:
		fail(w, 404, "API route not found.")
	}
}

func (s *Server) appState() map[string]any {
	display := "Prod"
	if s.cfg.Env == "dev" {
		display = "Dev"
	}
	return map[string]any{"name": s.cfg.AppName(), "env": s.cfg.Env, "envDisplay": display,
		"port": s.port, "url": s.URL(), "address": s.address, "mockMode": s.cfg.Mock,
		"isShuttingDown": s.stopping, "shutdownMessage": "Shutting down…"}
}

func (s *Server) authorize(r *http.Request) error {
	localhost := "localhost:" + strconv.Itoa(s.port)
	host := strings.ToLower(r.Host)
	if r.URL.IsAbs() || (host != s.address && host != localhost) {
		return errors.New("Forbidden Host header.")
	}
	origin := strings.ToLower(r.Header.Get("Origin"))
	if len(r.Header.Values("Origin")) > 1 || (origin != "" && origin != "http://"+s.address && origin != "http://"+localhost) {
		return errors.New("Cross-origin requests are forbidden.")
	}
	safe := r.Method == "GET" || r.Method == "HEAD"
	site := strings.ToLower(r.Header.Get("Sec-Fetch-Site"))
	navigation := safe && !strings.HasPrefix(r.URL.Path, "/api/") && (site == "same-site" || site == "cross-site")
	if len(r.Header.Values("Sec-Fetch-Site")) > 1 || (!navigation && site != "" && site != "same-origin" && site != "none") {
		return errors.New("Cross-site requests are forbidden.")
	}
	if !safe {
		tokens := r.Header.Values("X-OkBrainCC-Token")
		if len(tokens) != 1 || subtle.ConstantTimeCompare([]byte(tokens[0]), []byte(s.token)) != 1 {
			return errors.New("Missing or invalid X-OkBrainCC-Token header.")
		}
	}
	return nil
}

var assets = map[string]string{
	"index.html": "text/html; charset=utf-8", "style.css": "text/css; charset=utf-8",
	"observability.js": "application/javascript; charset=utf-8",
	"app.js":           "application/javascript; charset=utf-8", "assets/jetbrains-mono.woff2": "font/woff2",
	"assets/jetbrains-mono-OFL.txt": "text/plain; charset=utf-8",
}

func (s *Server) asset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	contentType, ok := assets[name]
	if !ok {
		fail(w, 404, "Not found.")
		return
	}
	b, err := fs.ReadFile(s.assets, name)
	if err != nil {
		fail(w, 500, "WebUI assets not found. Rebuild the app bundle.")
		return
	}
	if name == "index.html" {
		b = bytes.ReplaceAll(b, []byte("__OKBRAINCC_TOKEN__"), []byte(s.token))
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	if r.Method != "HEAD" {
		w.Write(b)
	}
}

func fail(w http.ResponseWriter, status int, message string) {
	send(w, status, map[string]string{"error": message})
}
func send(w http.ResponseWriter, status int, value any) {
	b, err := json.Marshal(value)
	if err != nil {
		b, status = []byte(`{"error":"Internal JSON encoding error."}`), 500
	}
	w.WriteHeader(status)
	w.Write(b)
}
