package localai

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	setupLimit     = 64 * 1024
	lineLimit      = 16 * 1024
	setupCancelled = "MLX setup cancelled. You can run setup again."
)

var stages = map[string]string{
	"prepare":    "Preparing the private runtime",
	"downloadUV": "Downloading the pinned uv executable",
	"verifyUV":   "Verifying the uv download checksum",
	"unpackUV":   "Unpacking uv",
	"python":     "Preparing Python 3.12",
	"packages":   "Installing MLX LM and dependencies",
	"metal":      "Checking MLX on Metal",
}
var urlPattern = regexp.MustCompile(`(?i)[a-z0-9+.\-]*://\S*`)
var diagnostic = regexp.MustCompile(`(?i)\b(error:|fatal:|caused by:|curl:|local ai:|(failed|could not|cannot|can't|unable to|permission denied|no space left|not found|no such file|did not match|timed out|unauthorized|forbidden|needs native)\b)`)

func redact(text string) string {
	if !strings.Contains(text, "://") {
		return text
	}
	return urlPattern.ReplaceAllString(text, "[URL redacted]")
}

func compact(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) > 280 {
		return string([]rune(text)[:280]) + "…"
	}
	return text
}

type setupFailure struct{ step, reason string }

// Process both setup and ordinary runtime logs on the pipe reader. Never publish
// a partial or overlong line: a URL and its credentials can span many writes.
type transcript struct {
	mu                           sync.Mutex
	setup                        bool
	line, tail                   []byte
	discarding, afterCR, trimmed bool
	step, reason                 string
}

func newSetupStream() *transcript {
	return &transcript{setup: true, step: stages["prepare"], tail: []byte("Starting MLX setup…\n")}
}

func (t *transcript) Write(data []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, b := range data {
		if b == '\r' || b == '\n' {
			if b != '\n' || !t.afterCR {
				t.emit(true)
			}
			t.afterCR = b == '\r'
			continue
		}
		t.afterCR = false
		if len(t.line) == lineLimit {
			t.discarding = true
		} else {
			t.line = append(t.line, b)
		}
	}
	return len(data), nil
}

func (t *transcript) emit(newline bool) {
	defer func() { t.line = t.line[:0]; t.discarding = false }()
	if t.discarding {
		if t.setup {
			t.append("[Overlong setup output line omitted.]\n")
		}
		return
	}
	raw := strings.ToValidUTF8(string(t.line), "�")
	if id, ok := strings.CutPrefix(raw, "OKBRAINCC_SETUP_STAGE="); t.setup && ok && stages[id] != "" {
		t.step, t.reason = stages[id], ""
		return
	}
	text := redact(raw)
	if t.setup && diagnostic.MatchString(text) {
		t.reason = compact(text)
	}
	t.append(text)
	if newline {
		t.append("\n")
	}
}

func (t *transcript) append(text string) {
	t.tail = append(t.tail, text...)
	limit := setupLimit
	if !t.setup {
		limit = 12000 * utf8.UTFMax
	}
	if len(t.tail) > limit {
		t.trimmed = true
		t.tail = t.tail[len(t.tail)-limit:]
		for len(t.tail) > 0 && !utf8.RuneStart(t.tail[0]) {
			t.tail = t.tail[1:]
		}
	}
}

func (t *transcript) text() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	text := string(t.tail)
	if t.setup && t.trimmed {
		return "[Earlier setup output was trimmed.]\n" + text
	}
	if !t.setup && len(text) > 12000 {
		r := []rune(text)
		if len(r) > 12000 {
			return string(r[len(r)-12000:])
		}
	}
	return text
}

func (t *transcript) flush() {
	if len(t.line) > 0 || t.discarding {
		t.emit(t.setup)
	}
}

func (t *transcript) finish(r result) *setupFailure {
	t.flush()
	if r.readFailed {
		t.append("[Could not read all setup output.]\n")
	}
	reason := t.reason
	switch {
	case r.cancelled:
		t.append(setupCancelled + "\n")
		return nil
	case r.timedOut:
		reason = "Setup reached its time limit. Check the console and retry."
	case r.success():
		t.append("MLX setup complete. The runtime is ready.\n")
		return nil
	case r.signal != 0:
		reason = fmt.Sprintf("Setup was interrupted by signal %d.", r.signal)
	default:
		if reason == "" {
			reason = fmt.Sprintf("Setup exited with code %d.", r.code)
		}
		t.append("MLX setup failed (" + r.description() + ").\n")
		return &setupFailure{t.step, reason}
	}
	t.append("MLX setup failed. " + reason + "\n")
	return &setupFailure{t.step, reason}
}
