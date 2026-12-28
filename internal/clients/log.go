package clients

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

func timestamp() string { return time.Now().Format("2006-01-02 15:04:05") }

// Separate from the service lock: pipe draining never waits for a state
// transition or for a command being cancelled during shutdown.
type logFile struct {
	mu      sync.Mutex
	path    string
	problem error
}

func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.path == "" {
		return len(p), nil
	} // mock
	err := os.MkdirAll(filepath.Dir(l.path), 0700)
	if err == nil {
		var f *os.File
		f, err = os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err == nil {
			_, err = f.Write(p)
			f.Close()
		}
	}
	l.problem = err
	return len(p), nil
}

// Read at snapshot time rather than running an idle refresh timer. This
// picks up external appends and rotations, including while stopped.
func (l *logFile) tail() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.path == "" {
		return ""
	}
	if l.problem != nil {
		return "Could not write log: " + l.problem.Error()
	}
	st, err := os.Stat(l.path)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		return "Could not read log: " + err.Error()
	}
	if !st.Mode().IsRegular() {
		return "Could not read log: not a regular file"
	}
	f, err := os.Open(l.path)
	if err != nil {
		return "Could not read log: " + err.Error()
	}
	defer f.Close()
	const limit = 100000
	data, err := io.ReadAll(io.NewSectionReader(f, max(0, st.Size()-limit), limit))
	if err != nil {
		return "Could not read log: " + err.Error()
	}
	lines := strings.Split(strings.ToValidUTF8(string(data), "�"), "\n")
	return strings.Join(lines[max(0, len(lines)-100):], "\n")
}

func (l *logFile) event(format string, args ...any) {
	fmt.Fprintf(l, "[%s] %s\n", timestamp(), fmt.Sprintf(format, args...))
}

func quotedCommand(argv []string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

type output struct {
	mu   sync.Mutex
	text string
}

func (o *output) reset(title string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.text = "[" + timestamp() + "] " + title + "...\n"
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.text += string(p)
	const limit = 120000
	if len(o.text) > limit {
		for n := utf8.RuneCountInString(o.text); n > limit; n-- {
			_, size := utf8.DecodeRuneInString(o.text)
			o.text = o.text[size:]
		}
	}
	return len(p), nil
}

func (o *output) snapshot() string { o.mu.Lock(); defer o.mu.Unlock(); return o.text }
