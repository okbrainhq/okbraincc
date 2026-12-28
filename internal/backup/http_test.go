package backup

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func request(t *testing.T, s *Service, method, path, body string, want int) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(method, "/api/backups/"+path, strings.NewReader(body)))
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != want {
		t.Fatalf("%s %s: %d %s (%v)", method, path, w.Code, w.Body.String(), err)
	}
	return result
}

// Port the backup run -> item flow from scripts/test-web-server.py, using
// httptest and the original fixtures rather than launching the application.
func TestMockRunAndItem(t *testing.T) {
	c := testConfig(t, nil)
	c.Mock = true
	c.Set = func(string, any) error { t.Error("mock persisted settings"); return nil }
	s := testService(t, c)
	first := request(t, s, "POST", "prodbox/run", "", 200)
	if first["itemId"] != "run-10000000-0000-0000-0000-000000000001" {
		t.Fatal(first)
	}
	item := request(t, s, "GET", "prodbox/item?itemId="+first["itemId"].(string), "", 200)
	if item["log"] != mockRunningLog || item["date"] != "" || len(item["components"].([]any)) != 0 {
		t.Fatal(item)
	}
	state := first["backup"].(map[string]any)
	if state["originalCron"] != "30 3 * * *" || state["originalSchedule"] != "03:30" || state["activeRunId"] != first["runId"] || len(state["restoreOptions"].([]any)) != 6 {
		t.Fatal(state)
	}
	items := state["items"].([]any)
	if len(items) != 3 || items[0].(map[string]any)["canRestore"] != false || items[1].(map[string]any)["canRestore"] != true || items[2].(map[string]any)["runId"] != nil {
		t.Fatal(items)
	}
	snap := request(t, s, "GET", "prodbox/item?itemId=snapshot-2026-05-23-0330", "", 200)
	if !strings.Contains(snap["log"].(string), "Backup completed") || len(snap["components"].([]any)) != 5 {
		t.Fatal(snap)
	}
	request(t, s, "POST", "prodbox/stop", "", 200)
	second := request(t, s, "POST", "prodbox/run", "", 200)
	request(t, s, "POST", "prodbox/stop", "", 200)
	restored := request(t, s, "POST", "prodbox/restore", `{"date":"2026-05-24-0330","optionId":"db","confirmed":true}`, 200)
	if second["runId"] == restored["runId"] {
		t.Fatal("stopped run still active")
	}
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil })
	for id, want := range map[string]string{second["itemId"].(string): "Stopped", restored["itemId"].(string): "Mock restore completed"} {
		log := request(t, s, "GET", "prodbox/item?itemId="+id, "", 200)["log"].(string)
		if !strings.Contains(log, want) || !strings.Contains(log, "no SSH command was run") {
			t.Fatal(log)
		}
	}
	request(t, s, "POST", "prodbox/settings", `{"intervalMinutes":42}`, 200)
	s.Start()
	s.Close()
	if entries, err := os.ReadDir(c.Home); err != nil || len(entries) != 0 {
		t.Fatal("mock touched disk")
	}
}

func TestAPIValidation(t *testing.T) {
	c := testConfig(t, nil)
	c.Mock = true
	s := testService(t, c)
	for _, tc := range []struct {
		method, path, body string
		status             int
		message            string
	}{
		{"POST", "nope/run", "", 404, "Unknown backup system or endpoint."},
		{"GET", "prodbox/run", "", 405, "Method not allowed."},
		{"GET", "prodbox/item?itemId=run-malformed", "", 400, "Invalid backup item identifier."},
		{"POST", "prodbox/settings", "[]", 400, "Invalid JSON body."},
		{"POST", "prodbox/settings", `{"remoteHost":" "}`, 400, "SSH host cannot be empty."},
		{"POST", "prodbox/settings", `{"remoteHost":"-option"}`, 400, "Invalid SSH host."},
		{"POST", "prodbox/restore", `{"date":"today","optionId":"full"}`, 400, "Restore requires date, optionId, and confirmed: true."},
		{"POST", "prodbox/restore", `{"date":"today","optionId":"apps","confirmed":true}`, 400, "Unknown restore option: apps."},
		{"POST", "prodbox/restore", `{"date":"../other","optionId":"full","confirmed":true}`, 400, "Invalid backup run id: ../other"},
	} {
		if result := request(t, s, tc.method, tc.path, tc.body, tc.status); result["error"] != tc.message {
			t.Errorf("%s: %v", tc.path, result)
		}
	}
	request(t, s, "POST", "prodbox/settings", "", 200)
}

func TestRestoreInvocationHistoryAndShutdown(t *testing.T) {
	c := testConfig(t, nil)
	c.Env = "prod"
	s := testService(t, c)
	started := make(chan invocation, 1)
	stoppedWorker := make(chan struct{})
	s.execute = func(ctx context.Context, v invocation, output func(string)) (int, error) {
		defer close(stoppedWorker)
		output("fixture line\n")
		started <- v
		<-ctx.Done()
		return 15, nil
	}
	path, _ := s.Directory("backup-sandbox")
	if path != filepath.Join(c.Home, "okbraincc-backups", "prodbox-sandbox") {
		t.Fatal(path)
	}
	response := request(t, s, "POST", "prodboxSandbox/restore", `{"date":"2026-05-25-0345","optionId":"upload-images","confirmed":true}`, 200)
	id := response["runId"].(string)
	var v invocation
	select {
	case v = <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("no restore invocation")
	}
	if v.name != "restore-prodbox-sandbox.sh" || !slices.Equal(v.args, []string{"2026-05-25-0345", "--images-only", "--yes"}) {
		t.Fatal(v)
	}
	for _, val := range []string{"OKBRAINCC_BACKUP_ROOT=" + path, "OKBRAINCC_ENV=prod", "OKBRAINCC_BACKUP_AGENT=1", "OKBRAINCC_BACKUP_REMOTE_HOST=arunoda@prodbox-sandbox.local"} {
		if !slices.Contains(v.env, val) {
			t.Error(val)
		}
	}
	if other := request(t, s, "POST", "prodboxSandbox/run", "", 200); other["runId"] != id {
		t.Fatal("overlapping backup launched")
	}
	request(t, s, "POST", "prodboxSandbox/refresh", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[sandbox].loading })
	if log := request(t, s, "GET", "prodboxSandbox/item?itemId=run-"+id, "", 200)["log"].(string); !strings.Contains(log, "fixture line") || strings.Contains(log, "saved session") {
		t.Fatal(log)
	}
	s.Close()
	s.Close()
	select {
	case <-stoppedWorker:
	default:
		t.Fatal("Close returned before cancellation")
	}
	request(t, s, "POST", "prodboxSandbox/run", "", 503)
	log, err := os.ReadFile(filepath.Join(path, "restore-runs", id+".log"))
	if err != nil || !strings.Contains(string(log), "Stop requested") || !strings.Contains(string(log), "Stopped") {
		t.Fatalf("final log %s %v", log, err)
	}
	runs := s.systems[sandbox].recentRestores(30)
	if len(runs) != 1 || runs[0].Status != stopped || *runs[0].ExitCode != 15 || runs[0].Log != string(log) {
		t.Fatal(runs)
	}
}
