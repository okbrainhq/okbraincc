package clients

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const systemPath = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

type commands struct {
	home, path string
	grace      time.Duration
}

func (c commands) lookup(binary string) string {
	if filepath.IsAbs(binary) {
		return binary
	}
	for _, dir := range filepath.SplitList(c.path) {
		path := filepath.Join(dir, binary)
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && st.Mode()&0111 != 0 {
			return path
		}
	}
	return ""
}

// Use direct argv, not a login shell: a GUI may have no useful inherited PATH,
// and neither rc files nor shell metacharacters should affect these commands.
func (c commands) start(ctx context.Context, out io.Writer, dir string, env []string, binary string, args ...string) (*exec.Cmd, error) {
	path := c.lookup(binary)
	if path == "" {
		return nil, fmt.Errorf("%s: executable not found", binary)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "HOME="+c.home, "PATH="+c.path)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// TERM the entire private group; WaitDelay bounds uncooperative leaders
	// and inherited stdout pipes. wait also kills lingering group members.
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = c.grace
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

func wait(cmd *exec.Cmd) error {
	err := cmd.Wait()
	// The leader can exit before its children, including on a normal exit.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	return err
}

func (c commands) run(ctx context.Context, out io.Writer, dir, binary string, args ...string) error {
	cmd, err := c.start(ctx, out, dir, nil, binary, args...)
	if err != nil {
		return err
	}
	return wait(cmd)
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var e *exec.ExitError
	if errors.As(err, &e) {
		if ws, ok := e.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return int(ws.Signal())
		}
		return e.ExitCode()
	}
	return -1
}

// Only recover orphaned client processes, including ones left by the old
// Swift app. Never pkill a substring: require our uid, launchd parent, an
// exact Node executable, entrypoint and this client's leading options.
func (c commands) orphanPattern(d definition) string {
	var names []string
	for _, dir := range filepath.SplitList(c.path) {
		names = append(names, regexp.QuoteMeta(filepath.Join(dir, "node")))
	}
	flags := "--host "
	if d.proxy() {
		flags = "(--multipath )?--server "
	}
	return "^(" + strings.Join(names, "|") + ") " + regexp.QuoteMeta(d.entry) + " " + flags
}

func (c commands) cleanup(d definition) {
	pattern := c.orphanPattern(d)
	matches := func() map[int]bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		data, err := exec.CommandContext(ctx, "/usr/bin/pgrep", "-u", strconv.Itoa(os.Geteuid()), "-P", "1", "-f", pattern).Output()
		if err != nil {
			return nil
		}
		pids := map[int]bool{}
		for _, v := range strings.Fields(string(data)) {
			if pid, e := strconv.Atoi(v); e == nil && pid > 1 && pid != os.Getpid() {
				pids[pid] = true
			}
		}
		return pids
	}
	old := matches()
	if len(old) == 0 {
		return
	}
	for pid := range old {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	time.Sleep(500 * time.Millisecond)
	for pid := range matches() {
		if old[pid] {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func (c commands) repository(ctx context.Context, d definition, update bool, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(c.home, 0700); err != nil {
		return err
	}
	if fi, err := os.Lstat(d.install); err == nil && !fi.IsDir() {
		return fmt.Errorf("A non-git directory already exists at %s. Move it before setup.", d.install)
	}
	if exists(filepath.Join(d.install, ".git")) {
		if !update {
			fmt.Fprintf(out, "[%s] Repository already installed at %s. Updating instead...\n", d.name, d.install)
		}
		fmt.Fprintf(out, "[%s] Updating repository at %s...\n", d.name, d.install)
		if err := c.run(ctx, out, d.install, "git", "fetch", "origin"); err != nil {
			return err
		}
		if err := c.run(ctx, out, d.install, "git", "reset", "--hard", "origin/main"); err != nil {
			return err
		}
	} else {
		if update {
			name := "OKRun"
			if d.proxy() {
				name = "OKProxy"
			}
			return fmt.Errorf("%s repository was not found at %s.", name, d.install)
		}
		entries, err := os.ReadDir(d.install)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if len(entries) > 0 {
			return fmt.Errorf("A non-git directory already exists at %s. Move it before setup.", d.install)
		}
		// git clone accepts an empty destination; no need to remove anything.
		fmt.Fprintf(out, "[%s] Cloning %s into %s...\n", d.name, d.repo, d.install)
		if err := c.run(ctx, out, c.home, "git", "clone", d.repo, d.install); err != nil {
			return err
		}
	}
	dir, where := d.work, " in web-switch"
	if d.proxy() {
		dir, where = d.install, ""
	}
	manifest := filepath.Join(dir, "package.json")
	if !exists(manifest) {
		if !d.proxy() {
			return fmt.Errorf("OKRun Local Switch entrypoint was not found at %s.", manifest)
		}
		fmt.Fprintln(out, "[OKProxy] Repository cloned. No package.json found; setup complete.")
		return nil
	}
	fmt.Fprintf(out, "[%s] Installing Node dependencies%s...\n", d.name, where)
	return c.run(ctx, out, dir, "npm", "install", "--omit=dev", "--no-audit", "--no-fund")
}
