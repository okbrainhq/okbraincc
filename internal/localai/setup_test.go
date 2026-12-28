package localai

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"okbraincc/internal/config"
)

// Every executable is a temporary fixture. No sockets, MLX, real installer,
// model, credentials, external service, or user settings are needed.
func fixture(t *testing.T) (*Service, config.Config) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("OKBRAINCC_LOCAL_AI_HOME", filepath.Join(home, "Private Local AI"))
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		t.Setenv(key, "")
	}
	c := config.Config{Home: home, StateDir: home, Resources: filepath.Join(home, "Resources")}
	s := New(c)
	s.local.supportsMLX = true
	s.local.curl = filepath.Join(home, "disabled-curl")
	t.Cleanup(s.Close)
	put(t, filepath.Join(s.local.resources, "local_ai.py"), "fixture only")
	fake(t, filepath.Join(s.local.root, "uv-"+uvVersion), "exit 0")
	fake(t, s.local.python(), "exit 0")
	return s, c
}

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
}

func fake(t *testing.T, path, body string) {
	t.Helper()
	put(t, path, "#!/bin/bash\nset -eu\n"+body+"\n")
}

func state(s *Service) map[string]any { return s.State(nil)["localAI"].(map[string]any) }

func post(t *testing.T, s *Service, route, body string, want int) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "/api/local-ai/"+route, strings.NewReader(body)))
	var obj map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &obj); err != nil || w.Code != want {
		t.Fatalf("%s: got %d %s, wanted %d", route, w.Code, w.Body.String(), want)
	}
	if want == 200 && (obj["ok"] != true || obj["localAI"] == nil) {
		t.Fatalf("missing response fields: %v", obj)
	}
	return obj
}

func until(t *testing.T, s *Service, timeout time.Duration, condition func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st := state(s)
		if condition(st) {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not reached: %.1800v", state(s))
	return nil
}

func idle(t *testing.T, s *Service) map[string]any {
	t.Helper()
	return until(t, s, 4*time.Second, func(st map[string]any) bool { return st["busy"] == false })
}

func contains(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, v := range want {
		if !strings.Contains(text, v) {
			t.Fatalf("missing %q in %.1000s", v, text)
		}
	}
}

func excludes(t *testing.T, text string, hidden ...string) {
	t.Helper()
	for _, v := range hidden {
		if strings.Contains(text, v) {
			t.Fatalf("unexpected %q in output", v)
		}
	}
}

func TestPinnedInstaller(t *testing.T) {
	s, _ := fixture(t)
	root := s.local.root
	uv := filepath.Join(root, "uv-0.11.14")
	if err := os.Remove(uv); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.local.python()); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "fixture.gz")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	uvScript := `#!/bin/bash
set -eu
[[ "$UV_CACHE_DIR" == "$HOME/cache/uv" && "$UV_PYTHON_INSTALL_DIR" == "$HOME/python" ]]
[[ "$UV_NO_CONFIG $UV_NO_PROGRESS $UV_KEYRING_PROVIDER $NO_COLOR" == '1 1 disabled 1' ]]
[[ "$OKBRAINCC_SETUP_CONSOLE" == 1 ]]
if [[ "$1" == venv ]]; then
  [[ "$*" == "venv --python 3.12 --managed-python $HOME/venv" ]]
  printf '#!/bin/bash\n[[ "$1 $2 $4" == "-I -u check" ]] || exit 3\necho verified\n' > "$HOME/venv/bin/python"
  chmod 700 "$HOME/venv/bin/python"
  echo created
else
  [[ "$*" == "pip install --python $HOME/venv/bin/python --only-binary :all: mlx-lm==0.32.0 mlx==0.32.3 huggingface-hub" ]]
  echo installed
fi
`
	for _, name := range []string{"../unexpected", "uv-aarch64-apple-darwin/uv"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0777, Size: int64(len(uvScript))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(uvScript)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	put(t, archive, buf.String())
	stream := newSetupStream()
	i, err := s.local.installer(stream)
	if err != nil {
		t.Fatal(err)
	}
	if i.digest != "4333af5c0730d94323a7819bbdf87ce92dd07fc857d67fff0059e0fca31b5c02" {
		t.Fatal("unexpected pin")
	}
	i.curl = filepath.Join(root, "curl-stub")
	fake(t, i.curl, `[[ "$*" == "--disable --fail --location --silent --show-error --proto =https --proto-redir =https --connect-timeout 15 --max-time 300 --output "* ]]
[[ "${16}" == 'https://github.com/astral-sh/uv/releases/download/0.11.14/uv-aarch64-apple-darwin.tar.gz' ]]
cp "$HOME/fixture.gz" "${15}"`)
	if r := i.install(context.Background()); r.success() || stream.step != stages["verifyUV"] || executable(uv) {
		t.Fatal(stream.text())
	}
	contains(t, stream.text(), "checksum did not match")
	i.digest = fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))
	if r := i.install(context.Background()); !r.success() {
		t.Fatal(stream.text())
	}
	contains(t, stream.text(), "created", "installed", "verified")
	if st, err := os.Stat(uv); err != nil || st.Mode().Perm() != 0700 {
		t.Fatal("unsafe uv permissions", err)
	}
	if entries, _ := filepath.Glob(filepath.Join(root, ".uv.*")); len(entries) != 0 {
		t.Fatal(entries)
	}
	if _, err := os.Stat(filepath.Join(root, "unexpected")); !os.IsNotExist(err) {
		t.Fatal("unexpected archive member extracted")
	}
	if r := i.install(context.Background()); !r.success() {
		t.Fatal(stream.text())
	}
	contains(t, stream.text(), "existing pinned uv", "existing private Python")
}

func TestLiveSetupPrivacyBusyAndChattyFailure(t *testing.T) {
	s, _ := fixture(t)
	fake(t, filepath.Join(s.local.root, "uv-"+uvVersion), `[[ "$OKBRAINCC_SETUP_CONSOLE" == 1 ]]
printf 'OKBRAINCC_SETUP_STAGE=python\nstdout: preparing Python\342'
printf '\200\246\n'
printf 'stderr: index https://test-user:' >&2
sleep .1
printf 'test-password@private.invalid/simple?token=test-token\r\n' >&2
while [[ ! -f "$HOME/release" ]]; do sleep .02; done
printf 'OKBRAINCC_SETUP_STAGE=packages\n'
awk 'BEGIN {for(i=0;i<65000;i++) printf "chatty %06d%116s\n",i,"."; printf "https://test-user:";for(i=0;i<20000;i++)printf "x";print "test-long-password@private.invalid"}'
printf 'error: unable to fetch wheel from https://private.invalid/test-path-token' >&2
touch "$HOME/wrote-burst"
exit 23`)
	post(t, s, "setup", "", 200)
	live := until(t, s, 3*time.Second, func(st map[string]any) bool {
		return strings.Contains(st["setupConsole"].(string), "stderr: index [URL redacted]\n")
	})
	if live["activity"] != "setup" {
		t.Fatal(live)
	}
	contains(t, live["setupConsole"].(string), "stdout: preparing Python…\n")
	excludes(t, live["setupConsole"].(string), "test-password", "test-token", "test-user", "private.invalid")
	post(t, s, "setup", "", 200)
	post(t, s, "select-model", `{"path":"~"}`, 409)
	post(t, s, "settings", `{}`, 409)
	put(t, filepath.Join(s.local.root, "release"), "")
	// Intentionally do not poll state while several MiB are written.
	for end := time.Now().Add(25 * time.Second); ; {
		if _, err := os.Stat(filepath.Join(s.local.root, "wrote-burst")); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("child blocked on output")
		}
		time.Sleep(20 * time.Millisecond)
	}
	st := idle(t, s)
	fail := st["setupFailure"].(map[string]any)
	if st["runtimeReady"] != false || fail["step"] != stages["packages"] || fail["reason"] != "error: unable to fetch wheel from [URL redacted]" {
		t.Fatal(fail)
	}
	contains(t, st["message"].(string), "Setup Console")
	text := st["setupConsole"].(string)
	if len(text) > setupLimit+40 || !strings.HasPrefix(text, "[Earlier setup output was trimmed.]\n") || !strings.HasSuffix(text, "error: unable to fetch wheel from [URL redacted]\nMLX setup failed (exit code 23).\n") {
		t.Fatal("invalid setup tail", len(text))
	}
	contains(t, text, "[Overlong setup output line omitted.]\n")
	excludes(t, text, "test-long-password", "test-path-token", "OKBRAINCC_SETUP_STAGE=")
}

func TestSilentFailureAndInheritedPipe(t *testing.T) {
	s, _ := fixture(t)
	fake(t, s.local.python(), `printf 'OKBRAINCC_SETUP_STAGE=packages\nerror: recovered from a package mirror error\nOKBRAINCC_SETUP_STAGE=metal\nChecking MLX on Metal…\n'
exit 17`)
	post(t, s, "setup", "", 200)
	st := idle(t, s)
	fail := st["setupFailure"].(map[string]any)
	if fail["step"] != stages["metal"] || fail["reason"] != "Setup exited with code 17." {
		t.Fatal(fail)
	}
	contains(t, st["setupConsole"].(string), "recovered from a package mirror error", "MLX setup failed (exit code 17).\n")
	fake(t, s.local.python(), `if read -r input;then exit 43;fi
sleep 6 &
printf 'final diagnostic without a newline' >&2
exit 19`)
	post(t, s, "setup", "", 200)
	st = idle(t, s)
	if st["setupFailure"].(map[string]any)["reason"] != "Setup exited with code 19." {
		t.Fatal(st)
	}
	contains(t, st["setupConsole"].(string), "final diagnostic without a newline\n")
}

func TestLaunchFailureAndRetryRetainsSetupTranscript(t *testing.T) {
	s, _ := fixture(t)
	script := filepath.Join(s.local.resources, "local_ai.py")
	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
	post(t, s, "setup", "", 200)
	st := state(s)
	if st["busy"] != false || st["runtimeReady"] != false || st["setupFailure"].(map[string]any)["step"] != "Starting setup" {
		t.Fatal(st)
	}
	contains(t, st["setupConsole"].(string), "Could not start MLX setup:")
	put(t, script, "fixture only")
	fake(t, s.local.python(), "echo 'Metal check passed'")
	post(t, s, "setup", "", 200)
	st = idle(t, s)
	text := st["setupConsole"].(string)
	if st["runtimeReady"] != true || !strings.HasSuffix(text, "Metal check passed\nMLX setup complete. The runtime is ready.\n") {
		t.Fatal(st)
	}
	excludes(t, text, "Could not start")
	fake(t, s.local.python(), "echo 'post-setup check'")
	post(t, s, "check", "", 200)
	st = idle(t, s)
	if st["logs"] != "post-setup check\n" || st["setupConsole"] != text {
		t.Fatal(st)
	}
}

func TestSetupTimeoutCancellationAndCheckRecovery(t *testing.T) {
	s, _ := fixture(t)
	fake(t, s.local.python(), `trap '' TERM
exec sleep 8`)
	s.mu.Lock()
	s.setup(time.Second)
	s.mu.Unlock()
	st := idle(t, s)
	failure := st["setupFailure"].(map[string]any)
	if failure["step"] != stages["metal"] || st["runtimeReady"] != false {
		t.Fatal(st)
	}
	contains(t, failure["reason"].(string), "time limit")
	fake(t, s.local.python(), "echo Waiting; sleep .1; echo 'Still downloading packages'; exec sleep 8")
	post(t, s, "setup", "", 200)
	until(t, s, 2*time.Second, func(st map[string]any) bool {
		return strings.Contains(st["setupConsole"].(string), "Still downloading packages")
	})
	if post(t, s, "cancel-setup", "", 200)["localAI"].(map[string]any)["setupCancelling"] != true {
		t.Fatal("not cancelling")
	}
	st = idle(t, s)
	if st["setupCancelling"] != false || st["runtimeReady"] != false || st["setupFailure"] != nil || !strings.HasSuffix(st["setupConsole"].(string), setupCancelled+"\n") {
		t.Fatal(st)
	}
	s.mu.Lock()
	s.check(250 * time.Millisecond)
	s.mu.Unlock()
	if state(s)["activity"] != "checking" {
		t.Fatal(state(s))
	}
	st = idle(t, s)
	contains(t, st["message"].(string), "timed out")
	if st["runtimeReady"] != false {
		t.Fatal(st)
	}
	fake(t, s.local.python(), "exit 0")
	post(t, s, "setup", "", 200)
	if idle(t, s)["runtimeReady"] != true {
		t.Fatal("retry failed")
	}
}

func TestSetupCancellationRemovesStaging(t *testing.T) {
	s, _ := fixture(t)
	uv := filepath.Join(s.local.root, "uv-"+uvVersion)
	if err := os.Remove(uv); err != nil {
		t.Fatal(err)
	}
	fake(t, s.local.curl, `echo 'Fake download starting'
exec sleep 10`)
	post(t, s, "setup", "", 200)
	until(t, s, 3*time.Second, func(st map[string]any) bool {
		return strings.Contains(st["setupConsole"].(string), "Fake download starting")
	})
	post(t, s, "cancel-setup", "", 200)
	st := idle(t, s)
	if st["message"] != setupCancelled || executable(uv) {
		t.Fatal(st)
	}
	if matches, err := filepath.Glob(filepath.Join(s.local.root, ".uv.*")); err != nil || len(matches) > 0 {
		t.Fatal(matches, err)
	}
}

func TestHeadlessSetupExitStatus(t *testing.T) {
	s, _ := fixture(t)
	fake(t, s.local.python(), `[[ -z "${OKBRAINCC_SETUP_CONSOLE-}" ]] || exit 7
exit 39`)
	installer, err := s.local.installer(nil)
	if err != nil {
		t.Fatal(err)
	}
	failure := setupError{installer.install(context.Background())}
	if failure.ExitCode() != 39 {
		t.Fatal(failure)
	}
}
