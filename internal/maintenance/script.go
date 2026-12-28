package maintenance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

type executor func(context.Context, runType, map[string]string, io.Writer) (int, error)

func mockScript(_ context.Context, kind runType, _ map[string]string, w io.Writer) (int, error) {
	history := "apply_succeeded_actual_counts_unavailable"
	if kind == dryRun {
		history = "dry_run_zero_deletions"
	}
	fmt.Fprintf(w, "MOCK ONLY: no remote execution.\nCC_RESULT {\"outcome\":\"warning\",\"history\":%q,\"images\":null,\"restorationFailed\":false,\"partial\":false,\"error\":null}\n", history)
	return 0, nil
}

func (s *Service) command(ctx context.Context, kind runType, env map[string]string, w io.Writer) (*exec.Cmd, error) {
	name := actions[kind].script
	if name == "" || !filepath.IsAbs(s.config.Resources) {
		return nil, fmt.Errorf("Backup script was not found: %s", name)
	}
	dir := filepath.Join(s.config.Resources, "BackupAgent")
	path := filepath.Join(dir, name)
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("Backup script was not found: %s", name)
	}
	cmd := exec.CommandContext(ctx, "/bin/bash", path)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "OKBRAINCC_BACKUP_AGENT=1", "OKBRAINCC_ENV="+s.config.Env)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdout = w
	cmd.Stderr = w
	// bash execs the Python controller. Only signal that controller, never
	// SSH or its group. Python bounds the wait and restores offline writers.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	return cmd, nil
}

func (s *Service) runScript(ctx context.Context, kind runType, env map[string]string, w io.Writer) (int, error) {
	cmd, err := s.command(ctx, kind, env, w)
	if err != nil {
		return 0, err
	}
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if w, ok := exit.Sys().(syscall.WaitStatus); ok && w.Signaled() {
			return int(w.Signal()), nil
		}
		return exit.ExitCode(), nil
	}
	if errors.Is(err, context.Canceled) {
		return 0, nil
	}
	return 0, err
}
