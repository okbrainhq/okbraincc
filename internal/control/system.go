package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"okbraincc/internal/config"
)

const appPathKey = "okrunAppPath"
const autorunKey = "okrunAutorunEnabled"

type launcher struct {
	mu                        sync.Mutex
	cfg                       config.Config
	path, defaultPath, status string
	message                   any
	enabled                   bool
	open                      func(context.Context, string) error
}

func newLauncher(c config.Config) *launcher {
	def := "/Applications/OkrunVM.app"
	if c.Env == "dev" {
		def = "/Applications/OkrunVM-dev.app"
	}
	path, _ := c.Get(appPathKey).(string)
	if path == "" {
		path = def
	}
	enabled, ok := c.Get(autorunKey).(bool)
	if !ok {
		enabled = c.Env == "prod"
	}
	return &launcher{cfg: c, path: path, defaultPath: def, enabled: enabled, status: "idle",
		open: func(ctx context.Context, path string) error {
			return open(ctx, "-a", path)
		}}
}

func open(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, "/usr/bin/open", args...).CombinedOutput(); err != nil {
		if msg := strings.TrimSpace(string(output)); msg != "" {
			return errors.New(msg)
		}
		return err
	}
	return nil
}

func (l *launcher) exists(path string) bool {
	if l.cfg.Mock || !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".app") {
		return false
	}
	stat, err := os.Stat(path)
	return err == nil && stat.IsDir()
}

func (l *launcher) state() map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.snapshot()
}

func (l *launcher) snapshot() map[string]any {
	return map[string]any{"appPath": l.path, "defaultAppPath": l.defaultPath, "autorunEnabled": l.enabled,
		"appExists": l.exists(l.path), "launchStatus": l.status, "launchMessage": l.message}
}

func (l *launcher) settings(w http.ResponseWriter, obj map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	path, _ := obj["appPath"].(string)
	path = strings.TrimSpace(path)
	if path == "" && obj["resetDefault"] == true {
		path = l.defaultPath
	}
	if path != "" {
		if err := l.cfg.Set(appPathKey, path); err != nil {
			fail(w, 500, err.Error())
			return
		}
		l.path, l.status, l.message = path, "idle", nil
	}
	if enabled, ok := obj["autorunEnabled"].(bool); ok {
		if err := l.cfg.Set(autorunKey, enabled); err != nil {
			fail(w, 500, err.Error())
			return
		}
		l.enabled = enabled
	}
	send(w, 200, map[string]any{"ok": true, "okrun": l.snapshot()})
}

func (l *launcher) autorun(ctx context.Context) {
	l.mu.Lock()
	enabled, path := l.enabled, l.path
	l.mu.Unlock()
	if enabled && l.exists(path) {
		_ = l.open(ctx, path)
	}
}

func (l *launcher) start(w http.ResponseWriter, ctx context.Context) {
	l.mu.Lock()
	if l.status == "launching" {
		l.mu.Unlock()
		fail(w, 409, "Launch already in progress.")
		return
	}
	path := l.path
	l.status, l.message = "launching", nil
	l.mu.Unlock()
	err := errors.New("App not found")
	if l.exists(path) {
		err = l.open(ctx, path)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	status := 200
	result := map[string]any{"ok": err == nil}
	if err != nil {
		status, result["error"] = 400, err.Error()
		if l.path == path {
			l.status, l.message = "failed", err.Error()
		}
	} else if l.path == path {
		l.status, l.message = "launched", "Started"
	}
	result["okrun"] = l.snapshot()
	send(w, status, result)
}

func (s *Server) openDir(w http.ResponseWriter, ctx context.Context, obj map[string]any) {
	target, ok := obj["target"].(string)
	if !ok {
		fail(w, 400, "Expected { target: string }.")
		return
	}
	var path string
	switch target {
	case "okproxy-install", "okproxy-logs", "switch-install", "switch-logs":
		path, ok = s.Clients.Directory(target)
	case "backup-prodbox", "backup-sandbox":
		path, ok = s.Backup.Directory(target)
	default:
		ok = false
	}
	if !ok || !filepath.IsAbs(path) {
		fail(w, 400, fmt.Sprintf("Unknown directory target: %s.", target))
		return
	}
	if !s.cfg.Mock {
		if err := os.MkdirAll(path, 0700); err != nil {
			fail(w, 500, err.Error())
			return
		}
		if err := open(ctx, path); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	send(w, 200, map[string]bool{"ok": true})
}
