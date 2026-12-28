package maintenance

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	enabledKey      = "dbMaintenance.scheduleEnabled"
	intervalKey     = "dbMaintenance.scheduleIntervalMinutes"
	retentionKey    = "dbMaintenance.retentionDays"
	hostKey         = "dbMaintenance.remoteHost"
	attemptKey      = "dbMaintenance.lastAutomaticAttemptDate"
	legacySafetyKey = "dbMaintenance.safety.v1"
	safetyKey       = "dbMaintenance.safety.v2"
)

type schedule struct {
	Enabled  bool `json:"isEnabled"`
	Interval int  `json:"intervalMinutes"`
	Days     int  `json:"retentionDays"`
}

func (m schedule) intervalLabel() string {
	hours, minutes := m.Interval/60, m.Interval%60
	if hours == 0 {
		return fmt.Sprintf("Every %dm", minutes)
	}
	if minutes == 0 {
		return fmt.Sprintf("Every %dh", hours)
	}
	return fmt.Sprintf("Every %dh %dm", hours, minutes)
}

func (m schedule) next(now, last, attempt time.Time) time.Time {
	if !m.Enabled {
		return time.Time{}
	}
	if attempt.After(last) {
		return attempt.Add(time.Hour)
	}
	if !last.IsZero() {
		return last.Add(24 * time.Hour)
	}
	return now
}

func (m schedule) due(now, last, attempt time.Time, active bool) bool {
	return m.Enabled && !active && !now.Before(m.next(now, last, attempt))
}

func (s *Service) lastSuccess() time.Time {
	for _, r := range s.runs {
		if r.Type == apply && r.Status == success && r.Finished != nil {
			return r.Finished.time()
		}
	}
	return time.Time{}
}

func (s *Service) countdown(now time.Time) string {
	next := s.schedule.next(now, s.lastSuccess(), s.attempt)
	if next.IsZero() {
		return "Automatic maintenance off"
	}
	d := next.Sub(now)
	if d <= 0 {
		return "Maintenance due now"
	}
	minutes := (d-1)/time.Minute + 1
	return fmt.Sprintf("Next run in %dh %dm", minutes/60, minutes%60)
}

func (s *Service) save(key string, value any) error {
	if s.config.Mock {
		return nil
	}
	if s.config.Set == nil {
		return errors.New("maintenance settings unavailable")
	}
	return s.config.Set(key, value)
}

func (s *Service) loadSettings() error {
	s.schedule = schedule{Enabled: true, Interval: 1440, Days: 10}
	s.host = "arunoda@prodbox.local"
	s.safety = defaultSafety()
	if s.config.Mock {
		s.safety.DeleteImages = true
		s.safety.Uploads = defaultUploads
		return nil
	}
	get := s.config.Get
	if get == nil || s.config.Set == nil {
		return errors.New("maintenance settings unavailable")
	}
	// Never silently enable a disabled schedule or choose a fallback target
	// when an existing value isn't decodable.
	if v := get(enabledKey); v != nil {
		enabled, ok := v.(bool)
		if !ok {
			return fmt.Errorf("invalid %s", enabledKey)
		}
		s.schedule.Enabled = enabled
	}
	if v := get(retentionKey); v != nil {
		days, ok := v.(int)
		if !ok {
			return fmt.Errorf("invalid %s", retentionKey)
		}
		s.schedule.Days = min(max(days, 1), 365)
	}
	if v := get(hostKey); v != nil {
		host, ok := v.(string)
		if !ok {
			return fmt.Errorf("invalid %s", hostKey)
		}
		s.host = host
	}
	if v := get(attemptKey); v != nil {
		t, ok := v.(time.Time)
		if !ok {
			return fmt.Errorf("invalid %s", attemptKey)
		}
		s.attempt = t
	}
	raw := get(safetyKey)
	migrate := raw == nil
	if migrate {
		raw = get(legacySafetyKey)
	}
	if raw != nil {
		data, ok := raw.([]byte)
		if !ok || json.Unmarshal(data, &s.safety) != nil {
			return errors.New("invalid maintenance safety settings")
		}
	}
	if migrate {
		s.safety.DeleteImages = true
	}
	if strings.TrimSpace(s.safety.Uploads) == "" {
		s.safety.Uploads = defaultUploads
		migrate = true
	}
	if migrate {
		data, _ := json.Marshal(s.safety)
		return s.save(safetyKey, data)
	}
	return nil
}

func (s *Service) settingsFailed(err error) {
	s.settingsBlocked = true
	s.schedule.Enabled = false
	s.persistenceError = "Maintenance settings unavailable: " + err.Error()
}

func (s *Service) updateSettings(host string, v safety, enabled bool, days int) error {
	host = strings.TrimSpace(host)
	if strings.TrimSpace(v.Uploads) == "" {
		v.Uploads = defaultUploads
	}
	days = min(max(days, 1), 365)
	cfg := configuration{Host: host, Days: days, Safety: v}
	if err := cfg.validate(apply); err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return errors.New("Could not encode maintenance settings.")
	}
	// If a save fails partway through, a partially updated target must not
	// be silently scheduled on the next launch. Re-enable only at the end.
	for _, item := range []struct {
		key   string
		value any
	}{
		{enabledKey, false}, {safetyKey, data}, {hostKey, host}, {intervalKey, 1440}, {retentionKey, days}, {enabledKey, enabled},
	} {
		if err := s.save(item.key, item.value); err != nil {
			s.settingsFailed(err)
			return errors.New(s.persistenceError)
		}
	}
	s.host = host
	s.safety = v
	s.schedule = schedule{Enabled: enabled, Interval: 1440, Days: days}
	if s.settingsBlocked {
		s.settingsBlocked = false
		s.persistenceError = ""
	}
	return nil
}
