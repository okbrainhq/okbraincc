package clients

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"okbraincc/internal/config"
)

// Serialize control transitions like Swift's MainActor. Long operations and
// process waits run outside mu. All worker registrations happen under mu;
// Close cancels, crosses that barrier, and joins every worker.
type Service struct {
	cfg        config.Config
	cmd        commands
	dist       distribution
	cleanup    func(definition)
	mu         sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	closeOnce  sync.Once
	started    bool
	node       node
	installing bool
	proxy, sw  *client
}

type client struct {
	definition
	settings                 settings
	enabled, installed, busy bool
	kind, message            string
	stop                     context.CancelFunc
	logFile                  logFile
	output                   output
}

func New(c config.Config) *Service {
	proxy, sw := definitions(c)
	ctx, cancel := context.WithCancel(context.Background())
	cmd := commands{c.Home, filepath.Join(c.Home, ".local/bin") + ":" + systemPath, 2 * time.Second}
	dist := distribution{&http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" || len(via) >= 10 {
			return http.ErrUseLastResponse
		}
		return nil
	}}}
	load := func(d definition) *client {
		var data []byte
		var enabled bool
		if c.Get != nil {
			data, _ = c.Get(d.settingsKey).([]byte)
			enabled, _ = c.Get(d.enabledKey).(bool)
		}
		x := &client{definition: d, settings: d.decode(data), enabled: enabled}
		if !c.Mock {
			x.logFile.path = d.log
			x.installed = d.installed()
		}
		x.idle()
		return x
	}
	return &Service{cfg: c, cmd: cmd, dist: dist, cleanup: cmd.cleanup, ctx: ctx, cancel: cancel, proxy: load(proxy), sw: load(sw)}
}

func (s *Service) worker(f func()) {
	s.wg.Add(1)
	go func() { defer s.wg.Done(); f() }()
}

func (s *Service) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.ctx.Err() != nil {
		return
	}
	s.started = true
	s.worker(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.ctx.Err() != nil {
			return
		}
		s.detect()
		for _, x := range []*client{s.proxy, s.sw} {
			if x.enabled {
				if !s.cfg.Mock {
					x.installed = x.definition.installed()
				}
				s.start(x)
			}
		}
	})
}

func (s *Service) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		s.mu.Lock()
		for _, x := range []*client{s.proxy, s.sw} {
			if x.stop != nil {
				x.logFile.event("App quitting; stopping %s", x.name)
				x.kind = "stopping"
				x.stop()
			}
		}
		s.mu.Unlock()
		s.wg.Wait()
		if !s.cfg.Mock {
			s.cleanup(s.proxy.definition)
			s.cleanup(s.sw.definition)
		}
	})
}

func (x *client) idle() {
	x.kind = "disabled"
	if x.enabled {
		x.kind = "stopped"
	}
	x.message = ""
}

func (x *client) fail(msg string) { x.kind, x.message = "failed", msg }

func (x *client) note(msg string) { fmt.Fprintf(&x.output, "[%s] %s\n", x.name, msg) }

func (s *Service) detect() {
	if !s.cfg.Mock && !s.installing {
		s.node = s.cmd.detect(s.ctx)
	}
}

func (s *Service) refresh(x *client) {
	s.detect()
	if !s.cfg.Mock {
		x.installed = x.definition.installed()
	}
}

func (s *Service) save(key string, value any) error {
	if s.cfg.Set == nil {
		return fmt.Errorf("Settings store is unavailable.")
	}
	return s.cfg.Set(key, value)
}

func (s *Service) apply(x *client, patch map[string]any) error {
	next := x.settings.patch(patch)
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err = s.save(x.settingsKey, data); err != nil {
		return err
	}
	x.settings = next
	return nil
}

func (s *Service) problem(x *client, enabling bool) string {
	if !s.node.usable() {
		return missingNode
	}
	if !x.installed {
		if enabling {
			return "Download and set up " + x.name + " first."
		}
		return fmt.Sprintf("%s is not installed at %s.", x.name, x.install)
	}
	if missing := x.settings.missing(); len(missing) > 0 {
		return "Set " + strings.Join(missing, ", ") + " before starting " + x.name + "."
	}
	return ""
}

func (s *Service) enable(x *client, enabled bool) error {
	var reason string
	if enabled {
		s.refresh(x)
		reason = s.problem(x, true)
	}
	value := enabled && reason == ""
	if err := s.save(x.enabledKey, value); err != nil {
		return err
	}
	x.enabled = value
	switch {
	case reason != "":
		x.fail(reason)
	case enabled:
		s.start(x)
	default:
		s.stop(x)
	}
	return nil
}

func (s *Service) start(x *client) {
	if x.stop != nil || x.busy || s.installing || s.ctx.Err() != nil {
		return
	}
	if reason := s.problem(x, false); reason != "" {
		x.fail(reason)
		return
	}
	if s.cfg.Mock {
		return
	}
	args, env, err := x.settings.arguments(s.cfg.Home)
	if err != nil {
		x.fail(err.Error())
		return
	}
	nodeEnv := "production"
	if s.cfg.Env == "dev" {
		nodeEnv = "development"
	}
	env = append(env, "NODE_ENV="+nodeEnv, "OKBRAINCC_ENV="+s.cfg.Env)
	args = append([]string{x.entry}, args...)
	s.cleanup(x.definition)
	if s.ctx.Err() != nil {
		return
	}
	x.kind = "starting"
	fmt.Fprintln(&x.logFile)
	x.logFile.event("Starting %s: %s", x.name, quotedCommand(append([]string{s.node.path}, args...)))
	ctx, cancel := context.WithCancel(s.ctx)
	cmd, err := s.cmd.start(ctx, &x.logFile, x.work, env, s.node.path, args...)
	if err != nil {
		cancel()
		x.fail(err.Error())
		x.logFile.event("Failed to start %s: %v", x.name, err)
		return
	}
	x.kind, x.stop = "running", cancel
	s.worker(func() {
		code := exitCode(wait(cmd))
		s.mu.Lock()
		defer s.mu.Unlock()
		requested := ctx.Err() != nil
		cancel()
		x.logFile.event("%s exited with code %d", x.name, code)
		x.stop = nil
		x.idle()
		if x.enabled && !requested && code != 0 {
			x.fail(fmt.Sprintf("%s exited with code %d.", x.name, code))
		}
	})
}

func (s *Service) stop(x *client) {
	fmt.Fprintln(&x.logFile)
	x.logFile.event("Stop requested")
	if x.stop != nil {
		x.kind = "stopping"
		x.stop()
		return
	}
	if !s.cfg.Mock {
		s.cleanup(x.definition)
	}
	if !x.busy {
		x.idle()
	}
}

type operation struct {
	title, label, before string
	node                 bool
}

func (s *Service) operate(x *client, action string) {
	if x.busy || s.installing {
		return
	}
	op := map[string]operation{
		"setup":        {"Setting up " + x.name, "Setup", "setup", false},
		"update":       {"Updating " + x.name, "Update", "updating", false},
		"install-node": {"Installing Node.js", "Node.js install", "Node.js install", true},
		"update-node":  {"Updating Node.js", "Node.js update", "Node.js update", true},
	}[action]
	if x.stop != nil {
		x.note("Stop the " + x.noun + " before " + op.before + ".")
		return
	}
	if op.node && (s.proxy.busy || s.sw.busy) {
		x.note("Wait for setup to finish before " + op.before + ".")
		return
	}
	if !op.node {
		s.detect()
		if !s.node.usable() {
			x.fail(missingNode)
			x.note(missingNode)
			return
		}
	}
	if s.cfg.Mock {
		x.fail("Node.js installation is disabled in mock mode.")
		x.note(x.message)
		return
	}
	x.busy = true
	x.kind, x.message = "busy", op.title
	if op.node {
		s.installing = true
	}
	x.output.reset(op.title)
	s.worker(func() {
		var err error
		if op.node {
			err = s.cmd.installNode(s.ctx, s.dist, action == "update-node", &x.output)
		} else {
			err = s.cmd.repository(s.ctx, x.definition, action == "update", &x.output)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		x.busy = false
		if op.node {
			s.installing = false
		}
		x.idle()
		if s.ctx.Err() != nil {
			return
		}
		if op.node {
			s.detect()
		} else {
			x.installed = x.definition.installed()
		}
		code := exitCode(err)
		if code < 0 {
			x.fail(err.Error())
			x.note(op.label + " failed: " + err.Error())
			return
		}
		x.note(fmt.Sprintf("%s finished with exit code %d.", op.label, code))
		if code != 0 || (op.node && !s.node.usable()) {
			x.fail(fmt.Sprintf("%s exited with code %d.", op.label, code))
			return
		}
		if !op.node && x.enabled && len(x.settings.missing()) == 0 {
			s.refresh(x)
			s.start(x)
		}
	})
}
