package backup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func fixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestManifestLegacyAndZipHistory(t *testing.T) {
	s := testService(t, testConfig(t, nil))
	d := s.systems[prodbox].definition
	dir := filepath.Join(d.root, "runs")
	empty := d.loadPage(s.ctx, 30, s.usage)
	if empty.status.exists || empty.status.components[0].Size != "Missing" || len(empty.dates) != 0 {
		t.Fatal(empty)
	}
	now := time.Now()
	id := now.Format(runLayout) + "-42"
	legacy := now.AddDate(0, 0, -1).Format(runLayout)
	zip := now.AddDate(0, 0, -2).Format(runLayout)
	m := manifest{System: prodbox, RunID: id, Status: success, StartedAt: now.Format(timestampLayout), FinishedAt: now.Format(timestampLayout), ZipFile: id + ".zip", Components: []manifestComponent{
		{"db", "Database", "data/db/brain.db", "3M", true}, {"brain-data", "Brain Data", "data/brain-data", "7M", true},
	}, BackupLog: "error one\nerror two\nfailed three\nFAILED four\nerror five\nError six", Stdout: "not an error", Stderr: "Permission denied"}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	fixture(t, filepath.Join(dir, id+".manifest.json"), string(data))
	fixture(t, filepath.Join(dir, id+".zip"), "")
	fixture(t, filepath.Join(dir, zip+".zip"), "")
	fixture(t, filepath.Join(dir, "2029-other.txt"), "")
	fixture(t, filepath.Join(dir, "other.zip"), "")
	fixture(t, filepath.Join(dir, legacy+".manifest.json"), "malformed")
	fixture(t, filepath.Join(dir, legacy, "data", "db", "brain.db"), "")
	fixture(t, filepath.Join(dir, legacy, "backup.log"), "[2026-06-01 00:00:00] === Backup completed ===\n[2026-06-01 00:01:00] === Prodbox sandbox backup completed ===")
	fixture(t, filepath.Join(dir, legacy, "stdout.log"), "stdout")
	fixture(t, filepath.Join(dir, legacy, "stderr.log"), "stderr")
	p := d.loadPage(s.ctx, 30, s.usage)
	if !slices.Equal(p.dates, []string{id, legacy, zip}) || !slices.Equal(d.recentIDs(2), p.dates[:2]) {
		t.Fatal(p.dates)
	}
	if !p.status.current || !p.status.exists || !d.latest().Equal(parseTimestamp(m.FinishedAt)) {
		t.Fatal(p.status)
	}
	cs := p.status.components
	if cs[0].Count != 2 || cs[1].Count != 1 || cs[0].Path != filepath.Join(dir, id+".zip") || cs[2].LatestDate != nil || cs[0].Size != "3M" {
		t.Fatal(cs)
	}
	if len(p.status.errors) != 6 || p.status.errors[0] != "error two" || p.status.errors[5] != "Permission denied" {
		t.Fatal(p.status.errors)
	}
	got := request(t, s, "GET", "prodbox/item?itemId=snapshot-"+id, "", 200)
	if got["log"] != m.BackupLog+"\n\n"+m.Stdout+"\n\n"+m.Stderr {
		t.Fatal(got)
	}
	detail := d.loadDetails(s.ctx, legacy, s.usage)
	if detail.components[0].Size != "2M" || detail.components[0].Count != 1 || !strings.HasSuffix(detail.log, "\n\nstdout\n\nstderr") {
		t.Fatal(detail)
	}
	if !d.snapshot(legacy).completed.Equal(parseTimestamp("2026-06-01 00:01:00")) {
		t.Error("log completion fallback")
	}
	fixture(t, filepath.Join(dir, legacy, "metadata.env"), "status=success\nfinished_at=2026-06-02 00:00:00\n")
	if !d.snapshot(legacy).completed.Equal(parseTimestamp("2026-06-02 00:00:00")) {
		t.Error("metadata should take priority")
	}
	if !d.snapshot(zip).completed.Equal(runDate(zip)) || !strings.HasPrefix(d.loadDetails(s.ctx, zip, s.usage).log, "No backup run found") {
		t.Error("zip-only fallback")
	}
	if !strings.HasPrefix(d.loadDetails(s.ctx, "..", s.usage).log, "Invalid backup") {
		t.Error("invalid id accepted")
	}
}

func TestRestoreMigration(t *testing.T) {
	s := testService(t, testConfig(t, nil))
	d := s.systems[prodbox].definition
	dir := filepath.Join(d.root, "restore-runs")
	row := `{"id":"12345678-1111-4444-8888-00000000abcd","systemID":"prodbox","operation":"restore","trigger":"manual","startedAt":1234.25,"status":"running","detail":"Prodbox restore: test, Database","log":"progress"}`
	fixture(t, filepath.Join(dir, "one.json"), row)
	fixture(t, filepath.Join(dir, "wrong.json"), strings.Replace(row, "prodbox", "prodboxSandbox", 1))
	fixture(t, filepath.Join(dir, "corrupt.json"), "broken")
	request(t, s, "POST", "prodbox/refresh", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[prodbox].loading })
	runs := s.systems[prodbox].runs
	if len(runs) != 1 || runs[0].Status != stopped || !runs[0].FinishedAt.Equal(time.Date(2001, 1, 1, 0, 20, 34, 250000000, time.UTC)) || !strings.Contains(runs[0].Log, "saved session") {
		t.Fatal(runs)
	}
	data, err := json.Marshal(runs[0])
	if err != nil || !strings.Contains(string(data), `"startedAt":1234.25`) || strings.Contains(string(data), "exitCode") {
		t.Fatalf("%s %v", data, err)
	}
	item := s.systems[prodbox].items()[0]
	if item.Title != "Restore test, Database" || item.Date != nil || item.CanRestore || item.Active {
		t.Fatal(item)
	}
}

func TestLogLimitsAndScriptResolution(t *testing.T) {
	c := testConfig(t, nil)
	s := testService(t, c)
	b := s.systems[prodbox]
	v := s.command(b, "", restoreOption{})
	if _, err := v.scriptPath(); err == nil {
		t.Fatal("missing script should fail")
	}
	path := filepath.Join(c.Resources, "BackupAgent", v.name)
	fixture(t, path, "inert fixture, never executed")
	if got, err := v.scriptPath(); err != nil || got != path || len(v.args) != 0 || !slices.Contains(v.env, "OKBRAINCC_BACKUP_RETENTION_COUNT=30") {
		t.Fatal(got, err, v)
	}
	w := run{}
	writer := outputWriter{w.append}
	_, _ = writer.Write([]byte(strings.Repeat("あ", 120001) + "x"))
	if utf8.RuneCountInString(w.Log) != 120000 || !strings.HasSuffix(w.Log, "x") {
		t.Error("runner output not bounded")
	}
	log := filepath.Join(c.Home, "large.log")
	fixture(t, log, "ignored"+strings.Repeat("x", 60000))
	if got := tail(log); len(got) != 60000 || !strings.HasPrefix(got, "x") {
		t.Fatal(len(got))
	}
}

func TestRunnerFailureAndExitCode(t *testing.T) {
	s := testService(t, testConfig(t, nil))
	s.execute = func(_ context.Context, v invocation, output func(string)) (int, error) {
		if len(v.args) != 2 || v.args[1] != "--yes" {
			t.Errorf("args: %v", v.args)
		}
		output("fake output")
		return 7, nil
	}
	request(t, s, "POST", "prodbox/restore", `{"date":"2026-01-01-1200","optionId":"full","confirmed":true}`, 200)
	eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.systems[prodbox].active == nil && !s.systems[prodbox].loading
	})
	r := s.systems[prodbox].runs[0]
	if r.Status != failed || *r.ExitCode != 7 || !strings.Contains(r.Log, "Finished with exit code 7") {
		t.Fatal(r)
	}
}
