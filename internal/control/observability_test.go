package control

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestObservabilityMock(t *testing.T) {
	s := fixture(t)
	const base = "/api/observability/"
	const optIn = `{"enabled":true,"host":"sample.invalid"}`
	const body = `{"revision":2}`
	for _, tc := range []struct {
		method, path, body string
		status             int
		contains           string
	}{
		{"GET", "settings", "", 200, `"enabled":false`},
		{"POST", "snapshot", `{"revision":1}`, 409, ""},
		{"POST", "settings", `{"host":"sample.invalid"}`, 400, ""},
		{"POST", "settings", optIn, 200, `"mock":true`},
		{"GET", "snapshot", "", 404, ""},
		{"POST", "snapshot?host=other", body, 400, ""},
		{"POST", "snapshot", `{"revision":2,"command":"wrong"}`, 409, ""},
		{"POST", "snapshot", body, 200, `"status":"live"`},
		{"POST", "settings", `{"host":"","enabled":false}`, 200, `"enabled":false`},
		{"POST", "snapshot", body, 409, ""},
	} {
		if tc.method == "POST" && call(s, tc.method, base+tc.path, tc.body, func(r *http.Request) { r.Header.Del("X-OkBrainCC-Token") }).Code != 403 {
			t.Fatal("missing CSRF guard")
		}
		w := call(s, tc.method, base+tc.path, tc.body, nil)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.contains) {
			t.Fatalf("%s: %d %.100s", tc.path, w.Code, w.Body.String())
		}
		if tc.path == "snapshot" && w.Code == 200 {
			if strings.Contains(w.Body.String(), "sample.invalid") || strings.Count(w.Body.String(), `"host":`) != 360 || !strings.Contains(w.Body.String(), `"job_started"`) {
				t.Fatal("bad mock snapshot")
			}
			if strings.Contains(call(s, "GET", "/api/state", "", nil).Body.String(), "sample.invalid") {
				t.Fatal("global state leak")
			}
		}
	}
	if entries, err := os.ReadDir(s.cfg.Home); err != nil || len(entries) != 0 {
		t.Fatal("mock touched disk")
	}
}
