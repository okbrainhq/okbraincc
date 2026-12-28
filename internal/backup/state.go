package backup

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

type activity struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Subtitle    string  `json:"subtitle"`
	Date        *string `json:"date"`
	RunID       *string `json:"runId"`
	Operation   string  `json:"operation"`
	Status      string  `json:"status"`
	StatusTitle string  `json:"statusTitle"`
	CanRestore  bool    `json:"canRestore"`
	Active      bool    `json:"isActive"`
	date        time.Time
}

func (b *system) items() []activity {
	snapshots := make(map[string]bool)
	for _, id := range b.dates {
		snapshots[id] = true
	}
	represented := make(map[string]bool)
	items := make([]activity, 0, len(b.runs)+len(b.dates))
	for _, r := range b.runs {
		id := r.ID
		item := activity{ID: "run-" + id, RunID: &id, Operation: r.Operation, Status: r.Status, StatusTitle: statusTitles[r.Status], Active: b.active == r, date: r.StartedAt.Time}
		item.Subtitle = fmt.Sprintf("%s · %s · %s", operationTitles[r.Operation], item.StatusTitle, item.date.Format("3:04 PM"))
		if r.Operation == backup {
			date := r.runSnapshotID()
			item.Title, item.Date = date, &date
			item.CanRestore = snapshots[date] && r.Status == success
			represented[date] = true
		} else {
			item.Title = r.Detail
			if title, ok := strings.CutPrefix(r.Detail, b.title+" restore: "); ok {
				item.Title = "Restore " + title
			}
		}
		items = append(items, item)
	}
	for id := range snapshots {
		if !represented[id] {
			items = append(items, activity{
				ID: "snapshot-" + id, Title: id, Subtitle: "Snapshot", Date: &id,
				Operation: backup, Status: success, StatusTitle: statusTitles[success], CanRestore: true, date: runDate(id),
			})
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, c := items[i], items[j]
		if (a.Status == running) != (c.Status == running) {
			return a.Status == running
		}
		if !a.date.Equal(c.date) {
			return a.date.After(c.date)
		}
		return a.Title > c.Title
	})
	return items
}

func (b *system) state() map[string]any {
	status := systemStatus{components: []componentStatus{}, errors: []string{}}
	if b.status != nil {
		status = *b.status
	}
	recentErrors := make([]string, 0, len(status.errors)+1)
	recentErrors = append(recentErrors, status.errors...)
	if b.lastError != "" {
		found := false
		for _, e := range recentErrors {
			if e == b.lastError {
				found = true
				break
			}
		}
		if !found {
			recentErrors = append(recentErrors, b.lastError)
			if len(recentErrors) > 6 {
				recentErrors = recentErrors[len(recentErrors)-6:]
			}
		}
	}
	var active, completed any
	if b.active != nil {
		active = b.active.ID
	}
	if !status.completion.IsZero() {
		completed = status.completion.UTC().Format(time.RFC3339)
	}
	storageType := b.dest.kind
	if storageType == "" {
		storageType = localDisk
	}
	a := b.schedule
	return map[string]any{
		"id":                  b.id,
		"title":               b.title,
		"subtitle":            b.subtitle,
		"remoteHost":          b.host,
		"defaultRemoteHost":   b.defaultHost,
		"storageType":         storageType,
		"okDiskURL":           b.dest.folder.String(),
		"backupDirectoryPath": b.effectivePath(),
		"backupScriptName":    b.backupScript,
		"restoreScriptName":   b.restoreScript,
		"originalSchedule":    fmt.Sprintf("%02d:%02d", b.hour, b.minute),
		"originalCron":        fmt.Sprintf("%d %d * * *", b.minute, b.hour),
		"nextBackupCountdown": b.countdown(time.Now()),
		"isRunning":           b.active != nil,
		"activeRunId":         active,
		"isLoading":           b.loading,
		"status": map[string]any{
			"loaded":                       b.status != nil,
			"requiredComponentsAreCurrent": status.current,
			"backupDirectoryExists":        status.exists,
			"latestCompletionDate":         completed,
			"recentErrors":                 recentErrors,
			"components":                   status.components,
		},
		"schedule": map[string]any{
			"isEnabled":               a.enabled,
			"intervalMinutes":         a.interval,
			"intervalHoursComponent":  a.interval / 60,
			"intervalMinuteComponent": a.interval % 60,
			"intervalLabel":           a.label(),
			"retentionCount":          a.retention,
		},
		"restoreOptions": b.options,
		"items":          b.items(),
	}
}

func (s *Service) State(q url.Values) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.systems[q.Get("backupSystem")]; b != nil && b.status == nil && !b.loading {
		s.refresh(b)
	}
	return map[string]any{"backups": map[string]any{prodbox: s.systems[prodbox].state(), sandbox: s.systems[sandbox].state()}}
}
