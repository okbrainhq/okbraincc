package control

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"okbraincc/internal/config"
)

type fake struct {
	key, dir string
	last     *http.Request
}

func (*fake) Start()                                             {}
func (*fake) Close()                                             {}
func (f *fake) State(q url.Values) map[string]any                { return map[string]any{f.key: q.Get("dbRunId")} }
func (f *fake) Directory(target string) (string, bool)           { return f.dir, true }
func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) { f.last = r; w.WriteHeader(204) }

func fixture(t *testing.T) *Server {
	t.Helper()
	home := t.TempDir()
	c := config.Config{Home: home, Env: "dev", Mock: true}
	release, err := c.OpenPreferences()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	service := func(key string) *fake { return &fake{key: key, dir: filepath.Join(home, key)} }
	return New(c, Services{Backup: service("backups"), Clients: service("okproxy"), Maintenance: service("dbMaintenance"), LocalAI: service("localAI")}, fstest.MapFS{"index.html": {Data: []byte("__OKBRAINCC_TOKEN__")}}, 4772, nil)
}

func call(s *Server, method, path, body string, change func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = s.address
	r.Header.Set("X-OkBrainCC-Token", s.token)
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestLoopbackGuards(t *testing.T) {
	s := fixture(t)
	if len(s.token) != 64 || s.token == fixture(t).token {
		t.Fatal("invalid per-launch token")
	}
	for _, tc := range []struct {
		method, path string
		status       int
		change       func(*http.Request)
	}{
		{"GET", "/", 200, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }},
		{"GET", "/api/health", 403, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }},
		{"GET", "/api/health", 403, func(r *http.Request) { r.Header.Set("Origin", "null") }},
		{"GET", "/api/health", 200, func(r *http.Request) { r.Host = "LOCALHOST:4772"; r.Header.Set("Origin", "http://localhost:4772") }},
		{"GET", "/api/health", 403, func(r *http.Request) { r.Host = "localhost:4771" }},
		{"POST", "/api/okrun/settings", 403, func(r *http.Request) { r.Header.Add("X-OkBrainCC-Token", s.token) }},
		{"POST", "/api/okrun/settings", 403, func(r *http.Request) {
			r.Header.Add("Origin", "http://localhost:4772")
			r.Header.Add("Origin", "http://localhost:4771")
		}},
		{"POST", "/api/okrun/settings", 501, func(r *http.Request) { r.TransferEncoding = []string{"chunked"} }},
		{"POST", "/api/okrun/settings", 413, func(r *http.Request) { r.ContentLength = (1 << 20) + 1 }},
		{"OPTIONS", "/api/state", 403, func(r *http.Request) { r.Header.Del("X-OkBrainCC-Token") }},
		{"GET", "/assets/%2e%2e/app.js", 404, nil},
		{"GET", "/api/unregistered", 404, nil},
	} {
		w := call(s, tc.method, tc.path, "", tc.change)
		if w.Code != tc.status {
			t.Errorf("%s %s: %d, want %d: %s", tc.method, tc.path, w.Code, tc.status, w.Body)
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Referrer-Policy") != "no-referrer" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Fatal(w.Header())
		}
	}
	if w := call(s, "GET", "/", "", nil); w.Body.String() != s.token {
		t.Fatal(w.Body)
	}
	if w := call(s, "HEAD", "/index.html", "", nil); w.Body.Len() != 0 || w.Header().Get("Content-Length") != "64" {
		t.Fatal(w)
	}
}

func TestServicesAndState(t *testing.T) {
	s := fixture(t)
	for path, mod := range map[string]Service{"/api/backups/prodbox/run": s.Backup, "/api/db-maintenance/cleanup": s.Maintenance, "/api/local-ai/start": s.LocalAI, "/api/okproxy/setup": s.Clients, "/api/switch/refresh": s.Clients} {
		body := `{"test":true}`
		w := call(s, "POST", path, body, nil)
		if w.Code != 204 {
			t.Fatal(path, w.Code)
		}
		req := mod.(*fake).last
		b, err := io.ReadAll(req.Body)
		if req.URL.Path != path || err != nil || string(b) != body {
			t.Fatal(req, err, string(b))
		}
	}
	w := call(s, "GET", "/api/state?dbRunId=selected", "", nil)
	var state map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if state["dbMaintenance"] != "selected" || state["app"].(map[string]any)["address"] != "127.0.0.1:4772" {
		t.Fatal(state)
	}
	for _, bad := range []string{"null", "[]", "{}{}", "{invalid"} {
		if call(s, "POST", "/api/db-maintenance/cleanup", bad, nil).Code != 400 {
			t.Error(bad)
		}
	}
	for _, target := range []string{"okproxy-install", "switch-logs", "backup-sandbox"} {
		if call(s, "POST", "/api/system/open-dir", `{"target":"`+target+`"}`, nil).Code != 200 {
			t.Fatal(target)
		}
	}
	if call(s, "POST", "/api/system/open-dir", `{"target":"../../"}`, nil).Code != 400 {
		t.Fatal("non-allowlisted target")
	}
	if call(s, "POST", "/api/system/pick-path", `{"kind":"write"}`, nil).Code != 400 {
		t.Fatal("invalid picker")
	}
	if files, err := os.ReadDir(s.cfg.Home); err != nil || len(files) > 0 {
		t.Fatal("mock touched disk", err)
	}
}

func TestOKRun(t *testing.T) {
	s := fixture(t)
	l := s.okrun
	if l.enabled || l.path != "/Applications/OkrunVM-dev.app" {
		t.Fatal(l)
	}
	prod := s.cfg
	prod.Env = "prod"
	if p := newLauncher(prod); !p.enabled || p.path != "/Applications/OkrunVM.app" {
		t.Fatal(p)
	}
	l.cfg.Mock = false // synthetic bundle and fake `open`; preferences remain in memory
	var opened []string
	l.open = func(_ context.Context, path string) error { opened = append(opened, path); return nil }
	app := filepath.Join(s.cfg.Home, "Fake VM.app")
	if err := os.Mkdir(app, 0700); err != nil {
		t.Fatal(err)
	}
	settings, _ := json.Marshal(map[string]any{"appPath": " " + app + " ", "autorunEnabled": true})
	if w := call(s, "POST", "/api/okrun/settings", string(settings), nil); w.Code != 200 || l.path != app {
		t.Fatal(w)
	}
	l.autorun(context.Background())
	if w := call(s, "POST", "/api/okrun/start", "", nil); w.Code != 200 || l.status != "launched" || len(opened) != 2 || opened[1] != app {
		t.Fatal(w, opened)
	}
	call(s, "POST", "/api/okrun/settings", `{"appPath":"/not-an-app","autorunEnabled":false}`, nil)
	if w := call(s, "POST", "/api/okrun/start", "", nil); w.Code != 400 || l.status != "failed" || len(opened) != 2 {
		t.Fatal(w)
	}
	call(s, "POST", "/api/okrun/settings", `{"resetDefault":true}`, nil)
	if l.path != l.defaultPath || l.status != "idle" || l.enabled {
		t.Fatal(l)
	}
}

func TestPrivateMenuPipe(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	in, write := io.Pipe()
	defer in.Close()
	defer write.Close()
	out, events := io.Pipe()
	defer out.Close()
	defer events.Close()
	s := fixture(t)
	s.cfg.Mock = false
	s.menu = Connect(ctx, cancel, in, events)
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- call(s, "POST", "/api/system/pick-path", `{"kind":"okrun-app"}`, func(r *http.Request) { *r = *r.WithContext(ctx) })
	}()
	var request struct {
		ID                int
		Pick, CurrentPath string
	}
	if err := json.NewDecoder(out).Decode(&request); err != nil || request.Pick != "okrun-app" || request.CurrentPath != s.okrun.defaultPath {
		t.Fatal(err, request)
	}
	if w := call(s, "POST", "/api/system/pick-path", `{"kind":"file"}`, nil); w.Code != 409 {
		t.Fatal(w)
	}
	enc := json.NewEncoder(write)
	enc.Encode(map[string]bool{"wake": true})
	select {
	case <-s.menu.wake:
	case <-ctx.Done():
		t.Fatal("no wake event")
	}
	enc.Encode(reply{ID: 999, Path: "stale"})
	enc.Encode(reply{ID: uint64(request.ID), Path: "/fake.app"})
	select {
	case w := <-result:
		if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte("/fake.app")) {
			t.Fatal(w)
		}
	case <-ctx.Done():
		t.Fatal("picker did not return")
	}
	write.Close()
	<-ctx.Done()
	if ctx.Err() != context.Canceled {
		t.Fatal("parent EOF did not stop backend")
	}
}
