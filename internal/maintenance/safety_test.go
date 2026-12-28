package maintenance

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"okbraincc/internal/config"
)

func TestSafety(t *testing.T) {
	c := configuration{Host: "user_name-1@fixture.local", Days: 10, Safety: defaultSafety()}
	check(t, c.validate(apply) == nil && c.validate(vacuum) != nil, "offline guard")
	for _, bad := range []string{"", "-oCommand", "foo$bar", "user@host:22", "u@-host", "@host", "alias\n", "two words"} {
		x := c
		x.Host = bad
		check(t, x.validate(apply) != nil, "unsafe host: "+bad)
	}
	for _, bad := range []string{"/", "relative", " /x", "/x ", "/x/./db", "/x/../db", "/x\n/db", "/x\x00db", "/" + strings.Repeat("x", 1024)} {
		x := c
		x.Safety.Database = bad
		check(t, x.validate(apply) != nil, "unsafe database: "+bad)
		x = c
		x.Safety.Uploads = bad
		check(t, x.validate(apply) != nil, "unsafe uploads: "+bad)
	}
	for _, days := range []int{0, 1, 365, 366} {
		x := c
		x.Days = days
		check(t, (x.validate(dryRun) == nil) == (days == 1 || days == 365), "retention bounds")
	}
	c.Safety.DeleteImages = true
	check(t, c.validate(apply) != nil, "images allowed without uploads")
	c.Safety.Uploads = "/fixture with spaces/uploads"
	c.Safety.Downtime = true
	check(t, c.validate(vacuum) != nil, "missing writer consent")
	c.Safety.WritersAcknowledged = true
	c.Safety.Writers = "worker@1.service\tbrain"
	check(t, c.validate(vacuum) == nil, "valid writers rejected")
	for _, writers := range []string{"", "worker worker", "--writer", "worker;", "bad/x", strings.Repeat("a", 102), "a b c d e f g h i j k l m n o p q r s t u"} {
		x := c
		x.Safety.Writers = writers
		check(t, x.validate(vacuum) != nil && x.validate(apply) == nil, "offline-only validation: "+writers)
	}
}

func TestSafetyMigration(t *testing.T) {
	f := setup(t)
	f.prefs[legacySafetyKey] = []byte(`{"database":"/legacy.db","deleteImages":false,"downtimeAcknowledged":true,"writersAcknowledged":true}`)
	s := f.store(nil)
	check(t, s.safety.Database == "/legacy.db" && s.safety.Uploads == defaultUploads && s.safety.DeleteImages && f.prefs[safetyKey] != nil, "migration failed")
	c := s.freeze(apply, false)
	check(t, !c.Safety.Downtime && !c.Safety.WritersAcknowledged && c.imageMode() == "online-apply", "saved consent leaked")
	legacy := configuration{Host: "fixture", Days: 10, Safety: defaultSafety()}
	legacy.Safety.DeleteImages = true
	decoded, err := base64.StdEncoding.DecodeString(legacy.sweepKey())
	check(t, err == nil && string(decoded) == `["fixture","\/var\/www\/brain\/brain.db","","10","apply"]`, "legacy scope")
	f.prefs[safetyKey] = []byte(`{"deleteImages":false,"uploadsDirectory":" "}`)
	next := f.store(nil)
	check(t, !next.safety.DeleteImages && next.safety.Uploads == defaultUploads && next.safety.Database == defaultSafety().Database, "v2 re-enabled")
	var saved safety
	check(t, json.Unmarshal(f.prefs[safetyKey].([]byte), &saved) == nil && saved == next.safety, "v2 normalization not saved")
}

func TestBlockInvalidPrefsAndFailedSaves(t *testing.T) {
	f := setup(t)
	f.prefs[safetyKey] = []byte(`{`)
	s := f.store(nil)
	s.Wake()
	check(t, !s.schedule.Enabled && s.persistenceError != "" && len(s.runs) == 0, "invalid preferences enabled auto-run")
	f.prefs[safetyKey] = []byte(`{}`)
	f.prefs[hostKey] = "-bad"
	s = f.store(nil)
	s.Wake()
	check(t, len(s.runs) == 1 && s.runs[0].Status == failed && *s.runs[0].ExitCode == 2, "unsafe saved host not blocked")
	f.c.Set = func(k string, v any) error {
		if k == hostKey {
			return errors.New("fixture save failed")
		}
		f.prefs[k] = v
		return nil
	}
	next := f.store(nil)
	request(t, next, "POST", "settings", `{"remoteHost":"new-fixture"}`, 400)
	check(t, !next.schedule.Enabled && f.prefs[enabledKey] == false && next.persistenceError != "", "partial save enabled maintenance")
}

func TestScheduleBoundaries(t *testing.T) {
	m := schedule{Enabled: true, Interval: 1440, Days: 10}
	now := time.Unix(1800000000, 0)
	var never time.Time
	check(t, m.next(now, now, never) == now.Add(24*time.Hour) && m.next(now, never, now) == now.Add(time.Hour), "daily and retry anchors")
	check(t, !m.due(now, never, never, true) && m.due(now, never, never, false), "active guard")
	check(t, m.due(now.Add(24*time.Hour), now, now, false) && !m.due(now.Add(24*time.Hour-time.Nanosecond), now, now, false), "daily boundary")
	check(t, m.due(now.Add(time.Hour), now.Add(-time.Hour), now, false) && !m.due(now.Add(time.Hour-time.Nanosecond), never, now, false), "retry boundary")
	check(t, m.intervalLabel() == "Every 24h", "hour label")
	m.Interval = 15
	check(t, m.intervalLabel() == "Every 15m", "minute label")
	m.Interval = 80
	check(t, m.intervalLabel() == "Every 1h 20m", "mixed label")
	m.Enabled = false
	check(t, m.next(now, never, never).IsZero() && !m.due(now, never, never, false), "disabled schedule")
}

func TestTerminalReport(t *testing.T) {
	for _, tc := range []struct {
		outcome       string
		code          int
		part, restore bool
		want          status
	}{
		{"success", 0, false, false, success}, {"warning", 0, false, false, warning}, {"incomplete", 0, false, false, incomplete}, {"deferred", 1, false, false, deferred}, {"stopped", 130, true, false, stopped}, {"partial", 2, false, false, partial}, {"success", 1, false, false, failed}, {"other", 0, false, false, failed}, {"deferred", 0, false, true, failed}, {"stopped", 130, true, true, partial},
	} {
		r := report{Outcome: tc.outcome, Partial: tc.part, RestorationFailed: tc.restore, History: "dry_run_zero_deletions"}
		check(t, r.status(tc.code) == tc.want, "status: "+tc.outcome)
		check(t, r.permitsApply() == ((tc.outcome == "success" || tc.outcome == "warning" || tc.outcome == "incomplete") && !tc.part && !tc.restore), "apply gate")
	}
	for _, invalid := range []string{"{", `{"outcome":"success"}`, `{"outcome":"success","history":"h","partial":false,"restorationFailed":null}`, `{"outcome":"success","history":"h","partial":false,"restorationFailed":false,"images":{}}`} {
		check(t, parseReport(okOutput+"\nCC_RESULT "+invalid+"\n") == nil, "fell back to stale report")
	}
	check(t, parseReport(" CC_RESULT invalid\n"+okOutput+"\ntrailer").status(0) == success, "valid terminal result not found")
}

func TestStopNeverMasksRestorationFailure(t *testing.T) {
	f := setup(t)
	s := f.store(func(ctx context.Context, _ runType, _ map[string]string, w io.Writer) (int, error) {
		<-ctx.Done()
		io.WriteString(w, `CC_RESULT {"outcome":"partial","history":"h","restorationFailed":true,"partial":true}`)
		return 4, nil
	})
	post(t, s, "vacuum", `{"confirmed":true}`)
	post(t, s, "stop", "")
	s.wg.Wait()
	check(t, s.runs[0].Status == partial, "lost restoration failure")
}

func TestRouteContracts(t *testing.T) {
	f := setup(t)
	output := strings.Replace(okOutput, `"images":null`, `"images":{"mode":"online-apply","batches":1,"examined":17,"candidates":4,"candidateBytes":2000,"deleted":2,"deletedBytes":2000,"missingFinalized":0,"errors":0,"reasons":{"pins":2,"references":3},"sweepComplete":true,"cursorCanAdvance":false,"unconfirmedBatch":true}`, 1)
	s := f.store(respond(0, output))
	for _, body := range []string{"", "null", "{", "[]", `{"confirmed":false}`, `{"confirmed":"true"}`, `{"confirmed":1}`} {
		request(t, s, "POST", "vacuum", body, 400)
	}
	for _, body := range []string{"null", "{", "[]", "{}{}"} {
		request(t, s, "POST", "settings", body, 400)
	}
	request(t, s, "GET", "runs/bad-id", "", 404)
	request(t, s, "GET", "cleanup", "", 404)
	request(t, s, "POST", "dryRun", "", 404)
	start := post(t, s, "cleanup", "")
	id := start["runId"].(string)
	snap := start["dbMaintenance"].(object)
	check(t, len(snap) == 10 && snap["activeRunId"] == id && snap["activeRunType"] == "apply" && snap["isRunning"] == true && snap["persistenceError"] == nil, "state keys")
	s.wg.Wait()
	detail := request(t, s, "GET", "runs/"+id, "", 200)
	check(t, detail["statusTitle"] == "Succeeded" && detail["triggerTitle"] == "Manual" && detail["runTypeTitle"] == "Clean up" && detail["log"] != nil && len(detail["configuration"].(object)) == 2, "run keys")
	rep := detail["report"].(object)
	img := rep["images"].(object)
	check(t, rep["historyDeletedTotal"] == float64(12) && img["protectedCount"] == float64(5) && img["deletedBytesFormatted"] == "2 KB" && img["needsAnotherPass"] == true, "report keys")
	check(t, len(s.State(url.Values{})) == 1, "top-level shape")
}

func TestMockNoExternalEffects(t *testing.T) {
	home := t.TempDir()
	s := New(config.Config{Home: home, Mock: true, Get: func(string) any { panic("real preference read") }, Set: func(string, any) error { panic("real preference write") }})
	defer s.Close()
	post(t, s, "settings", `{"isEnabled":false}`)
	post(t, s, "cleanup", "")
	s.wg.Wait()
	post(t, s, "refresh", "")
	entries, err := os.ReadDir(home)
	check(t, err == nil && len(entries) == 0 && s.runs[0].Status == warning && strings.Contains(s.runs[0].Log, "MOCK ONLY"), "mock caused external effects")
}

func TestScriptPlanOnly(t *testing.T) {
	f := setup(t)
	s := f.store(nil)
	dir := filepath.Join(f.c.Resources, "BackupAgent")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for kind, script := range map[runType]string{apply: "db-maintenance-apply.sh", dryRun: "db-maintenance-dry-run.sh", vacuum: "db-maintenance-vacuum.sh"} {
		path := filepath.Join(dir, script)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		cmd, err := s.command(context.Background(), kind, s.freeze(kind, true).environment(), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		check(t, cmd.Dir == dir && cmd.Path == "/bin/bash" && len(cmd.Args) == 2 && cmd.Args[1] == path && cmd.Cancel != nil && cmd.Stdout == cmd.Stderr, "unexpected transport plan")
		// Deliberately never Start or Run a process.
	}
}
