package clients

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type fakeFiles map[string]string

func (f fakeFiles) RoundTrip(req *http.Request) (*http.Response, error) {
	data, ok := f[req.URL.String()]
	if !ok {
		return nil, fmt.Errorf("unexpected download %s", req.URL)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}, nil
}

func TestNodeDistribution(t *testing.T) {
	f := fakeFiles{nodeBase + "index.json": `[{"version":"v27.1.0","lts":false},{"version":"v24.0.0","lts":"test"}]`, nodeBase + "latest-v24.x/": "node-v24.1.0-darwin-arm64.tar.gz", nodeBase + "latest-v22.x/": "node-v22.1.0-darwin-x64.tar.gz"}
	dist := distribution{&http.Client{Transport: f}}
	ctx := context.Background()
	version, err := dist.resolve(ctx, "darwin-arm64", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	check(t, version, "v24.1.0")
	delete(f, nodeBase+"index.json")
	fallback, err := dist.resolve(ctx, "darwin-x64", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	check(t, fallback, "v22.1.0")
	const name = "node-v24.1.0-darwin-arm64.tar.gz"
	url := nodeBase + version + "/"
	f[url+name] = "fake archive"
	digest := sha256.Sum256([]byte("fake archive"))
	f[url+"SHASUMS256.txt"] = fmt.Sprintf("%x  %s.extra\n", digest, name)
	if _, err := dist.download(ctx, t.TempDir(), version, "darwin-arm64", io.Discard); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("expected verification failure, got %v", err)
	}
	f[url+"SHASUMS256.txt"] = fmt.Sprintf("%x  %s\n", digest, name)
	path, err := dist.download(ctx, t.TempDir(), version, "darwin-arm64", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	check(t, string(b), "fake archive")
}

func fakeNode(t *testing.T, s *Service, script string) {
	t.Helper()
	put(t, filepath.Join(s.cmd.path, "node"), "#!/bin/sh\nif [ \"$1\" = -v ]; then echo v20.1.0; exit; fi\n"+script+"\n")
}

func installed(t *testing.T, x *client) {
	t.Helper()
	put(t, filepath.Join(x.install, ".git"), "")
	put(t, x.entry, "")
}

func finished(m objectMap) bool { return m["isBusy"] == false }

func stopped(m objectMap) bool { return m["isRunning"] == false }

func logged(text string) func(objectMap) bool {
	return func(m objectMap) bool { return strings.Contains(m["latestLogLines"].(string), text) }
}

func TestNodeStatusAndValidation(t *testing.T) {
	s := testService(t, false, nil)
	put(t, filepath.Join(s.cmd.path, "node"), "#!/bin/sh\necho v19.1.0\n")
	m := post(t, s, "switch/refresh", "")
	check(t, m["nodeStatus"].(objectMap)["state"], "unsupported")
	check(t, status(post(t, s, "switch/start", ""))["detail"], missingNode)
	fakeNode(t, s, "exit 1")
	check(t, status(post(t, s, "switch/enabled", `{"enabled":true}`))["detail"], "Download and set up OKRun Local Switch first.")
	installed(t, s.sw)
	installed(t, s.proxy)
	check(t, status(post(t, s, "switch/enabled", `{"enabled":true,"settings":{"port":"0","statusPort":"NaN"}}`))["detail"], "Set port (1-65535), status port (1-65535) before starting OKRun Local Switch.")
	m = post(t, s, "okproxy/enabled", `{"enabled":true,"settings":{"serverHost":"host","clientCertPath":"~/absent","caCertPath":"~/ca","clientKeyPath":"~/key"}}`)
	check(t, m["isEnabled"], true)
	check(t, m["canRun"], true)
	check(t, status(m)["detail"], "Required file was not found: "+filepath.Join(s.cfg.Home, "absent")+".")
	m = post(t, s, "switch/install-node", "")
	check(t, status(m)["title"], "Installing Node.js")
	m = await(t, s, s.sw, finished)
	check(t, m["nodeStatus"].(objectMap)["state"], "available")
	if !strings.Contains(m["lastOperationOutput"].(string), "already installed") {
		t.Fatal(m)
	}
	// A forced update goes through the fake transport, never real network.
	check(t, status(post(t, s, "okproxy/update-node", ""))["title"], "Updating Node.js")
	check(t, status(await(t, s, s.proxy, finished))["kind"], "failed")
}

func TestProxyArgs(t *testing.T) {
	s := testService(t, false, nil)
	for _, path := range []string{"cert", "private key", "ca"} {
		put(t, filepath.Join(s.cfg.Home, path), "")
	}
	p := proxySettings{Server: " foo'; $var ", Target: " target ", Cert: " ~/cert ", Key: "~/private key", CA: "~/ca", Multipath: true}
	args, env, err := p.arguments(s.cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	check(t, len(env), 0)
	check(t, args, []string{"--multipath", "--server", "foo'; $var", "--target", "target", "--cert", filepath.Join(s.cfg.Home, "cert"), "--key", filepath.Join(s.cfg.Home, "private key"), "--ca", filepath.Join(s.cfg.Home, "ca")})
	p.Multipath = false
	plain, _, _ := p.arguments(s.cfg.Home)
	check(t, plain, args[1:])
	check(t, quotedCommand([]string{"a'b"}), `'a'\''b'`)
	for _, x := range []*client{s.proxy, s.sw} {
		pattern := regexp.MustCompile(s.cmd.orphanPattern(x.definition))
		options := "--host address"
		if x.proxy() {
			options = "--multipath --server address"
		}
		cmd := filepath.Join(s.cmd.path, "node") + " " + x.entry + " " + options
		if !pattern.MatchString(cmd) || pattern.MatchString("wrapper "+cmd) || pattern.MatchString(strings.Replace(cmd, x.entry, x.entry+".other", 1)) {
			t.Fatalf("wrong cleanup pattern: %s", pattern)
		}
	}
}

func TestAutorunStopAndShutdown(t *testing.T) {
	prefs := objectMap{"okrun.localSwitch.enabled": true, "okrun.localSwitch.settings.v1": []byte(`{"host":" a b ","port":" 1 ","statusPort":" 65535 "}`)}
	s := testService(t, false, prefs)
	installed(t, s.sw)
	fakeNode(t, s, `trap '' TERM
printf 'args: <%s>\n' "$@"
echo "cwd=$PWD"
echo "$OKBRAINCC_ENV $NODE_ENV $OKRUN_SWITCH_HOST $OKRUN_SWITCH_TLS_ENABLED $OKRUN_SWITCH_LOCAL_PORT $OKRUN_SWITCH_STATUS_PORT" >&2
exec /bin/sleep 10`)
	post(t, s, "switch/refresh", "")
	s.Start()
	s.Start()
	m := await(t, s, s.sw, logged("dev development a b false 1 65535"))
	check(t, status(m)["kind"], "running")
	for _, text := range []string{"args: <a b>", "args: <--tls-enabled>\nargs: <false>", "args: <--local-port>\nargs: <1>", "args: <--status-port>\nargs: <65535>", "cwd=" + s.sw.work} {
		if !logged(text)(m) {
			t.Fatalf("missing %s: %s", text, m["latestLogLines"])
		}
	}
	for _, op := range []string{"update-node", "setup", "update", "install-node"} {
		m = post(t, s, "switch/"+op, "")
		check(t, m["isBusy"], false)
		if !strings.Contains(m["lastOperationOutput"].(string), "Stop the switch before") {
			t.Fatal(m)
		}
	}
	check(t, status(post(t, s, "switch/stop", ""))["kind"], "stopping")
	m = await(t, s, s.sw, stopped)
	check(t, status(m)["kind"], "stopped")
	check(t, m["isEnabled"], true)
	check(t, status(post(t, s, "switch/start", ""))["kind"], "running")
	s.Close()
	check(t, state(s, s.sw)["isRunning"], false)
	check(t, prefs[s.sw.enabledKey], true)
}

func TestRepositoryCommandsAndExit(t *testing.T) {
	s := testService(t, false, objectMap{"okproxy.client.enabled": true, "okproxy.client.settings.v2": []byte(`{"serverHost":"a b","clientCertPath":"~/cert","clientKeyPath":"~/cert","caCertPath":"~/cert","multipathEnabled":false}`)})
	put(t, filepath.Join(s.cfg.Home, "cert"), "")
	fakeNode(t, s, `echo "working: $PWD; argv: $*"; exit 7`)
	put(t, filepath.Join(s.cmd.path, "git"), `#!/bin/sh
echo "git $@"
if [ "$1" = clone ]; then
 /bin/mkdir -p "$3/apps/client" "$3/.git"
 : > "$3/apps/client/index.js"
 : > "$3/package.json"
fi
`)
	put(t, filepath.Join(s.cmd.path, "npm"), "#!/bin/sh\necho \"$PWD: npm $*\" >&2\n")
	check(t, status(post(t, s, "okproxy/setup", ""))["title"], "Setting up OKProxy")
	m := await(t, s, s.proxy, func(m objectMap) bool { return finished(m) && stopped(m) })
	check(t, m["isInstalled"], true)
	check(t, status(m)["detail"], "OKProxy exited with code 7.")
	for _, text := range []string{"git clone https://github.com/okbrainhq/okproxy " + s.proxy.install, s.proxy.install + ": npm install --omit=dev --no-audit --no-fund", "Setup finished with exit code 0."} {
		if !strings.Contains(m["lastOperationOutput"].(string), text) {
			t.Fatalf("missing %s: %v", text, m)
		}
	}
	if !logged("working: " + s.proxy.work + "; argv: " + s.proxy.entry + " --server a b --target localhost:3000")(m) {
		t.Fatal(m)
	}
	post(t, s, "okproxy/enabled", `{"enabled":false}`)
	for _, x := range []string{"setup", "update"} {
		post(t, s, "okproxy/"+x, "")
		m = await(t, s, s.proxy, finished)
		if !strings.Contains(m["lastOperationOutput"].(string), "git fetch origin\ngit reset --hard origin/main") {
			t.Fatal(m)
		}
	}
	post(t, s, "switch/update", "")
	check(t, status(await(t, s, s.sw, finished))["detail"], "OKRun repository was not found at "+s.sw.install+".")
	put(t, filepath.Join(s.sw.install, "keep"), "precious")
	post(t, s, "switch/setup", "")
	check(t, status(await(t, s, s.sw, finished))["detail"], "A non-git directory already exists at "+s.sw.install+". Move it before setup.")
	installed(t, s.sw)
	post(t, s, "switch/setup", "")
	check(t, status(await(t, s, s.sw, finished))["detail"], "OKRun Local Switch entrypoint was not found at "+filepath.Join(s.sw.work, "package.json")+".")
	put(t, filepath.Join(s.sw.work, "package.json"), "")
	post(t, s, "switch/update", "")
	m = await(t, s, s.sw, finished)
	if !strings.Contains(m["lastOperationOutput"].(string), s.sw.work+": npm install") {
		t.Fatal(m)
	}
}

func TestCancelBusy(t *testing.T) {
	s := testService(t, false, nil)
	fakeNode(t, s, "exit 1")
	put(t, filepath.Join(s.cmd.path, "git"), "#!/bin/sh\necho waiting\nexec /bin/sleep 10\n")
	post(t, s, "switch/setup", "")
	await(t, s, s.sw, func(m objectMap) bool { return strings.Contains(m["lastOperationOutput"].(string), "waiting") })
	check(t, status(post(t, s, "switch/update", ""))["title"], "Setting up OKRun Local Switch")
	before := time.Now()
	s.Close()
	if time.Since(before) > 3*time.Second {
		t.Fatal("shutdown did not cancel git")
	}
	check(t, state(s, s.sw)["isBusy"], false)
}
