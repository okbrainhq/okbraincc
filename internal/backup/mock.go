package backup

import (
	"context"
	"path/filepath"
	"strings"
	"time"
)

const mockRunningLog = "[2026-05-25 15:44:17] Starting Prodbox backup\nMock mode: backup is still running so Restore is hidden for this item.\n"

func (b *system) seedMock() {
	b.refreshMock()
	zero := 0
	if b.id == prodbox {
		b.active = &run{ID: "10000000-0000-0000-0000-000000000001", SystemID: b.id, Operation: backup, Trigger: manual, StartedAt: swiftDate{parseTimestamp("2026-05-25 15:44:17")}, Status: running, Detail: "Mock running backup", Log: mockRunningLog}
		b.runs = []*run{b.active, {
			ID: "10000000-0000-0000-0000-000000000002", SystemID: b.id, Operation: backup, Trigger: automatic,
			StartedAt: swiftDate{parseTimestamp("2026-05-24 03:30:00")}, FinishedAt: &swiftDate{b.last}, Status: success, ExitCode: &zero,
			Detail: "Mock completed backup", Log: "[2026-05-24 03:30:00] === Backup started ===\n[2026-05-24 03:31:05] Database backup saved\n[2026-05-24 03:33:20] === Backup completed ===\n",
		}}
	} else {
		b.runs = []*run{{
			ID: "10000000-0000-0000-0000-000000000003", SystemID: b.id, Operation: backup, Trigger: automatic,
			StartedAt: swiftDate{parseTimestamp("2026-05-25 03:45:00")}, FinishedAt: &swiftDate{b.last}, Status: success, ExitCode: &zero,
			Detail: "Mock sandbox backup", Log: "[2026-05-25 03:45:00] === Prodbox sandbox backup started ===\n[2026-05-25 03:46:10] apps backup saved\n[2026-05-25 03:47:12] === Prodbox sandbox backup completed ===\n",
		}}
	}
}

func (b *system) mockComponents(id string, summary bool) []componentStatus {
	result := []componentStatus{}
	isOkDisk := b.dest.kind == okDisk
	root := b.root
	if !summary && !isOkDisk {
		root = filepath.Join(root, "runs", id)
	}
	for _, c := range b.components {
		size := "24M"
		if c.prefix == "brain-" && c.suffix == ".db" {
			size = "128M"
		}
		p := filepath.Join(root, c.path)
		if isOkDisk {
			if summary {
				p = b.effectivePath()
			} else {
				p = b.dest.runsURL(b.definition).child(id + ".zip").String()
			}
		}
		result = append(result, componentStatus{c.id, c.title, c.required, &id, 3, size, strings.HasPrefix(id, "2026-05-25"), p})
	}
	return result
}

func (b *system) refreshMock() {
	var latest, log string
	var logs []string
	if b.id == prodbox {
		b.dates = []string{"2026-05-25-1544", "2026-05-24-0330", "2026-05-23-0330"}
		b.last = parseTimestamp("2026-05-24 03:33:20")
		latest = b.dates[1]
		log = "[2026-05-24 03:30:00] === Backup started: 2026-05-24-0330 ===\n[2026-05-24 03:33:20] === Backup completed: 2026-05-24-0330 ===\n"
		logs = []string{mockRunningLog,
			strings.Replace(log, "\n", "\n[2026-05-24 03:31:05] Database backup saved\n", 1),
			"[2026-05-23 03:30:00] === Backup started: 2026-05-23-0330 ===\n[2026-05-23 03:33:15] === Backup completed: 2026-05-23-0330 ===\n"}
	} else {
		b.dates = []string{"2026-05-25-0345", "2026-05-24-0345", "2026-05-23-0345"}
		b.last = parseTimestamp("2026-05-25 03:47:12")
		latest = b.dates[0]
		log = "[2026-05-25 03:45:00] === Prodbox sandbox backup started: 2026-05-25-0345 ===\n[2026-05-25 03:47:12] === Prodbox sandbox backup completed: 2026-05-25-0345 ===\n"
		logs = []string{
			strings.Replace(log, "\n", "\n[2026-05-25 03:46:10] apps backup saved\n", 1),
			"[2026-05-24 03:45:00] === Prodbox sandbox backup started: 2026-05-24-0345 ===\n[2026-05-24 03:47:00] === Prodbox sandbox backup completed: 2026-05-24-0345 ===\n",
			"[2026-05-23 03:45:00] === Prodbox sandbox backup started: 2026-05-23-0345 ===\n[2026-05-23 03:47:02] === Prodbox sandbox backup completed: 2026-05-23-0345 ===\n"}
	}
	b.ready = true
	b.status = &systemStatus{exists: true, current: b.id == sandbox, completion: b.last, components: b.mockComponents(latest, true), errors: []string{}, logs: logTails{log, "Mock stdout log\n", ""}}
	b.cache = make(map[string]details)
	for i, id := range b.dates {
		b.cache[id] = details{logs[i], b.mockComponents(id, false)}
	}
}

func (s *Service) runMock(ctx context.Context, b *system, r *run) {
	timer := time.NewTimer(900 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
		s.mu.Lock()
		defer s.mu.Unlock()
		if b.active != r || ctx.Err() != nil {
			return
		}
		r.append("[" + timestamp() + "] Mock output line\n")
		zero := 0
		s.finish(b, r, success, &zero, "Mock "+r.Operation+" completed")
	}
}
