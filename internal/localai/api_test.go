package localai

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSettingsAndBindValidation(t *testing.T) {
	s, c := fixture(t)
	initial := state(s)
	if len(initial) != 21 || initial["endpoint"].(map[string]any)["baseURL"] != "http://127.0.0.1:11535/v1" || initial["activity"] != nil || initial["statusTone"] != "amber" || initial["settings"].(map[string]any)["modelPath"] != nil {
		t.Fatal(initial)
	}
	path := s.local.settingsPath()
	put(t, path, `{"port":"11536","modelID":"test"}`)
	cfg, err := s.local.load()
	if err != nil {
		t.Fatal(err)
	}
	if ep, err := cfg.endpoint(); err != nil || ep.baseURL() != "http://127.0.0.1:11536/v1" || !ep.loopback {
		t.Fatal(ep, err)
	}
	for _, ip := range []string{"", "localhost", "0.0.0.0", "::", "0:0:0:0:0:0:0:0", "*", "127.1", "127.0.0.1:80", "127.0.0.1\x00suffix", "256.0.0.1", "[::1]", "::ffff:127.0.0.1", "fe80::1", "fe80::1%en0", "::1%en0", "224.0.0.1", "ff02::1", "255.255.255.255"} {
		cfg.BindIP = ip
		if _, err := cfg.endpoint(); err == nil {
			t.Errorf("invalid address: %q", ip)
		}
	}
	cfg.BindIP = "127.0.0.2"
	if ep, err := cfg.endpoint(); err != nil || !ep.loopback {
		t.Fatal(ep, err)
	}
	cfg.BindIP = " 0:0:0:0:0:0:0:1 "
	if ep, err := cfg.endpoint(); err != nil || !ep.loopback || ep.baseURL() != "http://[::1]:11536/v1" {
		t.Fatal(ep, err)
	}
	for _, port := range []string{"0", "65536", " 44", "-2", "1.0", ""} {
		cfg.Port = port
		if _, err := cfg.endpoint(); err == nil {
			t.Error(port)
		}
	}
	for _, bad := range []string{`{"port":"11536","modelID":"test","bindIP":null}`, `{"port":11536,"modelID":"test"}`, `{"port":"1"}`, `{`} {
		put(t, path, bad)
		if _, err := s.local.load(); err == nil {
			t.Fatal("accepted malformed settings", bad)
		}
		malformed := New(c)
		st := state(malformed)
		if st["endpoint"] != nil || st["endpointError"] == nil {
			t.Fatal(st)
		}
		post(t, malformed, "start", "", 400)
		malformed.Close()
	}
	post(t, s, "start", `{"port":"0"}`, 400)
	post(t, s, "settings", `{"port":"11536","bindIP":"192.0.2.7","modelPath":" ~/model ","modelID":"alias"}`, 200)
	cfg, err = s.local.load()
	if err != nil || *cfg.ModelPath != filepath.Join(c.Home, "model") || cfg.ModelID != "alias" {
		t.Fatal(cfg, err)
	}
	for path, want := range map[string]os.FileMode{path: 0600, s.local.root: 0700} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Fatal(path, info, err)
		}
	}
	post(t, s, "settings", `{"modelPath":" "}`, 200)
	if state(s)["settings"].(map[string]any)["modelPath"] != nil {
		t.Fatal(state(s))
	}
	post(t, s, "select-model", `{"path":" ~/model "}`, 200)
	if state(s)["settings"].(map[string]any)["modelID"] != defaultModel {
		t.Fatal(state(s))
	}
	post(t, s, "select-model", `{"path":"  "}`, 400)
	post(t, s, "settings", `{} garbage`, 400)
	post(t, s, "settings", `[]`, 400)
	post(t, s, "unknown", "", 404)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/api/local-ai/setup", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}

func TestApprovedServerPrivacyStopRestartFailureAndCrash(t *testing.T) {
	s, _ := fixture(t)
	post(t, s, "setup", "", 200)
	if idle(t, s)["runtimeReady"] != true {
		t.Fatal(state(s))
	}
	post(t, s, "settings", `{"bindIP":"192.0.2.7","port":"11536","modelPath":"~/model"}`, 200)
	ep, err := s.cfg.endpoint()
	if err != nil || ep.loopback || ep.baseURL() != "http://192.0.2.7:11536/v1" {
		t.Fatal(ep, err)
	}
	if _, err := s.local.serve(s.cfg, nil, false); err == nil {
		t.Fatal("unapproved command")
	}
	s.start(nil)
	contains(t, s.message, "Confirm trusted-network access")
	stale := ep
	stale.port++
	s.start(&stale)
	contains(t, s.message, "endpoint changed")
	for _, body := range []string{"", `{`, `{"confirmNonLoopback":"true"}`, `{"confirmNonLoopback":true,"expectedBaseURL":"http://192.0.2.7:11537/v1"}`} {
		reply := post(t, s, "start", body, 409)
		if reply["requiresConfirmation"] != true || reply["baseURL"] != ep.baseURL() || reply["warning"] != networkWarning || reply["ok"] != false {
			t.Fatal(reply)
		}
	}
	const approval = `{"confirmNonLoopback":true,"expectedBaseURL":"http://192.0.2.7:11536/v1"}`
	python := s.local.python()
	if err := os.Remove(python); err != nil {
		t.Fatal(err)
	}
	post(t, s, "start", approval, 200)
	if state(s)["isActive"] != false {
		t.Fatal(state(s))
	}
	contains(t, state(s)["message"].(string), ep.baseURL(), "Set up the MLX runtime first")
	fake(t, python, `[[ "$4 $5 $6 $7 $8 ${13}" == 'serve --port 11536 --bind-ip 192.0.2.7 --allow-non-loopback' ]]
[[ "$OKBRAINCC_SERVER_CONSOLE" == 1 ]]
echo 'OKBRAINCC_LOCAL_AI_EVENT loading'
while [[ ! -f "$HOME/ready" ]];do sleep .02;done
echo 'OKBRAINCC_LOCAL_AI_READY http://192.0.2.7:11536/v1'
echo 'GET /v1/models?query-secret HTTP/1.1' >&2
echo 'Authorization: auth-secret' >&2
echo 'OKBRAINCC_LOCAL_AI_EVENT http GET /v1/models 200 prompt-secret'
echo 'OKBRAINCC_LOCAL_AI_EVENT http GET /health 200'
printf '%500sOKBRAINCC_LOCAL_AI_EVENT chat-failed\n' x
printf '\377OKBRAINCC_LOCAL_AI_EVENT chat-failed\n'
printf 'OKBRAINCC_LOCAL_AI_EVENT http POST /v1/chat/completions '
sleep .05
echo 200
while [[ ! -f "$HOME/burst" ]];do sleep .02;done
awk 'BEGIN {for (i=0;i<500;i++)print "OKBRAINCC_LOCAL_AI_EVENT http Other request 404"}'
echo 'OKBRAINCC_LOCAL_AI_EVENT http POST /v1/chat/completions 429'
exec sleep 10`)
	post(t, s, "start", approval, 200)
	waitFor := func(substr string) map[string]any {
		return until(t, s, 3*time.Second, func(st map[string]any) bool { return strings.Contains(st["serverConsole"].(string), substr) })
	}
	st := waitFor("Loading model and tokenizer")
	if st["isActive"] != true || st["activity"] != "starting" || st["canStop"] != true {
		t.Fatal(st)
	}
	put(t, filepath.Join(s.local.root, "ready"), "")
	st = waitFor("POST /v1/chat/completions → 200")
	if st["activity"] != "serving" || st["message"] != "Accepting API requests." || st["statusTone"] != "green" {
		t.Fatal(st)
	}
	text := st["serverConsole"].(string)
	contains(t, text, "Ready · "+ep.baseURL())
	excludes(t, text, "query-secret", "auth-secret", "prompt-secret", "/health", "Chat generation failed", "OKBRAINCC_")
	put(t, filepath.Join(s.local.root, "burst"), "")
	text = waitFor("→ 429")["serverConsole"].(string)
	if strings.Count(text, "\n") != serverLimit {
		t.Fatal("incorrect transcript limit")
	}
	contains(t, text, "Earlier server output was trimmed")
	reply := post(t, s, "stop", "", 200)
	contains(t, reply["localAI"].(map[string]any)["serverConsole"].(string), "Stopping Local AI")
	st = idle(t, s)
	if st["serverFailed"] != false || st["isActive"] != false {
		t.Fatal("stop failed")
	}
	contains(t, st["message"].(string), ep.baseURL())
	post(t, s, "start", "", 409)
	fake(t, python, "echo 'OKBRAINCC_LOCAL_AI_EVENT bind-unavailable';exit 1")
	post(t, s, "start", approval, 200)
	st = idle(t, s)
	if st["serverFailed"] != true || st["isActive"] != false {
		t.Fatal("bind should fail")
	}
	contains(t, st["serverConsole"].(string), "Address not available", "Local AI stopped", "could not start (exit code 1)")
	excludes(t, st["setupConsole"].(string), "Address not available")
	fake(t, python, "echo 'OKBRAINCC_LOCAL_AI_READY http://127.0.0.1:11536/v1?endpoint-secret';exec sleep 10")
	post(t, s, "start", approval, 200)
	text = idle(t, s)["serverConsole"].(string)
	contains(t, text, "Unexpected listener endpoint")
	excludes(t, text, "endpoint-secret")
	fake(t, python, `echo 'OKBRAINCC_LOCAL_AI_READY http://192.0.2.7:11536/v1'
echo 'OKBRAINCC_LOCAL_AI_EVENT chat-failed'
sleep 6 &
printf 'OKBRAINCC_LOCAL_AI_EVENT loading'
exit 22`)
	post(t, s, "start", approval, 200)
	st = idle(t, s)
	if st["serverFailed"] != true {
		t.Fatal("expected crash")
	}
	text = st["serverConsole"].(string)
	contains(t, text, "Chat generation failed", "exited unexpectedly (exit code 22)")
	excludes(t, text, "Loading model and tokenizer")
}

func TestCLIAndDownloadCompatibility(t *testing.T) {
	s, c := fixture(t)
	t.Setenv("HF_TOKEN", "sensitive")
	t.Setenv("PYTHONPATH", "sensitive")
	t.Setenv("HTTPS_PROXY", "https://proxy.invalid")
	put(t, s.local.settingsPath(), `{"port":"11536","modelID":"saved","bindIP":"192.0.2.7"}`)
	put(t, filepath.Join(s.local.model(), ".okbraincc-download-complete"), "")
	cmd, err := s.local.cliCommand([]string{"serve"})
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(cmd.Args, " ")
	contains(t, args, "-I -u ", "serve --port 11536 --bind-ip 127.0.0.1 --runtime mlx-python --model-id saved --model-path "+s.local.model())
	excludes(t, args, "--allow-non-loopback")
	env := strings.Join(cmd.Env, "\n")
	contains(t, env, "HF_HOME="+filepath.Join(s.local.root, "cache/huggingface"), "HF_HUB_DISABLE_IMPLICIT_TOKEN=1", "HF_HUB_DISABLE_TELEMETRY=1", "HTTPS_PROXY=https://proxy.invalid")
	excludes(t, env, "sensitive", "OKBRAINCC_SERVER_CONSOLE")
	cmd, err = s.local.cliCommand([]string{"serve", "--port", "5555", "--chat-alias", "different", "--chat-path", "~/folder"})
	if err != nil {
		t.Fatal(err)
	}
	contains(t, strings.Join(cmd.Args, " "), "--port 5555", "--model-id different --model-path "+filepath.Join(c.Home, "folder"))
	if executable("/usr/bin/python3") {
		mock, err := s.local.cliCommand([]string{"serve", "--runtime", "mock"})
		if err != nil {
			t.Fatal(err)
		}
		contains(t, strings.Join(mock.Args, " "), "/usr/bin/python3 -I -u", "--runtime mock --model-id mock")
	}
	for _, args := range []string{"check extra", "download extra", "setup extra", "serve --bind-ip 192.0.2.7", "serve --runtime other", "serve --port", "serve --port --foo", "serve --port 5 --port 6", "serve --port 65536", "serve --allow-non-loopback"} {
		if _, err := s.local.cliCommand(strings.Fields(args)); err == nil {
			t.Error(args)
		}
	}
	fake(t, s.local.python(), `if [[ "$4" == download ]];then [[ "$5" == "$HOME/models/qwen3-0.6b-4bit" ]];echo 'downloaded';fi`)
	post(t, s, "check", "", 200)
	idle(t, s)
	post(t, s, "download", "", 200)
	st := idle(t, s)
	if st["logs"] != "downloaded\n" || st["settings"].(map[string]any)["modelPath"] != s.local.model() {
		t.Fatal(st)
	}
}

func TestCloseAndMockIsolation(t *testing.T) {
	s, c := fixture(t)
	fake(t, s.local.python(), "echo Waiting;exec sleep 8")
	post(t, s, "setup", "", 200)
	until(t, s, 3*time.Second, func(st map[string]any) bool { return strings.Contains(st["setupConsole"].(string), "Waiting") })
	s.Close()
	s.Close()
	if st := state(s); st["busy"] != false || st["message"] != setupCancelled {
		t.Fatal(st)
	}
	post(t, s, "setup", "", 503)
	c.Mock = true
	mock := New(c)
	defer mock.Close()
	post(t, mock, "settings", `{"bindIP":"192.0.2.7"}`, 200)
	post(t, mock, "start", "", 409)
	for _, route := range []string{"check", "setup", "download"} {
		post(t, mock, route, "", 200)
		if state(mock)["busy"] != false {
			t.Fatal("mock started work")
		}
	}
	if _, err := os.Stat(s.local.settingsPath()); !os.IsNotExist(err) {
		t.Fatal("wrote mock settings")
	}
}
