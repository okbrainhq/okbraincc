package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"okbraincc/internal/config"
)

func fixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/obs-example.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProducer(t *testing.T) {
	s, err := parse(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Samples) != 4 || len(s.Events) != 11 || s.Samples[0].App["cpu_pct"] != nil || *s.Samples[2].App["cpu_pct"] != 150.1 || *s.Samples[3].Jobs["running"] != 0 || *s.Events[6].Status != 500 {
		t.Fatal("fixture mismatch")
	}
	if s.status(s.Generated.Add(45*time.Second)) != "live" || s.status(s.Generated.Add(46*time.Second)) != "stale" || s.status(s.Generated.Add(-time.Hour)) != "stale" {
		t.Fatal("bad freshness")
	}
	for _, state := range []string{"stopped", "stopping"} {
		s.State = state
		if s.status(s.Generated) != state {
			t.Fatal(state)
		}
	}
	s.State = "running"
	s.Samples = []sample{}
	if s.status(s.Generated) != "empty" {
		t.Fatal("no samples")
	}
	mock, _ := demo(context.Background(), "")
	b, err := json.Marshal(mock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parse(b); err != nil || len(mock.Samples) != 360 {
		t.Fatal("mock not v1", err)
	}
	for _, data := range [][]byte{append(fixture(t), []byte(`{}`)...), append(b, bytes.Repeat([]byte(" "), maxBytes)...)} {
		if _, err := parse(data); err == nil {
			t.Fatal("accepted invalid extent")
		}
	}
	mock.Samples = append(mock.Samples, mock.Samples[359])
	b, _ = json.Marshal(mock)
	if _, err := parse(b); err == nil {
		t.Fatal("too many samples")
	}
}

func TestInvalid(t *testing.T) {
	raw := string(fixture(t))
	for _, r := range [][2]string{
		{`"version": 1`, `"version": 2`}, {`"interval_seconds": 10`, `"interval_seconds": 5`}, {`"state": "running"`, `"state": "debug"`},
		{`"info"`, `"trace"`}, {`"GET"`, `"secret"`}, {`"auth"`, `"/path"`}, {`"tools"`, `"private"`},
		{`"job_started"`, `"job_payload"`}, {`"code":`, `"message":"SECRET","code":`}, {`"load1"`, `"secret"`},
		{`"running":0`, `"running":10001`}, {`"rss_bytes":88000000`, `"rss_bytes":-1`}, {`12.25`, `112.25`},
		{`03:00:30Z`, `03:00:10Z`}, {`03:00:10Z`, `03:00:10+01:00`}, {`03:00:10Z`, `03:00:29Z`},
		{`"status":500`, `"status":999`}, {`"duration_ms":3`, `"duration_ms":-1`},
	} {

		data := strings.Replace(raw, r[0], r[1], 1)
		if _, err := parse([]byte(data)); data == raw || !errors.Is(err, errInvalid) {
			t.Errorf("accepted %v: %v", r, err)
		}
	}
}

func TestReadBounds(t *testing.T) {
	for _, host := range []string{"", "-v", "x y", "x\n", "user@host", "x;id", "../a", "a:22", "a..b", "x$", "host`echo`", strings.Repeat("a", 254)} {
		if validHost(host) {
			t.Fatal(host)
		}
	}
	for _, host := range []string{"brain-ssh", "example.org", "127.0.0.1"} {
		if !validHost(host) {
			t.Fatal(host)
		}
	}
	cmd := sshCommand(context.Background(), "demo") // inspect only, never execute
	args := strings.Join(cmd.Args, " ")
	for _, key := range []string{"/usr/bin/ssh -n -T -a -x -S none", "StrictHostKeyChecking=yes", "BatchMode=yes", "ClearAllForwardings=yes", "Tunnel=no", "PermitLocalCommand=no", "ProxyCommand=none", "-- demo /usr/bin/head -c 524289 -- /var/www/brain/.okbrain-observability/snapshot.json"} {
		if !strings.Contains(args, key) || cmd.Stderr != nil {
			t.Fatal(args)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := limitedOutput{cancel: cancel}
	if _, err := o.Write(make([]byte, maxBytes)); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Write([]byte("x")); err == nil || ctx.Err() == nil || o.buf.Len() != maxBytes {
		t.Fatal("did not cap output")
	}
}

func TestOptInAndCancellation(t *testing.T) {
	prefs := config.Config{Mock: true, StateDir: t.TempDir()}
	release, err := prefs.OpenPreferences()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	c := prefs // Leave the preference store in memory; inject a fake reader below.
	c.Mock = false
	h := New(c)
	call := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/observability/"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	h.read = func(context.Context, string) (*snapshot, error) { t.Fatal("unexpected read"); return nil, nil }
	if call("snapshot", `{"revision":1}`).Code != 409 || call("settings", `{"host":"-v","enabled":true}`).Code != 400 || call("settings", `{"host":"demo","enabled":true}`).Code != 200 {
		t.Fatal("opt in")
	}
	if got := New(c).current(); !got.Enabled || got.Host != "demo" {
		t.Fatal(got)
	}
	const body = `{"revision":2}`
	h.read = func(ctx context.Context, host string) (*snapshot, error) {
		if _, ok := ctx.Deadline(); !ok || host != "demo" {
			t.Fatal("unbounded")
		}
		return nil, errors.New("SECRET")
	}
	if w := call("snapshot", body); w.Code != 502 || strings.Contains(w.Body.String(), "SECRET") {
		t.Fatal(w)
	}
	started := make(chan struct{})
	h.read = func(ctx context.Context, _ string) (*snapshot, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan int, 1)
	go func() { done <- call("snapshot", body).Code }()
	<-started
	if call("snapshot", body).Code != 429 || call("settings", `{"host":"","enabled":false}`).Code != 200 || <-done != 409 || call("snapshot", body).Code != 409 {
		t.Fatal("did not cancel")
	}
}
