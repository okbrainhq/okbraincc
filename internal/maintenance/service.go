package maintenance

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"okbraincc/internal/config"
)

// Service owns one scheduler and at most one in-flight maintenance operation.
type Service struct {
	config           config.Config
	dir              string
	execute          executor
	now              func() time.Time
	mu               sync.Mutex // serializes settings, scheduler decisions, audits and snapshots
	wg               sync.WaitGroup
	started, closed  bool
	quit             chan struct{}
	host             string
	safety           safety
	schedule         schedule
	attempt          time.Time
	settingsBlocked  bool
	persistenceError string
	runs             []*run
	active           *operation
}

type operation struct {
	s                       *Service
	r                       *run
	cancel                  context.CancelFunc
	stopping, loggingFailed bool
	header                  string
	output                  strings.Builder
}

// New loads preferences and audit history. Start enables scheduling.
func New(c config.Config) *Service {
	root := "okbraincc-db-maintenance"
	if c.Env == "dev" {
		root += "-dev"
	}
	s := &Service{config: c, dir: filepath.Join(c.Home, root, "runs"), quit: make(chan struct{}), now: time.Now}
	s.execute = s.runScript
	if c.Mock {
		s.execute = mockScript
	}
	if err := s.loadSettings(); err != nil {
		s.settingsFailed(err)
	}
	s.reload()
	return s
}

// Start evaluates immediately and once per minute until Close.
func (s *Service) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.closed {
		return
	}
	s.started = true
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		s.Wake()
		for {
			select {
			case <-s.quit:
				return
			case <-tick.C:
				s.Wake()
			}
		}
	}()
}

// Wake also handles catch-up on launch and periodic scheduler checks.
func (s *Service) Wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed && s.schedule.due(s.now(), s.lastSuccess(), s.attempt, s.active != nil) {
		s.start(apply, automatic, false)
	}
}

// IsRunning includes operations still waiting for cancellation or restoration.
func (s *Service) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active != nil
}

// Close stops scheduling and waits for any transport cleanup and final audit.
func (s *Service) Close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.quit)
		s.stop()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func header(kind runType, source trigger, c configuration) string {
	mode := "online; Brain not stopped (no service checks/stop/start)"
	images := "Code Project retention"
	if kind == vacuum {
		mode = "manual offline Vacuum; no retention deletions"
		images = "not part of Vacuum"
	}
	enabled := "off"
	if *c.Enabled {
		enabled = "enabled"
	}
	return fmt.Sprintf("Starting %s. Frozen host=%s, cutoff age=%d days.\n"+
		"Schedule: %s, every %d minutes; trigger=%s. Mode: %s.\n"+
		"Scope: Code Project tool logs/images and web-search logs; ALL chat text and repository files retained. Images: %s.\n"+
		"Image eligibility: older than %d days with proven Code Project ownership; outside references and pins protected.\n",
		actions[kind].title, c.Host, c.Days, enabled, *c.Interval, source, mode, images, c.Days)
}

// start, stop, appendLog and finish run under s.mu. A stop never releases
// the slot; only the worker may finish after the transport has returned.
func (s *Service) start(kind runType, source trigger, confirmed bool) string {
	if s.closed || s.settingsBlocked || actions[kind].script == "" || source == automatic && !s.schedule.Enabled {
		return ""
	}
	if kind == vacuum && (!confirmed || source != manual || s.active != nil) {
		return ""
	}
	if s.active != nil {
		return s.active.r.ID
	}
	c := s.freeze(kind, confirmed)
	now := s.now()
	r := &run{
		ID: newID(), Type: kind, Trigger: source, Started: dateOf(now), Status: running,
		Detail: actions[kind].title + " maintenance", Log: header(kind, source, c), Config: &c,
	}
	ctx, cancel := context.WithCancel(context.Background())
	op := &operation{s: s, r: r, cancel: cancel, header: r.Log}
	s.active = op
	s.runs = append([]*run{r}, s.runs...)
	if source == automatic {
		s.attempt = now
		if err := s.save(attemptKey, now); err != nil {
			s.settingsFailed(err)
			op.finish(failed, nil, "Cannot persist automatic attempt; no script launched.\n")
			return r.ID
		}
	}
	if !s.persist(r) {
		op.finish(failed, nil, "Cannot persist audit log; no script launched.\n")
		return r.ID
	}
	if err := c.validate(kind); err != nil {
		op.finish(failed, ptr(2), "Blocked: "+err.Error()+"\n")
		return r.ID
	}
	s.wg.Add(1)
	go op.execute(ctx)
	return r.ID
}

func (op *operation) Write(p []byte) (int, error) {
	op.s.mu.Lock()
	defer op.s.mu.Unlock()
	op.output.Write(p)
	op.appendLog(string(p))
	return len(p), nil // keep draining even if persistence triggered cancellation
}

func (op *operation) appendLog(text string) {
	op.r.Log += text
	if !op.s.persist(op.r) {
		op.loggingFailed = true
		op.cancel()
	}
}

func (s *Service) stop() {
	op := s.active
	if op == nil || op.stopping {
		return
	}
	op.stopping = true
	if op.r.Type == vacuum {
		op.appendLog("Stop requested; waiting for remote child termination and Vacuum service restoration. Do not force-quit CC.\n")
	} else {
		op.appendLog("Stop requested; waiting for remote child termination; online, Brain not stopped. Do not force-quit CC.\n")
	}
	op.cancel()
}

func (op *operation) execute(ctx context.Context) {
	s := op.s
	defer s.wg.Done()
	code, err := s.execute(ctx, op.r.Type, op.r.Config.environment(), op)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		op.finish(failed, nil, fmt.Sprintf("Script launch/transport failed: %v. Remote outcome/restoration may require verification.\n", err))
		return
	}
	// Only the unmodified combined stdout/stderr determines the result. Stop
	// notifications are live-only; they must not split a CC_RESULT line.
	output := strings.ToValidUTF8(op.output.String(), "�")
	op.r.Log = op.header + output
	report := parseReport(output)
	op.r.Report = report
	result := report.status(code)
	if op.loggingFailed {
		result = failed
		if report != nil && report.Partial {
			result = partial
		}
	} else if op.stopping && (report == nil || !report.RestorationFailed) {
		result = stopped
	}
	msg := fmt.Sprintf("\nFinished exit=%d; %s.\n", code, titles[result])
	if report == nil {
		msg += "Missing terminal report: outcome and service restoration UNCONFIRMED; no success claimed.\n"
	}
	if op.loggingFailed {
		msg += "Audit persistence failed during execution; cancellation requested.\n"
	}
	op.finish(result, &code, msg)
}

func (op *operation) finish(result status, code *int, message string) {
	op.cancel()
	s, r := op.s, op.r
	now := s.now()
	r.Status = result
	r.ExitCode = code
	r.Finished = ptr(dateOf(now))
	r.Log += message
	s.active = nil
	if !s.persist(r) {
		r.Status = failed
		return
	}
	s.prune(now)
}
