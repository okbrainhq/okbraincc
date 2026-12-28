package localai

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"okbraincc/internal/config"
)

func (l localAI) resource(name string) (string, error) {
	path := filepath.Join(l.resources, name)
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("Missing Local AI resource %s. Rebuild the app bundle.", name)
	}
	return path, nil
}

// Never inherit arbitrary shell, Python or Hugging Face credentials/settings.
func (l localAI) command(executable string, args ...string) *exec.Cmd {
	cmd := exec.Command(executable, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + l.root,
		"HF_HOME=" + filepath.Join(l.root, "cache/huggingface"), "HF_HUB_DISABLE_TELEMETRY=1",
		"HF_HUB_DISABLE_IMPLICIT_TOKEN=1", "HF_HUB_ENABLE_HF_TRANSFER=0"}
	for _, key := range []string{"TMPDIR", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	return cmd
}

var errMock = errors.New("Local AI execution is disabled in mock mode.")

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && syscall.Access(path, 1) == nil
}

func (l localAI) runtime(mockRuntime bool, args ...string) (*exec.Cmd, error) {
	if l.mock {
		return nil, errMock
	}
	python := l.python()
	if mockRuntime {
		python = "/usr/bin/python3"
	}
	if !executable(python) {
		if mockRuntime {
			return nil, errors.New("Mock testing requires /usr/bin/python3 (Xcode Command Line Tools).")
		}
		return nil, errors.New("Set up the MLX runtime first.")
	}
	script, err := l.resource("local_ai.py")
	if err != nil {
		return nil, err
	}
	return l.command(python, append([]string{"-I", "-u", script}, args...)...), nil
}

func (l localAI) download() (*exec.Cmd, error) {
	if l.mock {
		return nil, errMock
	}
	if err := l.prepareRoot(); err != nil {
		return nil, err
	}
	return l.runtime(false, "download", l.model())
}

func (l localAI) serve(cfg settings, approved *endpoint, mockRuntime bool) (*exec.Cmd, error) {
	ep, err := cfg.endpoint()
	if err != nil {
		return nil, err
	}
	if !ep.loopback && (approved == nil || *approved != ep) {
		return nil, fmt.Errorf("Confirm trusted-network access before starting Local AI at %s.", ep.baseURL())
	}
	runtime, id := "mlx-python", cfg.ModelID
	if mockRuntime {
		runtime, id = "mock", "mock"
	}
	args := []string{"serve", "--port", strconv.Itoa(ep.port), "--bind-ip", ep.ip, "--runtime", runtime, "--model-id", id}
	if !ep.loopback {
		args = append(args, "--allow-non-loopback")
	}
	if cfg.ModelPath != nil {
		args = append(args, "--model-path", *cfg.ModelPath)
	}
	return l.runtime(mockRuntime, args...)
}

const usage = `Usage: OkBrainCC local-ai check | setup | download | serve [--port PORT]
                       [--runtime mlx-python|mock] [--chat-path FOLDER] [--chat-alias ID]
The CLI shares the GUI's environment, saved model and port. It always binds to 127.0.0.1, independently of the GUI's bind IP.
Set OKBRAINCC_ENV=dev to use the dev profile.`

// The original setup launcher propagated a failed stage's exit status.
type setupError struct{ result }

func (e setupError) Error() string { return "MLX setup failed (" + e.description() + ")." }

func (e setupError) ExitCode() int {
	if e.signal != 0 {
		return 128 + int(e.signal)
	}
	if e.code > 0 {
		return e.code
	}
	return 1
}

// CLI replaces the launcher for single Python commands. Multi-step setup
// instead forwards interrupts to the active stage and waits for cleanup.
func CLI(c config.Config, args []string) error {
	if len(args) == 0 || (len(args) == 1 && args[0] == "--help") {
		fmt.Println(usage)
		return nil
	}
	if len(args) == 1 && args[0] == "setup" {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
		defer cancel()
		oldMask := syscall.Umask(0077)
		defer syscall.Umask(oldMask)
		installer, err := local(c).installer(nil)
		if err != nil {
			return err
		}
		r := installer.install(ctx)
		if !r.success() {
			return setupError{r}
		}
		return nil
	}
	cmd, err := local(c).cliCommand(args)
	if err != nil {
		return err
	}
	if err := syscall.Exec(cmd.Path, cmd.Args, cmd.Env); err != nil {
		return fmt.Errorf("Could not run %s: %w", cmd.Path, err)
	}
	return nil
}

func (l localAI) cliCommand(args []string) (*exec.Cmd, error) {
	if len(args) == 1 {
		switch args[0] {
		case "check":
			return l.runtime(false, "check")
		case "download":
			return l.download()
		}
	}
	if len(args) == 0 || args[0] != "serve" {
		return nil, errors.New(usage)
	}
	cfg, err := l.load()
	if err != nil {
		return nil, err
	}
	cfg.BindIP = defaultBindIP // A network listener requires fresh GUI confirmation.
	mockRuntime := false
	seen := map[string]bool{}
	for i := 1; i < len(args); i += 2 {
		flag := args[i]
		if seen[flag] || i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
			return nil, errors.New(usage)
		}
		seen[flag] = true
		value := args[i+1]
		switch flag {
		case "--port":
			cfg.Port = value
		case "--chat-path":
			path := l.modelPath(value)
			cfg.ModelPath = &path
		case "--chat-alias":
			cfg.ModelID = value
		case "--runtime":
			if value != "mock" && value != "mlx-python" {
				return nil, errors.New(usage)
			}
			mockRuntime = value == "mock"
		default:
			return nil, errors.New(usage)
		}
	}
	return l.serve(cfg, nil, mockRuntime)
}
