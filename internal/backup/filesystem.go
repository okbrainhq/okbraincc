package backup

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type logTails struct{ backup, stdout, stderr string }

func (l logTails) combined() string {
	var chunks []string
	for _, v := range []string{l.backup, l.stdout, l.stderr} {
		if v != "" {
			chunks = append(chunks, v)
		}
	}
	return strings.Join(chunks, "\n\n")
}

func (l logTails) errors() []string {
	lines := []string{}
	for _, line := range strings.Split(l.backup+"\n"+l.stderr, "\n") {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "error") || strings.Contains(lower, "failed") || strings.Contains(lower, "permission denied") {
			lines = append(lines, line)
		}
	}
	return lines[max(0, len(lines)-6):]
}

func isDir(path string) bool { st, err := os.Lstat(path); return err == nil && st.IsDir() }

func regular(path string) bool { st, err := os.Lstat(path); return err == nil && st.Mode().IsRegular() }

func tail(path string) string {
	const limit = 60000
	if !regular(path) {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > limit {
		if _, err := f.Seek(-limit, io.SeekEnd); err != nil {
			return ""
		}
	}
	data, _ := io.ReadAll(io.LimitReader(f, limit))
	return strings.ToValidUTF8(string(data), "�")
}

func parseTimestamp(text string) time.Time {
	t, _ := time.ParseInLocation(timestampLayout, text, time.Local)
	return t
}

func runDate(id string) time.Time {
	// Collisions have an additional -ss suffix, not part of the minute key.
	t, _ := time.ParseInLocation(runLayout, id[:min(len(id), len(runLayout))], time.Local)
	return t
}

func completionFromLog(log string) time.Time {
	var latest time.Time
	for _, line := range strings.Split(log, "\n") {
		if len(line) >= 21 && line[0] == '[' && (strings.Contains(line, "=== Backup completed") || strings.Contains(line, "=== Prodbox sandbox backup completed")) {
			if t := parseTimestamp(line[1:20]); !t.IsZero() {
				latest = t
			}
		}
	}
	return latest
}

func validSnapshot(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.HasPrefix(id, "-") && !strings.ContainsAny(id, "/\\\x00\r\n")
}

func (d definition) recentIDs(limit int) []string {
	dir := filepath.Join(d.root, "runs")
	if !isDir(dir) {
		return nil
	}
	entries, _ := os.ReadDir(dir)
	ids := []string{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "20") {
			continue
		}
		switch {
		case entry.Type().IsRegular() && strings.HasSuffix(name, ".manifest.json"):
			name = strings.TrimSuffix(name, ".manifest.json")
		case entry.Type().IsRegular() && strings.HasSuffix(name, ".zip"):
			name = strings.TrimSuffix(name, ".zip")
		case !entry.IsDir():
			continue
		}
		if validSnapshot(name) {
			ids = append(ids, name)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	slices.Reverse(ids)
	return ids[:min(len(ids), limit)]
}

func (d definition) loadManifest(id string) *manifest {
	path := filepath.Join(d.root, "runs", id+".manifest.json")
	if !regular(path) {
		return nil
	}
	var m manifest
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &m) != nil || m.Components == nil {
		return nil
	}
	return &m
}

type snapshot struct {
	manifest  *manifest
	logs      logTails
	completed time.Time
	succeeded bool
	found     bool
}

// The startup scheduler only needs the newest completion anchor. Do not run
// du, enumerate older manifests, or decode restore history on that path.
func (d definition) snapshot(id string) snapshot {
	s := snapshot{completed: runDate(id)}
	if !isDir(filepath.Join(d.root, "runs")) {
		return s
	}
	dir := filepath.Join(d.root, "runs", id)
	var finished time.Time
	if m := d.loadManifest(id); m != nil {
		s.manifest = m
		s.logs = logTails{m.BackupLog, m.Stdout, m.Stderr}
		s.found = true
		s.succeeded = m.Status == success
		finished = parseTimestamp(m.FinishedAt)
	} else if isDir(dir) {
		s.found = true
		s.logs = logTails{tail(filepath.Join(dir, "backup.log")), tail(filepath.Join(dir, "stdout.log")), tail(filepath.Join(dir, "stderr.log"))}
		metadata := map[string]string{}
		for _, line := range strings.Split(tail(filepath.Join(dir, "metadata.env")), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				metadata[k] = v
			}
		}
		s.succeeded = metadata["status"] == success || strings.Contains(s.logs.backup, "completed")
		finished = parseTimestamp(metadata["finished_at"])
		if finished.IsZero() {
			finished = completionFromLog(s.logs.backup)
		}
	}
	if !finished.IsZero() {
		s.completed = finished
	}
	return s
}

func (d definition) latest() time.Time {
	if ids := d.recentIDs(1); len(ids) > 0 {
		return d.snapshot(ids[0]).completed
	}
	return time.Time{}
}

func diskUsage(ctx context.Context, path string) string {
	out, err := exec.CommandContext(ctx, "/usr/bin/du", "-sh", path).Output()
	if err != nil || len(out) == 0 {
		return "Unknown"
	}
	size, _, _ := strings.Cut(string(out), "\t")
	return size
}

type usageFunc func(context.Context, string) string

func componentsPresent(d definition, id string, m *manifest) map[string]manifestComponent {
	components := make(map[string]manifestComponent)
	if id == "" {
		return components
	}
	if m != nil {
		for _, c := range m.Components {
			components[c.ID] = c
		}
	} else if dir := filepath.Join(d.root, "runs", id); isDir(dir) {
		for _, c := range d.components {
			if _, err := os.Stat(filepath.Join(dir, c.path)); err == nil {
				components[c.id] = manifestComponent{Exists: true}
			}
		}
	}
	return components
}

func (s snapshot) components(ctx context.Context, d definition, id string, ids []string, usage usageFunc) []componentStatus {
	counts := map[string]int{}
	selected := componentsPresent(d, id, s.manifest)
	for _, otherID := range ids {
		if ctx.Err() != nil {
			return nil
		}
		present := selected
		if otherID != id {
			// Legacy directory views count only directory snapshots. New manifests
			// count both representations, reading each candidate just once.
			var m *manifest
			if s.manifest != nil {
				m = d.loadManifest(otherID)
			}
			present = componentsPresent(d, otherID, m)
		}
		for name, part := range present {
			if part.Exists {
				counts[name]++
			}
		}
	}
	today := strings.HasPrefix(id, time.Now().Format(time.DateOnly))
	var result []componentStatus
	for _, c := range d.components {
		part, ok := selected[c.id]
		cs := componentStatus{ID: c.id, Title: c.title, Required: c.required, Size: "Missing", Path: d.root, Count: counts[c.id]}
		if part.Exists {
			cs.LatestDate = &id
			cs.Current = today && s.succeeded
		}
		if s.manifest != nil {
			cs.Path = filepath.Join(d.root, "runs", id+".zip")
			if ok {
				cs.Size = part.Size
			}
		} else if id != "" {
			cs.Path = filepath.Join(d.root, "runs", id, c.path)
			if part.Exists {
				cs.Size = usage(ctx, cs.Path)
			}
		}
		result = append(result, cs)
	}
	return result
}

func (d definition) loadPage(ctx context.Context, limit int, usage usageFunc) page {
	ids := d.recentIDs(limit)
	var id string
	var snap snapshot
	if len(ids) > 0 {
		id = ids[0]
		snap = d.snapshot(id)
	}
	status := systemStatus{exists: isDir(d.root), current: snap.succeeded, completion: snap.completed, logs: snap.logs, errors: snap.logs.errors()}
	status.components = snap.components(ctx, d, id, ids, usage)
	for _, c := range status.components {
		if c.Required && !c.Current {
			status.current = false
		}
	}
	return page{status: status, dates: ids, restores: d.recentRestores(limit)}
}

func (d definition) loadDetails(ctx context.Context, id string, usage usageFunc) details {
	if !validSnapshot(id) {
		return details{"Invalid backup run id: " + id, []componentStatus{}}
	}
	snap := d.snapshot(id)
	if !snap.found {
		return details{"No backup run found for " + id + ".", []componentStatus{}}
	}
	log := snap.logs.combined()
	if log == "" {
		log = "No logs found for " + id + "."
	}
	return details{log, snap.components(ctx, d, id, d.recentIDs(30), usage)}
}
