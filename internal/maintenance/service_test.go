package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"okbraincc/internal/config"
)

const okOutput = `CC_RESULT {"outcome":"success","history":"scoped_history_applied","images":null,"restorationFailed":false,"partial":false,"error":null,"historyCounts":{"tool_call_logs":{"candidates":12,"deleted":12}},"databaseCheck":"ok","compaction":"optimize-passive-checkpoint"}`
const progress = "CC_PROGRESS fixture batch committed\n"

type fixture struct {
	t     *testing.T
	c     config.Config
	now   time.Time
	prefs object
}

func setup(t *testing.T) *fixture {
	f := &fixture{t: t, now: time.Unix(1800000000, 0), prefs: object{}}
	f.c = config.Config{Home: t.TempDir(), Resources: t.TempDir(), Env: "dev", Get: func(k string) any { return f.prefs[k] }, Set: func(k string, v any) error { f.prefs[k] = v; return nil }}
	return f
}

func (f *fixture) store(e executor) *Service {
	s := New(f.c)
	s.now = func() time.Time { return f.now }
	s.execute = e
	if e == nil {
		s.execute = func(context.Context, runType, map[string]string, io.Writer) (int, error) {
			f.t.Error("unexpected script invocation")
			return 1, nil
		}
	}
	f.t.Cleanup(s.Close)
	return s
}

func respond(code int, text string) executor {
	return func(_ context.Context, _ runType, _ map[string]string, w io.Writer) (int, error) {
		io.WriteString(w, text)
		return code, nil
	}
}

func post(t *testing.T, s *Service, path, body string) object {
	t.Helper()
	return request(t, s, "POST", path, body, 200)
}

func request(t *testing.T, s *Service, method, path, body string, code int) object {
	t.Helper()
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, httptest.NewRequest(method, prefix+path, strings.NewReader(body)))
	var data object
	if rr.Code != code || json.Unmarshal(rr.Body.Bytes(), &data) != nil || rr.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("%s %s: %d %s", method, path, rr.Code, rr.Body.String())
	}
	if code >= 400 && (data["error"] == nil || len(data) != 1) {
		t.Fatalf("error JSON: %v", data)
	}
	return data
}

func await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out")
	}
	panic("unreachable")
}

func check(t *testing.T, ok bool, msg string) {
	t.Helper()
	if !ok {
		t.Fatal(msg)
	}
}

func TestDailyAutomaticOnline(t *testing.T) {
	f := setup(t)
	var calls int
	s := f.store(func(_ context.Context, kind runType, env map[string]string, w io.Writer) (int, error) {
		calls++
		if kind != apply || env[envPrefix+"DELETE_IMAGES"] != "1" || env[envPrefix+"RETENTION_DAYS"] != "10" || env[envPrefix+"DOWNTIME_ACKNOWLEDGED"] != "0" {
			t.Errorf("wrong action: %v %v", kind, env)
		}
		io.WriteString(w, okOutput)
		return 0, nil
	})
	check(t, s.schedule == (schedule{true, 1440, 10}) && s.countdown(f.now) == "Maintenance due now", "wrong schedule")
	s.Wake()
	s.wg.Wait()
	s.Wake()
	s.wg.Wait()
	check(t, calls == 1 && len(s.runs) == 1, "cleanup duplicated")
	r := s.runs[0]
	check(t, r.Status == success && r.Trigger == automatic && *r.Config.Policy == 3 && r.Report.HistoryCounts["tool_call_logs"].Deleted == 12, "invalid audit")
	check(t, s.countdown(f.now) == "Next run in 24h 0m", "wrong countdown")
	reloaded := f.store(nil)
	reloaded.Wake()
	check(t, !reloaded.IsRunning(), "successful daily cleanup repeated on reload")
}

func TestDisabledScheduleAndManualCleanup(t *testing.T) {
	f := setup(t)
	f.prefs[enabledKey] = false
	f.prefs[intervalKey] = 240
	f.prefs[retentionKey] = 23
	s := f.store(respond(0, okOutput))
	s.Wake()
	check(t, s.schedule == (schedule{false, 1440, 23}) && len(s.runs) == 0 && s.countdown(f.now) == "Automatic maintenance off", "disabled schedule lost")
	post(t, s, "cleanup", "")
	s.wg.Wait()
	check(t, len(s.runs) == 1 && s.runs[0].Type == apply && s.runs[0].Trigger == manual && f.prefs[attemptKey] == nil, "manual cleanup unavailable")
}

func TestFrozenSettings(t *testing.T) {
	f := setup(t)
	hold := make(chan struct{})
	defer close(hold)
	started := make(chan map[string]string, 1)
	s := f.store(func(ctx context.Context, _ runType, env map[string]string, w io.Writer) (int, error) {
		started <- env
		select {
		case <-ctx.Done():
		case <-hold:
		}
		io.WriteString(w, okOutput)
		return 0, nil
	})
	s.Wake()
	env := await(t, started)
	post(t, s, "settings", `{"retentionDays":30,"remoteHost":"new-fixture","database":"/different/fixture.db"}`)
	hold <- struct{}{}
	s.wg.Wait()
	c := s.runs[0].Config
	check(t, env[envPrefix+"RETENTION_DAYS"] == "10" && c.Days == 10 && s.schedule.Days == 30 && c.Safety.Database != s.safety.Database && c.Host != s.host, "settings changed in-flight")
}

func TestSettingsValidationAndReload(t *testing.T) {
	f := setup(t)
	s := f.store(nil)
	orig := s.host
	for _, invalid := range []string{"", "-oProxyCommand=unsafe", "host; echo unsafe", "user@host:22"} {
		body, _ := json.Marshal(object{"remoteHost": invalid, "database": "/fixture/database.db"})
		request(t, s, "POST", "settings", string(body), 400)
		check(t, s.host == orig && s.safety.Database != "/fixture/database.db" && f.prefs[hostKey] == nil, "invalid settings persisted")
	}
	post(t, s, "settings", `{"remoteHost":"  user@fixture.local ","isEnabled":false,"retentionDays":18,"database":"/fixture/database.db","uploadsDirectory":"/fixture/uploads","writerServices":"worker@1 brain"}`)
	next := f.store(respond(0, okOutput))
	post(t, next, "cleanup", "")
	next.wg.Wait()
	env := next.runs[0].Config.environment()
	check(t, !next.schedule.Enabled && env[envPrefix+"REMOTE_HOST"] == "user@fixture.local" && env[envPrefix+"RETENTION_DAYS"] == "18" && next.safety.Database == "/fixture/database.db" && next.safety.Uploads == "/fixture/uploads" && next.safety.Writers == "worker@1 brain", "settings lost")
	post(t, next, "settings", `{"retentionDays":999,"uploadsDirectory":" "}`)
	check(t, next.schedule.Days == 365 && next.safety.Uploads == defaultUploads, "normalization")
	post(t, next, "settings", `{"retentionDays":0}`)
	check(t, next.schedule.Days == 1, "minimum retention")
}

func TestLiveLogsStopAndNoOverlap(t *testing.T) {
	f := setup(t)
	for _, kind := range []runType{apply, vacuum} {
		started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		s := f.store(func(ctx context.Context, k runType, _ map[string]string, w io.Writer) (int, error) {
			if k != kind {
				t.Errorf("wrong kind %s", k)
			}
			io.WriteString(w, progress)
			close(started)
			<-ctx.Done()
			close(cancelled)
			<-release
			io.WriteString(w, okOutput)
			return 0, nil
		})
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
		})
		route := "cleanup"
		if kind == vacuum {
			route = "vacuum"
		}
		id := post(t, s, route, `{"confirmed":true}`)["runId"].(string)
		await(t, started)
		live := request(t, s, "GET", "runs/"+strings.ToLower(id), "", 200)
		check(t, live["report"] == nil && live["isRunning"] == true && strings.Contains(live["log"].(string), progress), "missing progress")
		check(t, post(t, s, "cleanup", "")["runId"] == id && post(t, s, "vacuum", `{"confirmed":true}`)["runId"] == nil, "overlapping maintenance")
		post(t, s, "stop", "")
		await(t, cancelled)
		m := post(t, s, "stop", "")["dbMaintenance"].(object)
		check(t, m["isStopping"] == true && m["activeRunId"] == id && strings.Count(s.runs[0].Log, "Stop requested;") == 1, "stop was not idempotent")
		close(release)
		s.wg.Wait()
		check(t, !s.IsRunning() && s.runs[0].Status == stopped, "stopped cleanup reported success")
		f.now = f.now.Add(time.Minute)
	}
}

func TestLegacyPolicyAndVacuumConsent(t *testing.T) {
	f := setup(t)
	f.prefs[safetyKey] = []byte(`{"deleteImages":false,"uploadsDirectory":"/fixture/uploads"}`)
	f.prefs["dbMaintenance.imageSweepCursors.v2"] = object{"old-scope": "300"}
	s := f.store(respond(0, okOutput))
	check(t, !s.safety.DeleteImages && s.safety.Uploads == "/fixture/uploads", "legacy preference overwritten")
	s.Wake()
	s.wg.Wait()
	env := s.runs[0].Config.environment()
	check(t, env[envPrefix+"AFTER_ID"] == "" && env[envPrefix+"DELETE_IMAGES"] == "1", "old policy controls cleanup")
	check(t, s.start(vacuum, manual, false) == "" && s.start(vacuum, automatic, true) == "", "unsafe Vacuum permitted")
	post(t, s, "vacuum", `{"confirmed":true}`)
	s.wg.Wait()
	env = s.runs[0].Config.environment()
	check(t, s.runs[0].Type == vacuum && env[envPrefix+"DELETE_IMAGES"] == "0" && env[envPrefix+"DOWNTIME_ACKNOWLEDGED"] == "1" && env[envPrefix+"WRITERS_ACKNOWLEDGED"] == "1" && !s.safety.Downtime && !s.safety.WritersAcknowledged, "vacuum consent not per-invocation")
}

func TestLaunchWakeAndClose(t *testing.T) {
	f := setup(t)
	f.prefs[enabledKey] = false
	s := f.store(nil)
	s.Start()
	s.Wake()
	s.Close()
	check(t, len(s.runs) == 0, "disabled scheduler ran")
	f.prefs[enabledKey] = true
	started := make(chan struct{})
	cancelled := make(chan struct{})
	restored := make(chan struct{})
	next := f.store(func(ctx context.Context, _ runType, _ map[string]string, w io.Writer) (int, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-restored
		return 130, nil
	})
	t.Cleanup(func() {
		select {
		case <-restored:
		default:
			close(restored)
		}
	})
	next.Start()
	next.Start()
	await(t, started)
	next.Wake()
	done := make(chan struct{})
	go func() { next.Close(); close(done) }()
	await(t, cancelled)
	select {
	case <-done:
		t.Fatal("Close did not wait for transport")
	default:
	}
	close(restored)
	await(t, done)
	next.Start()
	next.Wake()
	next.Close()
	check(t, len(next.runs) == 1 && next.runs[0].Status == stopped && strings.Contains(next.runs[0].Log, "UNCONFIRMED"), "incorrect shutdown")
	request(t, next, "POST", "cleanup", "", 503)
}

func TestPreviewVacuumDontDelayDailyCleanup(t *testing.T) {
	f := setup(t)
	s := f.store(respond(0, okOutput))
	s.mu.Lock()
	s.start(dryRun, manual, false)
	s.mu.Unlock()
	s.wg.Wait()
	post(t, s, "vacuum", `{"confirmed":true}`)
	s.wg.Wait()
	next := f.store(respond(0, okOutput))
	next.Wake()
	next.wg.Wait()
	check(t, len(next.runs) == 3 && next.runs[0].Type == apply, "daily apply delayed")
}

func TestRetryAfterRestart(t *testing.T) {
	f := setup(t)
	s := f.store(respond(2, `CC_RESULT {"outcome":"partial","history":"failed","restorationFailed":false,"partial":true}`))
	s.Wake()
	s.wg.Wait()
	check(t, s.runs[0].Status == partial && s.countdown(f.now) == "Next run in 1h 0m", "no hourly retry")
	f.now = f.now.Add(3500 * time.Second)
	next := f.store(nil)
	next.Wake()
	check(t, !next.IsRunning(), "early retry")
	f.now = f.now.Add(200 * time.Second)
	next = f.store(respond(0, okOutput))
	next.Wake()
	next.wg.Wait()
	check(t, len(next.runs) == 2 && next.runs[0].Type == apply && next.runs[0].Status == success, "no retry")
}

func TestFullAuditAndMissingReport(t *testing.T) {
	f := setup(t)
	s := f.store(respond(0, strings.Repeat("metadata only\n", 12000)+okOutput))
	post(t, s, "cleanup", "")
	s.wg.Wait()
	r := s.runs[0]
	log, err := os.ReadFile(filepath.Join(s.dir, r.ID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	next := f.store(respond(0, "fixture\n"))
	check(t, len(r.Log) > 120000 && string(log) == r.Log && reflect.DeepEqual(next.runs[0], r), "lost audit")
	post(t, next, "cleanup", "")
	next.wg.Wait()
	check(t, next.runs[0].Status == failed && strings.Contains(next.runs[0].Log, "UNCONFIRMED"), "missing report not surfaced")
}

func TestAuditFailure(t *testing.T) {
	f := setup(t)
	s := f.store(nil)
	s.dir = filepath.Join(f.c.Home, "file")
	if err := os.WriteFile(s.dir, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	post(t, s, "cleanup", "")
	check(t, s.persistenceError != "" && s.runs[0].Status == failed && !s.IsRunning(), "audit failure not blocking")
}

func TestCancellationOnLogFailureAndLaunchFailure(t *testing.T) {
	f := setup(t)
	var s *Service
	s = f.store(func(ctx context.Context, _ runType, _ map[string]string, w io.Writer) (int, error) {
		path := filepath.Join(s.dir, s.runs[0].ID+".log")
		if err := os.Remove(path); err != nil {
			return 1, err
		}
		if err := os.Mkdir(path, 0700); err != nil {
			return 1, err
		}
		io.WriteString(w, okOutput)
		if ctx.Err() == nil {
			t.Error("audit failure did not cancel")
		}
		_ = os.Remove(path)
		return 0, nil
	})
	post(t, s, "cleanup", "")
	s.wg.Wait()
	check(t, s.runs[0].Status == failed && strings.Contains(s.runs[0].Log, "Audit persistence failed"), "success with audit failure")
	s.execute = func(context.Context, runType, map[string]string, io.Writer) (int, error) {
		return 0, errors.New("fixture")
	}
	post(t, s, "cleanup", "")
	s.wg.Wait()
	check(t, s.runs[0].Status == failed && strings.Contains(s.runs[0].Log, "transport failed"), "launch failure lost")
}

func TestLegacyRecoverySelectionAndPruning(t *testing.T) {
	f := setup(t)
	s := f.store(respond(0, okOutput))
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		t.Fatal(err)
	}
	const id = "20000000-0000-0000-0000-000000000001"
	const old = `{"id":"` + id + `","runType":"apply","trigger":"automatic","startedAt":100,"finishedAt":200,"status":"success","exitCode":0,"detail":"old","log":"legacy"}`
	const interrupted = `{"id":"20000000-0000-0000-0000-000000000002","runType":"vacuum","trigger":"manual","startedAt":300,"status":"running","detail":"old","log":"live","configuration":{"remoteHost":"fixture","retentionDays":10,"safety":{},"imageAfterID":""}}`
	for name, data := range map[string]string{id + ".json": old, id + ".log": "legacy", "20000000-0000-0000-0000-000000000002.json": interrupted, "invalid.json": "{"} {
		if err := os.WriteFile(filepath.Join(s.dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	post(t, s, "refresh", "")
	check(t, len(s.runs) == 2, "recovery")
	a, b := s.runs[0], s.runs[1]
	check(t, a.Status == stopped && *a.Finished == 300 && strings.Contains(a.Log, "UNCONFIRMED") && a.Config.Safety.Uploads == "" && b.Config == nil && b.Report == nil && b.Log == "legacy", "legacy audit changed")
	state := s.State(url.Values{"dbRunId": {id}})["dbMaintenance"].(object)
	runs := state["runs"].([]object)
	check(t, runs[0]["log"] == nil && runs[1]["log"] == "legacy" && runs[1]["startedAt"] == "2001-01-01T00:01:40Z" && runs[1]["durationSeconds"] == 100, "selection or date mismatch")
	post(t, s, "cleanup", "")
	s.wg.Wait()
	check(t, len(s.runs) == 1, "old runs not pruned")
	for _, ext := range []string{".log", ".json"} {
		_, err := os.Stat(filepath.Join(s.dir, id+ext))
		check(t, os.IsNotExist(err), "old audit remains")
	}
}
