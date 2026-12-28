package clients

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"okbraincc/internal/config"
)

type objectMap = map[string]any

func testService(t *testing.T, mock bool, prefs objectMap) *Service {
	t.Helper()
	if prefs == nil {
		prefs = objectMap{}
	}
	home := filepath.Join(t.TempDir(), "test home [a].it's")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	s := New(config.Config{Home: home, Env: "dev", Mock: mock,
		Get: func(k string) any { return prefs[k] }, Set: func(k string, v any) error { prefs[k] = v; return nil },
	})
	// No system binaries from PATH, user data, process enumeration or network.
	s.cmd.path = filepath.Join(home, ".local/bin")
	s.cmd.grace = 120 * time.Millisecond
	s.cleanup = func(definition) {}
	s.dist.client = &http.Client{Transport: fakeFiles{}}
	t.Cleanup(s.Close)
	return s
}

func request(t *testing.T, s *Service, method, path, body string, code int) objectMap {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	var m objectMap
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil || w.Code != code {
		t.Fatalf("%s %s: expected %d; got %d %q: %v", method, path, code, w.Code, w.Body.String(), err)
	}
	return m
}

func post(t *testing.T, s *Service, path, body string) objectMap {
	t.Helper()
	m := request(t, s, "POST", "/api/"+path, body, 200)
	key := "okproxy"
	if strings.HasPrefix(path, "switch/") {
		key = "localSwitch"
	}
	if len(m) != 2 || m["ok"] != true || m[key] == nil {
		t.Fatalf("unexpected response: %v", m)
	}
	return m[key].(objectMap)
}

func check(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func state(s *Service, x *client) objectMap { return s.State(nil)[x.key].(objectMap) }

func await(t *testing.T, s *Service, x *client, match func(objectMap) bool) objectMap {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		v := state(s, x)
		if match(v) {
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %v", v)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func status(m objectMap) objectMap { return m["status"].(objectMap) }

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestStateAndDefaults(t *testing.T) {
	s := testService(t, true, nil)
	full := s.State(nil)
	check(t, len(full), 2)
	for _, key := range []string{"okproxy", "localSwitch"} {
		m := full[key].(objectMap)
		check(t, len(m), 12)
		check(t, status(m), objectMap{"kind": "disabled", "title": "Disabled", "detail": nil})
		for _, f := range []string{"isEnabled", "isInstalled", "isBusy", "isRunning", "canConfigure", "canRun"} {
			check(t, m[f], false)
		}
		check(t, m["nodeStatus"].(objectMap)["path"], nil)
		check(t, m["latestLogLines"], "")
	}
	check(t, state(s, s.proxy)["settings"], objectMap{"serverHost": "", "targetHost": "localhost:3000", "multipathEnabled": true, "clientCertPath": "", "clientKeyPath": "", "caCertPath": "", "hasRequiredRuntimeFields": false, "missingRequiredFieldNames": []string{"server host", "client certificate", "client private key", "CA certificate"}})
	check(t, state(s, s.sw)["settings"], objectMap{"host": "127.0.0.1", "port": "9444", "statusPort": "8080", "hasRequiredRuntimeFields": true, "missingRequiredFieldNames": []string{}})
	check(t, s.proxy.log, filepath.Join(s.cfg.Home, ".okproxy-dev/logs/client.log"))
	check(t, s.sw.log, filepath.Join(s.cfg.Home, ".okrun-switch-dev/logs/local-switch.log"))
	p, d := definitions(config.Config{Home: s.cfg.Home, Env: "prod"})
	check(t, p.install, filepath.Join(s.cfg.Home, "okproxy"))
	check(t, d.install, filepath.Join(s.cfg.Home, "okrun-switch"))
	check(t, d.source, "https://github.com/okbrainhq/okrun/tree/main/web-switch")
}

func TestMigrationAndPersistence(t *testing.T) {
	prefs := objectMap{"okproxy.client.settings.v2": []byte(`{"serverHost":"old", "targetHost":null}`), "okproxy.client.enabled": false, "okrun.localSwitch.settings.v1": []byte(`{"host":"bind","port":"1","statusPort":"65535"}`)}
	s := testService(t, true, prefs)
	p := state(s, s.proxy)["settings"].(objectMap)
	check(t, p["serverHost"], "old")
	check(t, p["multipathEnabled"], true)
	check(t, p["targetHost"], "localhost:3000")
	check(t, state(s, s.sw)["settings"].(objectMap)["host"], "bind")
	post(t, s, "okproxy/settings", `{"multipathEnabled":false,"serverHost":22,"extra":true}`)
	post(t, s, "switch/settings", `{"host":"  ","port":"65536","statusPort":0}`)
	post(t, s, "switch/enabled", `{"enabled":false,"settings":{"host":"ignored"}}`)
	post(t, s, "okproxy/start", `{"settings":{"targetHost":"new"}}`)
	for _, k := range []string{s.proxy.settingsKey, s.sw.settingsKey} {
		var stored objectMap
		if err := json.Unmarshal(prefs[k].([]byte), &stored); err != nil {
			t.Fatal(err)
		}
		check(t, stored["hasRequiredRuntimeFields"], nil)
		check(t, stored["extra"], nil)
	}
	restored := testService(t, true, prefs)
	check(t, restored.proxy.settings, proxySettings{Server: "old", Target: "new", Multipath: false})
	check(t, restored.sw.settings, switchSettings{"  ", "65536", "65535"})
	check(t, restored.sw.settings.missing(), []string{"host", "port (1-65535)"})
	check(t, prefs["okrun.localSwitch.enabled"], false)
	check(t, restored.proxy.decode([]byte(`{"multipathEnabled":false,"targetHost":1}`)), restored.proxy.decode(nil))
	check(t, restored.sw.decode([]byte(`{"host":"incomplete"}`)), restored.sw.decode(nil))
	restored.cfg.Set = func(string, any) error { return errors.New("read only") }
	before := restored.proxy.settings
	check(t, request(t, restored, "POST", "/api/okproxy/settings", `{"targetHost":"lost"}`, 500)["error"], "read only")
	check(t, restored.proxy.settings, before)
}

func TestRoutesAndMockIsolation(t *testing.T) {
	s := testService(t, true, nil)
	s.cleanup = func(definition) { t.Error("unexpected process cleanup") }
	put(t, filepath.Join(s.cmd.path, "node"), "#!/bin/sh\ntouch_not_called=1; echo v22\n")
	put(t, s.proxy.log, "private")
	put(t, s.sw.log, "private")
	for _, x := range []*client{s.proxy, s.sw} {
		put(t, x.entry, "")
		put(t, filepath.Join(x.install, ".git"), "")
	}
	s.Start()
	s.Start()
	for _, prefix := range []string{"okproxy/", "switch/"} {
		base := "/api/" + prefix
		for _, bad := range []string{"null", "[]", "{", "{} {}"} {
			check(t, request(t, s, "POST", base+"settings", bad, 400), objectMap{"error": "Invalid JSON body."})
		}
		for _, bad := range []string{"", `{"enabled":"true"}`, "[]", "null"} {
			check(t, request(t, s, "POST", base+"enabled", bad, 400), objectMap{"error": "Expected { enabled: boolean }."})
		}
		check(t, request(t, s, "GET", base+"start", "", 404)["error"], "API route not found.")
		request(t, s, "POST", base+"unknown", "", 404)
		for _, action := range []string{"settings", "refresh", "start", "stop", "setup", "update", "install-node", "update-node"} {
			m := post(t, s, prefix+action, "")
			check(t, m["isRunning"], false)
			check(t, m["isBusy"], false)
			check(t, m["isInstalled"], false)
			check(t, m["latestLogLines"], "")
			check(t, m["nodeStatus"].(objectMap)["state"], "missing")
		}
		m := post(t, s, prefix+"enabled", `{"enabled":true}`)
		check(t, m["isEnabled"], false)
		check(t, status(m)["detail"], missingNode)
	}
	s.Close()
	s.Close()
	s.Start()
	request(t, s, "POST", "/api/switch/setup", "", 503)
	for _, path := range []string{s.sw.log, s.proxy.log} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		check(t, string(b), "private")
	}
}

func TestDirectoryAndLogBounds(t *testing.T) {
	s := testService(t, false, nil)
	for target, path := range map[string]string{"okproxy-install": s.cfg.Home, "switch-install": s.cfg.Home, "okproxy-logs": filepath.Dir(s.proxy.log), "switch-logs": filepath.Dir(s.sw.log)} {
		v, ok := s.Directory(target)
		check(t, ok, true)
		check(t, v, path)
	}
	_, ok := s.Directory("switch-logs/..")
	check(t, ok, false)
	put(t, s.proxy.entry, "")
	dir, _ := s.Directory("okproxy-install")
	check(t, dir, s.proxy.install)
	put(t, s.proxy.log, "older\n"+strings.Repeat("tail\n", 100))
	check(t, state(s, s.proxy)["latestLogLines"], strings.Repeat("tail\n", 99))
	put(t, s.proxy.log, "old"+strings.Repeat("x", 100000))
	check(t, len(s.proxy.logFile.tail()), 100000)
	s.proxy.output.Write([]byte("discard" + strings.Repeat("ä", 120000)))
	check(t, len([]rune(s.proxy.output.snapshot())), 120000)
}
