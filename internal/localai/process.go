package localai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// All managed children get closed stdin and their own process group. Using the
// same comparable writer merges stdout and stderr onto a single pipe. WaitDelay
// bounds the drain after direct-child exit even if a descendant holds that pipe.
func startChild(cmd *exec.Cmd, output io.Writer) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if output == nil {
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	} else {
		cmd.Stdout, cmd.Stderr = output, output
	}
	cmd.WaitDelay = 250 * time.Millisecond
	return cmd.Start()
}

func (s *Service) launch(cmd *exec.Cmd, timeout time.Duration, output io.Writer, finish func(result)) error {
	if err := startChild(cmd, output); err != nil {
		return err
	}
	s.run(timeout, func(ctx context.Context) result { return wait(cmd, ctx) }, finish)
	return nil
}

func (s *Service) run(timeout time.Duration, task func(context.Context) result, finish func(result)) {
	var ctx context.Context
	if timeout > 0 {
		ctx, s.cancel = context.WithTimeout(context.Background(), timeout)
	} else {
		ctx, s.cancel = context.WithCancel(context.Background())
	}

	s.work.Add(1)
	go func() {
		defer s.work.Done()
		r := task(ctx)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.cancel()
		s.cancel = nil
		finish(r)
		s.activity = ""
	}()
}

type result struct {
	code                            int
	signal                          syscall.Signal
	cancelled, timedOut, readFailed bool
}

func (r result) success() bool { return r.code == 0 && r.signal == 0 && !r.cancelled && !r.timedOut }

func (r result) description() string {
	if r.signal != 0 {
		return fmt.Sprintf("signal %d", r.signal)
	}
	return fmt.Sprintf("exit code %d", r.code)
}

func wait(cmd *exec.Cmd, ctx context.Context) result {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var r result
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		r = interrupted(ctx)
	}
	// Setpgid above makes -pid our private group, never the parent's group.
	pid := cmd.Process.Pid
	signalGroup := func(sig syscall.Signal) {
		// Wait may have reaped the leader while an inherited pipe was
		// draining. Don't signal a PID that already has a new owner.
		if _, err := syscall.Getpgid(pid); err == syscall.ESRCH || (err == nil && cmd.Process.Signal(syscall.Signal(0)) == nil) {
			_ = syscall.Kill(-pid, sig)
		}
	}
	if r.cancelled || r.timedOut {
		signalGroup(syscall.SIGTERM)
		grace := time.NewTimer(2 * time.Second)
		defer grace.Stop()
		select {
		case err = <-done:
		case <-grace.C:
			signalGroup(syscall.SIGKILL)
			err = <-done
		}
	}
	// Terminate stubborn helper descendants even if their leader exited on TERM.
	signalGroup(syscall.SIGKILL)
	r.code = cmd.ProcessState.ExitCode()
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		r.signal = status.Signal()
	}
	var exit *exec.ExitError
	r.readFailed = err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay)
	return r
}

func interrupted(ctx context.Context) result {
	return result{code: 1, cancelled: ctx.Err() == context.Canceled, timedOut: ctx.Err() == context.DeadlineExceeded}
}
