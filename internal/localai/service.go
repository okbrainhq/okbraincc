package localai

import (
	"context"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"okbraincc/internal/config"
)

// Service serializes requests and process transitions. There is at most one
// worker; its cancellation and final output always complete before Close returns.
type Service struct {
	mu                        sync.Mutex
	work                      sync.WaitGroup
	closed                    bool
	cancel                    context.CancelFunc
	local                     localAI
	cfg                       settings
	activity, message         string
	ready, failed, cancelling bool
	logs, setupLog            *transcript
	failure                   *setupFailure
	active                    *endpoint
	lines                     []string
	trimmed                   bool
}

func New(c config.Config) *Service {
	s := &Service{local: local(c), message: "Set up the runtime, then choose a chat model."}
	cfg, err := s.local.load()
	if err != nil {
		cfg = settings{Port: "11535", ModelID: defaultModel} // Require an explicit bind address after a read failure.
		s.message = "Could not read Local AI settings: " + err.Error()
	}
	s.cfg = cfg
	return s
}

// The WebUI triggers a check on entering Local AI, not at app startup.
func (s *Service) Start() {}

func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	switch {
	case s.activity == "setup":
		s.cancelSetup()
	case s.canStop():
		s.stop()
	case s.cancel != nil:
		s.cancel()
	}
	s.mu.Unlock()
	s.work.Wait()
}

func (s *Service) save() bool {
	if err := s.local.save(s.cfg); err != nil {
		s.message = "Could not save Local AI settings: " + err.Error()
		return false
	}
	return true
}

func (s *Service) setModel(path string) {
	s.cfg.ModelPath = &path
	s.cfg.ModelID = defaultModel
	if s.save() {
		s.message = "Selected " + filepath.Base(path) + "."
	}
}

const readyMessage = "MLX runtime is ready."

func (s *Service) setup(timeout time.Duration) {
	if s.activity != "" {
		return
	}
	s.setupLog = newSetupStream()
	s.logs = nil
	s.failure = nil
	s.cancelling = false
	s.activity = "setup"
	s.message = "Setting up MLX…"
	installer, err := s.local.installer(s.setupLog)
	if err != nil {
		reason := compact(redact(err.Error()))
		s.setupLog.append("Could not start MLX setup: " + reason + "\n")
		s.finishSetup(&setupFailure{"Starting setup", reason}, false)
		s.activity = ""
		return
	}
	s.run(timeout, installer.install, func(r result) {
		if s.cancelling {
			r.cancelled = true
		}
		s.finishSetup(s.setupLog.finish(r), r.cancelled)
	})
}

func (s *Service) finishSetup(failure *setupFailure, cancelled bool) {
	s.failure = failure
	s.cancelling = false
	s.ready = failure == nil && !cancelled
	switch {
	case cancelled:
		s.message = setupCancelled
	case s.ready:
		s.message = readyMessage
	default:
		s.message = "MLX setup failed. See the Setup Console for details."
	}
}

func (s *Service) cancelSetup() {
	if s.activity != "setup" || s.cancelling {
		return
	}
	s.cancelling = true
	s.message = "Cancelling MLX setup…"
	s.cancel()
}

func (s *Service) check(timeout time.Duration) {
	if s.activity != "" || s.local.mock || !s.local.supportsMLX || !executable(s.local.python()) {
		return
	}
	cmd, err := s.local.runtime(false, "check")
	s.runLogged("checking", "Checking the private MLX runtime…", timeout, cmd, err)
}

func (s *Service) download() {
	if s.activity != "" || !s.ready {
		return
	}
	cmd, err := s.local.download()
	s.runLogged("download", "Downloading the starter model…", 0, cmd, err)
}

func (s *Service) runLogged(kind, status string, timeout time.Duration, cmd *exec.Cmd, err error) {
	if err != nil {
		s.message = err.Error()
		return
	}
	s.logs = &transcript{}
	if err := s.launch(cmd, timeout, s.logs, s.finishLogged); err != nil {
		s.message = err.Error()
		return
	}
	s.activity = kind
	s.message = status
}

func (s *Service) finishLogged(r result) {
	s.logs.flush()
	if s.activity == "download" {
		if r.success() && !s.closed {
			s.setModel(s.local.model())
		} else {
			s.message = "Download failed. Check the log, then retry to resume."
		}
		return
	}
	s.ready = r.success()
	switch {
	case r.timedOut:
		s.message = "The MLX runtime check timed out. Run Set Up MLX to repair the runtime."
		s.logs.append("\nMLX runtime check timed out.\n")
	case s.ready:
		s.message = readyMessage
	default:
		s.message = "MLX is not ready. Run Set Up MLX or check the log."
	}
}
