package backup

import (
	"context"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"okbraincc/internal/config"
)

// Port of scripts/verify_scheduler.swift. Use its fixed Gregorian UTC day,
// independent of the machine's timezone and time of test execution.
func TestSchedulerIntervals(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 5, 26, h, m, 0, 0, time.UTC) }
	hourly := schedule{true, 60, 30}
	last := at(8, 22)
	var none time.Time
	for _, now := range []time.Time{at(8, 30), at(14, 45)} {
		if next := hourly.next(now, last, none); !next.Equal(at(9, 22)) {
			t.Errorf("hourly at %v: got %v", now, next)
		}
	}
	if now := at(14, 45); hourly.next(now, none, none) != now {
		t.Error("first backup must be due immediately")
	}
	for _, tc := range []struct {
		name                   string
		now, attempt           time.Time
		disabled, active, want bool
	}{
		{"early", at(9, 21), none, false, false, false},
		{"exact interval", at(9, 22), none, false, false, true},
		{"overdue", at(14, 45), none, false, false, true},
		{"throttled", at(9, 30), at(9, 0), false, false, false},
		{"attempt expired", at(10, 0), at(9, 0), false, false, true},
		{"disabled", at(10, 0), none, true, false, false},
		{"active", at(10, 0), none, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := hourly
			a.enabled = !tc.disabled
			if got := a.due(tc.now, last, tc.attempt, tc.active); got != tc.want {
				t.Fatalf("due=%v", got)
			}
		})
	}
	for n, want := range map[int]string{90: "Every 1h 30m", 60: "Every 1h", 15: "Every 15m"} {
		a := schedule{true, n, 30}
		if a.label() != want {
			t.Errorf("%d: %q", n, a.label())
		}
	}
}

func testConfig(t *testing.T, values map[string]any) config.Config {
	t.Helper()
	var mu sync.Mutex
	if values == nil {
		values = make(map[string]any)
	}
	return config.Config{Home: t.TempDir(), Resources: t.TempDir(), Env: "dev",
		Get: func(k string) any { mu.Lock(); defer mu.Unlock(); return values[k] },
		Set: func(k string, v any) error { mu.Lock(); defer mu.Unlock(); values[k] = v; return nil },
	}
}

func testService(t *testing.T, c config.Config) *Service {
	t.Helper()
	s := New(c)
	// Fail closed even if a test unintentionally starts the scheduler.
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		t.Errorf("unexpected script %q", v.name)
		return 1, nil
	}
	s.usage = func(context.Context, string) string { return "2M" }
	t.Cleanup(s.Close)
	return s
}

func eventually(t *testing.T, check func() bool) {
	t.Helper()
	timeout := time.After(4 * time.Second)
	for !check() {
		select {
		case <-timeout:
			t.Fatal("condition not reached")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestScheduleMigrationAndSettings(t *testing.T) {
	now := time.Now()
	c := testConfig(t, map[string]any{
		"backupAgent.scheduleHour.prodbox": 1, "backupAgent.scheduleMinute.prodbox": 30,
		"backupAgent.scheduleEnabled.prodbox": false, "backupAgent.retentionCount.prodbox": 999,
		"backupAgent.lastAutomaticAttemptDate.prodboxSandbox": now,
		"backupAgent.scheduleIntervalMinutes.prodboxSandbox":  0, "backupAgent.scheduleHour.prodboxSandbox": 9, "backupAgent.scheduleMinute.prodboxSandbox": 15,
	})
	s := testService(t, c)
	b := s.systems[prodbox]
	if b.schedule != (schedule{false, 90, 365}) || b.countdown(now) != "Automatic backups off" || c.Get("backupAgent.scheduleIntervalMinutes.prodbox") != 90 {
		t.Fatalf("bad migration: %+v", b.schedule)
	}
	other := s.systems[sandbox]
	if other.schedule != (schedule{true, 1, 30}) || other.countdown(now) != "Checking last backup..." {
		t.Fatal("interval did not take priority")
	}
	s.Start()
	s.Start()
	s.Wake()
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return b.ready && other.ready })
	s.mu.Lock()
	label := other.countdown(now)
	s.mu.Unlock()
	if label != "Next backup in 1m" {
		t.Fatalf("attempt not loaded: %s", label)
	}
	request(t, s, "POST", "prodbox/settings", `{"remoteHost":" user@test.local ","retentionCount":0,"intervalMinutes":4000}`, 200)
	s.Close()
	reloaded := testService(t, c).systems[prodbox]
	if reloaded.schedule != (schedule{false, 1440, 1}) || reloaded.host != "user@test.local" {
		t.Fatalf("settings not preserved: %+v", reloaded.schedule)
	}
}

func TestAutomaticAttemptAndLazyPage(t *testing.T) {
	c := testConfig(t, map[string]any{"backupAgent.scheduleEnabled.prodboxSandbox": false})
	s := testService(t, c)
	count := make(chan invocation, 4)
	s.execute = func(ctx context.Context, v invocation, log func(string)) (int, error) {
		count <- v
		log("test output")
		return 2, nil
	}
	s.Start()
	select {
	case v := <-count:
		if v.name != "backup-prodbox.sh" {
			t.Fatalf("unexpected script %v", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no automatic attempt")
	}
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].status != nil })
	if _, ok := c.Get("backupAgent.lastAutomaticAttemptDate.prodbox").(time.Time); !ok {
		t.Error("missing persisted attempt")
	}
	s.Wake()
	state := s.State(url.Values{"backupSystem": {sandbox}})["backups"].(map[string]any)[sandbox].(map[string]any)
	if !state["isLoading"].(bool) || state["status"].(map[string]any)["loaded"] != false {
		t.Fatal("sandbox page should be lazy")
	}
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[sandbox].status != nil })
	s.Close()
	if len(count) != 0 {
		t.Error("automatic retry not throttled")
	}
	if dir, ok := s.Directory("backup-prodbox"); !ok || dir != filepath.Join(c.Home, "okbraincc-backups-dev", "prodbox") {
		t.Fatal(dir)
	}
	if _, ok := s.Directory("backup-unknown"); ok {
		t.Error("unknown directory allowed")
	}
}
