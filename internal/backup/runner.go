package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

type invocation struct {
	resources, name, host string
	args, env             []string
}

type runner func(context.Context, invocation, func(string)) (int, error)

func validHost(host string) bool {
	// The deploy scripts pass the destination as one argument to ssh/rsync.
	// Never let a host setting be interpreted as a command-line option.
	return host != "" && !strings.HasPrefix(host, "-") && strings.IndexFunc(host, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) < 0
}

func (s *Service) command(b *system, date string, opt restoreOption) invocation {
	return s.commandFor(b.definition, b.host, b.root, b.schedule.retention, "", date, opt)
}

func (s *Service) commandFor(def definition, host, root string, retention int, runID, date string, opt restoreOption) invocation {
	v := invocation{resources: s.cfg.Resources, host: host, name: def.backupScript, env: []string{
		"PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"OKBRAINCC_BACKUP_AGENT=1", "OKBRAINCC_ENV=" + s.cfg.Env,
		"OKBRAINCC_BACKUP_ROOT=" + root, "OKBRAINCC_BACKUP_REMOTE_HOST=" + host,
	}}
	if date == "" {
		v.env = append(v.env, "OKBRAINCC_BACKUP_RETENTION_COUNT="+strconv.Itoa(retention))
		if runID != "" {
			v.env = append(v.env, "OKBRAINCC_BACKUP_RUN_ID="+runID)
		}
	} else {
		v.name = def.restoreScript
		v.args = []string{date}
		if opt.argument != "" {
			v.args = append(v.args, opt.argument)
		}
		v.args = append(v.args, "--yes")
	}
	return v
}

func (v invocation) scriptPath() (string, error) {
	roots := []string{v.resources, filepath.Join(v.resources, "Resources")}
	if v.resources == "" {
		roots = []string{filepath.Join("scripts", "deploy")}
	}
	for _, root := range roots {
		path := filepath.Join(root, "BackupAgent", v.name)
		if regular(path) {
			return filepath.Abs(path)
		}
	}
	return "", fmt.Errorf("Backup script was not found: %s", v.name)
}

type outputWriter struct{ output func(string) }

func (w *outputWriter) Write(p []byte) (int, error) {
	w.output(strings.ToValidUTF8(string(p), "�"))
	return len(p), nil
}

func runScript(ctx context.Context, v invocation, output func(string)) (int, error) {
	if !validHost(v.host) {
		return 0, errors.New("Invalid SSH host.")
	}
	if len(v.args) > 0 && !validSnapshot(v.args[0]) {
		return 0, errors.New("Invalid backup run id.")
	}
	path, err := v.scriptPath()
	if err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(ctx, "/bin/bash", append([]string{path}, v.args...)...)
	cmd.Dir = filepath.Dir(path)
	cmd.Env = append(cmd.Environ(), v.env...)
	w := &outputWriter{output}
	cmd.Stdout, cmd.Stderr = w, w
	// Give the script's EXIT trap time to clean up before escalating. Signal
	// only this invocation's group (including helpers holding the log pipe).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 6 * time.Second
	cmd.Cancel = func() error {
		group := -cmd.Process.Pid
		if err := syscall.Kill(group, syscall.SIGTERM); err != nil {
			if err == syscall.ESRCH {
				return os.ErrProcessDone
			}
			return err
		}
		deadline := time.Now().Add(5 * time.Second)
		for syscall.Kill(group, 0) == nil {
			if time.Now().After(deadline) {
				return syscall.Kill(group, syscall.SIGKILL)
			}
			time.Sleep(50 * time.Millisecond)
		}
		return nil
	}
	err = cmd.Run()
	if cmd.ProcessState == nil {
		return 0, err
	}
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return int(status.Signal()), nil
	}
	return cmd.ProcessState.ExitCode(), nil
}
