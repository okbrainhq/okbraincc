package backup

import (
	"context"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"okbraincc/internal/config"
)

// Service serializes state transitions under mu. Filesystem scans and script
// execution run on tracked workers; Close prevents new work before waiting.
type Service struct {
	cfg             config.Config
	mu              sync.Mutex
	systems         map[string]*system
	ctx             context.Context
	cancel          context.CancelFunc
	workers         sync.WaitGroup
	started, closed bool
	execute         runner
	usage           usageFunc
	dav             *davClient
	stageBase       string
}

type system struct {
	definition
	host                     string
	dest                     destination
	schedule                 schedule
	ready, checking, loading bool
	last, attempt            time.Time
	lastError                string
	revision, anchorSeq      uint64
	status                   *systemStatus
	dates                    []string
	runs                     []*run
	active                   *run
	stop                     context.CancelFunc
	cache                    map[string]details
	pending                  map[string]chan struct{}
}

func New(c config.Config) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{cfg: c, systems: make(map[string]*system), ctx: ctx, cancel: cancel, execute: runScript, usage: diskUsage, dav: newDAVClient()}
	for _, d := range definitions(c) {
		b := &system{definition: d, dest: destination{kind: localDisk}, cache: make(map[string]details), pending: make(map[string]chan struct{})}
		s.loadSettings(b)
		if c.Mock {
			b.seedMock()
		}
		s.systems[d.id] = b
	}
	return s
}

// Directory resolves only the targets supported by system/open-dir.
func (s *Service) Directory(target string) (string, bool) {
	var id string
	switch target {
	case "backup-prodbox":
		id = prodbox
	case "backup-sandbox":
		id = sandbox
	default:
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.systems[id]
	if b == nil || b.dest.kind != localDisk {
		return "", false
	}
	return b.root, true
}

// Start schedules the initial anchor checks and recurring evaluations.
func (s *Service) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.started {
		return
	}
	s.started = true
	s.cleanOrphanStaging()
	s.loadAnchors()
	s.spawn(s.tick)
}

// Close cancels all operations and waits for final restore history writes.
func (s *Service) Close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		s.cancel()
		for _, b := range s.systems {
			s.stopRun(b)
		}
	}
	s.mu.Unlock()
	s.workers.Wait()
	s.dav.close()
}

// Caller holds mu and has checked !closed.
func (s *Service) spawn(f func()) {
	s.workers.Add(1)
	go func() { defer s.workers.Done(); f() }()
}

func (s *Service) refresh(b *system) {
	if s.closed {
		return
	}
	if s.cfg.Mock {
		b.refreshMock()
		return
	}
	b.loading = true
	b.revision++
	revision, limit, dest, def := b.revision, b.schedule.retention, b.dest, b.definition
	s.spawn(func() {
		var data page
		if dest.kind == okDisk {
			data = s.loadOkDiskPage(s.ctx, def, dest, limit)
		} else {
			data = def.loadPage(s.ctx, limit, s.usage)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if revision != b.revision || s.closed {
			return
		}
		b.dates = data.dates[:min(len(data.dates), b.schedule.retention)]
		b.mergeHistory(data.restores, b.dates)
		b.status = &data.status
		b.loading = false
		b.cache = make(map[string]details)
		if log := data.status.logs.combined(); len(b.dates) > 0 && log != "" {
			b.cache[b.dates[0]] = details{log, data.status.components}
		}
		if dest.kind != okDisk || data.status.exists || len(data.status.errors) == 0 {
			b.ready, b.last = true, data.status.completion
			s.evaluate(b, time.Now())
		}
	})
}

func (s *Service) loadDetails(b *system, id string) <-chan struct{} {
	if _, ok := b.cache[id]; ok || s.closed || s.cfg.Mock {
		return nil
	}
	if done := b.pending[id]; done != nil {
		return done
	}
	done := make(chan struct{})
	b.pending[id] = done
	revision, dest, def := b.revision, b.dest, b.definition
	s.spawn(func() {
		var detail details
		if dest.kind == okDisk {
			detail = s.loadOkDiskDetails(s.ctx, def, dest, id)
		} else {
			detail = def.loadDetails(s.ctx, id, s.usage)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if b.pending[id] == done {
			delete(b.pending, id)
		}
		if !s.closed && b.revision == revision {
			if len(b.cache) >= 365 {
				b.cache = make(map[string]details)
			}
			b.cache[id] = detail
		}
		close(done)
	})
	return done
}

// An empty date denotes backup. A restore comes from the confirmed route
// with an option taken from the definition, never a user-provided switch.
func (s *Service) launch(b *system, trigger, date string, opt restoreOption) string {
	if b.active != nil {
		return b.active.ID
	}
	title := b.title
	if s.cfg.Mock {
		title = "Mock"
	}
	op, detail := backup, title+" backup"
	if date != "" {
		op, detail = restore, title+" restore: "+date+", "+opt.Title
	}
	now := time.Now()
	r := &run{
		ID: newID(), SystemID: b.id, Operation: op, Trigger: trigger,
		StartedAt: swiftDate{now}, Status: running, Detail: detail,
		Log: "[" + now.Format(timestampLayout) + "] Starting " + detail + "\n",
	}
	if s.cfg.Mock {
		r.Log += "Mock mode: no SSH command was run.\n"
	}
	ctx, cancel := context.WithCancel(s.ctx)
	b.active, b.stop = r, cancel
	b.runs = append([]*run{r}, b.runs...)
	if s.cfg.Mock {
		s.spawn(func() { s.runMock(ctx, b, r) })
	} else if b.dest.kind == okDisk {
		def, dest, host, retention := b.definition, b.dest, b.host, b.schedule.retention
		if date == "" {
			s.spawn(func() { s.runOkDiskBackup(ctx, b, r, def, dest, host, retention) })
		} else {
			s.spawn(func() { s.runOkDiskRestore(ctx, b, r, def, dest, host, date, opt) })
		}
	} else {
		v := s.command(b, date, opt)
		b.saveRestore(*r)
		s.spawn(func() { s.run(ctx, b, r, v) })
	}
	return r.ID
}

func timestamp() string { return time.Now().Format(timestampLayout) }

func (r *run) append(text string) {
	const limit = 120000
	r.Log += text
	if len(r.Log) > limit {
		if count := utf8.RuneCountInString(r.Log); count > limit {
			i := 0
			for count > limit {
				_, n := utf8.DecodeRuneInString(r.Log[i:])
				i += n
				count--
			}
			r.Log = r.Log[i:]
		}
	}
}

func (s *Service) run(ctx context.Context, b *system, r *run, v invocation) {
	code, err := s.execute(ctx, v, func(text string) {
		s.mu.Lock()
		r.append(text)
		snapshot := *r
		s.mu.Unlock()
		b.saveRestore(snapshot)
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		s.finish(b, r, stopped, &code, "Stopped")
	case err != nil:
		r.append("\n" + err.Error() + "\n")
		s.finish(b, r, failed, nil, "Failed to launch script")
	default:
		status := success
		if code != 0 {
			status = failed
		}
		s.finish(b, r, status, &code, fmt.Sprintf("Finished with exit code %d", code))
	}
}

func (s *Service) stopRun(b *system) {
	if r := b.active; r != nil {
		r.append("\n[" + timestamp() + "] Stop requested\n")
		if s.cfg.Mock {
			s.finish(b, r, stopped, nil, "Stopped")
		} else {
			b.stop()
		}
	}
}

func (s *Service) finish(b *system, r *run, status string, code *int, message string) {
	if b.stop != nil {
		b.stop()
	}
	r.Status, r.ExitCode, r.FinishedAt = status, code, &swiftDate{time.Now()}
	r.Log += "\n[" + timestamp() + "] " + message + "\n"
	b.active, b.stop = nil, nil
	b.ready, b.last = true, r.FinishedAt.Time
	if !s.cfg.Mock && b.dest.kind == localDisk {
		b.saveRestore(*r)
	}
	s.refresh(b)
}
