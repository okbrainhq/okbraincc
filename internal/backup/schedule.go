package backup

import (
	"fmt"
	"strings"
	"time"
)

type schedule struct {
	enabled             bool
	interval, retention int
}

func (a schedule) normalized() schedule {
	a.interval = min(max(a.interval, 1), 1440)
	a.retention = min(max(a.retention, 1), 365)
	return a
}

func (a schedule) label() string {
	h, m := a.interval/60, a.interval%60
	switch {
	case h == 0:
		return fmt.Sprintf("Every %dm", m)
	case m == 0:
		return fmt.Sprintf("Every %dh", h)
	default:
		return fmt.Sprintf("Every %dh %dm", h, m)
	}
}

func (a schedule) next(now, last, attempt time.Time) time.Time {
	if !a.enabled {
		return time.Time{}
	}
	if attempt.After(last) {
		last = attempt
	}
	if last.IsZero() {
		return now
	}
	return last.Add(time.Duration(max(a.interval, 1)) * time.Minute)
}

func (a schedule) due(now, last, attempt time.Time, active bool) bool {
	return a.enabled && !active && !now.Before(a.next(now, last, attempt))
}

func (b *system) countdown(now time.Time) string {
	if !b.schedule.enabled {
		return "Automatic backups off"
	}
	if !b.ready {
		return "Checking last backup..."
	}
	left := b.schedule.next(now, b.last, b.attempt).Sub(now)
	if left <= 0 {
		return "Backup due now"
	}
	minutes := 1 + (left-1)/time.Minute
	switch {
	case minutes >= 1440:
		return fmt.Sprintf("Next backup in %dd %dh", minutes/1440, minutes/60%24)
	case minutes >= 60:
		return fmt.Sprintf("Next backup in %dh %dm", minutes/60, minutes%60)
	default:
		return fmt.Sprintf("Next backup in %dm", minutes)
	}
}

func (s *Service) store(b *system, key string, v any) error {
	if s.cfg.Mock || s.cfg.Set == nil {
		return nil
	}
	return s.cfg.Set("backupAgent."+key+"."+b.id, v)
}

func (s *Service) loadSettings(b *system) {
	get := func(key string) any {
		if s.cfg.Get == nil {
			return nil
		}
		return s.cfg.Get("backupAgent." + key + "." + b.id)
	}
	b.host = b.defaultHost
	if host, ok := get("remoteHost").(string); ok {
		b.host = host
	}
	b.attempt, _ = get("lastAutomaticAttemptDate").(time.Time)
	a := schedule{true, 60, 30}
	if v := get("scheduleEnabled"); v != nil {
		a.enabled, _ = v.(bool)
	}
	if n, ok := get("retentionCount").(int); ok {
		a.retention = n
	}
	if n, ok := get("scheduleIntervalMinutes").(int); ok {
		a.interval = n
	} else {
		h, hasH := get("scheduleHour").(int)
		m, hasM := get("scheduleMinute").(int)
		if hasH && hasM {
			a.interval = max(h*60+m, 1)
			_ = s.store(b, "scheduleIntervalMinutes", a.interval)
		}
	}
	b.schedule = a.normalized()
}

func (s *Service) updateSettings(b *system, body map[string]any) (int, string) {
	const saveError = "Could not save backup settings."
	if host, ok := body["remoteHost"].(string); ok {
		host = strings.TrimSpace(host)
		if host == "" {
			return 400, "SSH host cannot be empty."
		}
		if !validHost(host) {
			return 400, "Invalid SSH host."
		}
		if s.store(b, "remoteHost", host) != nil {
			return 500, saveError
		}
		b.host = host
	}
	enabled, hasEnabled := body["isEnabled"].(bool)
	interval, hasInterval := integer(body["intervalMinutes"])
	retention, hasRetention := integer(body["retentionCount"])
	if hasEnabled || hasInterval || hasRetention {
		a := b.schedule
		if hasEnabled {
			a.enabled = enabled
		}
		if hasInterval {
			a.interval = interval
		}
		if hasRetention {
			a.retention = retention
		}
		a = a.normalized()
		// Disable immediately, but never enable until the other writes succeed.
		if !a.enabled {
			b.schedule.enabled = false
			if s.store(b, "scheduleEnabled", false) != nil {
				return 500, saveError
			}
		}
		if s.store(b, "scheduleIntervalMinutes", a.interval) != nil || s.store(b, "retentionCount", a.retention) != nil || (a.enabled && s.store(b, "scheduleEnabled", true) != nil) {
			return 500, saveError
		}
		b.schedule = a
		b.dates = b.dates[:min(len(b.dates), a.retention)]
	}
	return 0, ""
}

func (s *Service) evaluate(b *system, now time.Time) {
	if !s.started || s.closed || !b.ready || !b.schedule.due(now, b.last, b.attempt, b.active != nil) {
		return
	}
	b.attempt = now
	if s.store(b, "lastAutomaticAttemptDate", now) != nil {
		return
	}
	s.launch(b, automatic, "", restoreOption{})
}

func (s *Service) tick() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			for _, b := range s.systems {
				s.evaluate(b, time.Now())
			}
			s.mu.Unlock()
		}
	}
}

// Wake reloads lightweight completion anchors without opening either page.
func (s *Service) Wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.closed {
		return
	}
	s.loadAnchors()
}

func (s *Service) loadAnchors() {
	for _, b := range s.systems {
		if s.cfg.Mock {
			s.evaluate(b, time.Now())
			continue
		}
		if b.checking {
			continue
		}
		b.checking = true
		revision := b.revision
		s.spawn(func() {
			t := b.latest()
			s.mu.Lock()
			defer s.mu.Unlock()
			b.checking = false
			if b.revision != revision || s.closed {
				return
			}
			b.last, b.ready = t, true
			s.evaluate(b, time.Now())
		})
	}
}
