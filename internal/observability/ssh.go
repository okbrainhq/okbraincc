package observability

import (
	"bytes"
	"context"
	"os/exec"
	"regexp"
	"time"
)

// Only a direct SSH config alias or hostname. User, port and identity belong in
// trusted local SSH config; no destination URLs or command-line options.
var hostname = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_-]*(\.[a-zA-Z0-9_][a-zA-Z0-9_-]*)*$`)

func validHost(host string) bool { return len(host) <= 253 && hostname.MatchString(host) }

func sshCommand(ctx context.Context, host string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/usr/bin/ssh", "-n", "-T", "-a", "-x", "-S", "none",
		"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UpdateHostKeys=no",
		"-o", "ClearAllForwardings=yes", "-o", "Tunnel=no", "-o", "ControlMaster=no", "-o", "ForkAfterAuthentication=no",
		"-o", "PermitLocalCommand=no", "-o", "ProxyCommand=none", "-o", "ConnectTimeout=5",
		"-o", "ConnectionAttempts=1", "--", host,
		"/usr/bin/head -c 524289 -- /var/www/brain/.okbrain-observability/snapshot.json")
	cmd.WaitDelay = 500 * time.Millisecond
	return cmd
}

// Enforce the cap locally too, even for a misbehaving remote. Do not embed
// bytes.Buffer: its ReadFrom would bypass Write during os/exec's io.Copy.
type limitedOutput struct {
	buf      bytes.Buffer
	cancel   context.CancelFunc
	overflow bool
}

func (o *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > maxBytes-o.buf.Len() {
		o.overflow = true
		o.cancel()
		return 0, errInvalid
	}
	return o.buf.Write(p)
}

func readSSH(ctx context.Context, host string) (*snapshot, error) {
	if !validHost(host) {
		return nil, errInvalid
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &limitedOutput{cancel: cancel}
	cmd := sshCommand(ctx, host)
	cmd.Stdout = out // stdin and stderr remain nil (null device)
	err := cmd.Run()
	if out.overflow {
		return nil, errInvalid
	}
	if err != nil {
		return nil, err
	}
	return parse(out.buf.Bytes())
}
