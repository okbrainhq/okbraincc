// Package maintenance orchestrates the bundled DB maintenance transport. Only
// the transport owns remote execution, locking, cancellation and restoration.
package maintenance

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

type runType string

const (
	dryRun runType = "dryRun"
	apply  runType = "apply"
	vacuum runType = "vacuum"
)

var actions = map[runType]struct{ title, script, image string }{
	dryRun: {"Dry Run", "db-maintenance-dry-run.sh", "eye"},
	apply:  {"Clean up", "db-maintenance-apply.sh", "checkmark.circle"},
	vacuum: {"Vacuum", "db-maintenance-vacuum.sh", "arrow.down.circle"},
}

type trigger string

const (
	manual    trigger = "manual"
	automatic trigger = "automatic"
)

type status string

const (
	running    status = "running"
	success    status = "success"
	failed     status = "failed"
	stopped    status = "stopped"
	warning    status = "warning"
	incomplete status = "incomplete"
	partial    status = "partial"
	deferred   status = "deferred"
)

var titles = map[status]string{
	running: "Running", success: "Succeeded", failed: "Failed", stopped: "Stopped / outcome may be partial",
	warning: "Completed with warnings", incomplete: "Sweep in progress", partial: "Partial / needs attention", deferred: "Deferred / retry next cycle",
}

var uuid = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%X-%X-%X-%X-%X", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Swift's default JSONEncoder Date strategy is seconds since 2001-01-01,
// including fractional seconds. Only HTTP projections use ISO 8601 strings.
type date float64

const referenceUnix = 978307200

func dateOf(t time.Time) date {
	return date(float64(t.Unix()-referenceUnix) + float64(t.Nanosecond())/1e9)
}

func (d date) time() time.Time {
	sec, frac := math.Modf(float64(d))
	return time.Unix(int64(sec)+referenceUnix, int64(math.Round(frac*1e9)))
}

type run struct {
	ID       string         `json:"id"`
	Type     runType        `json:"runType"`
	Trigger  trigger        `json:"trigger"`
	Started  date           `json:"startedAt"`
	Finished *date          `json:"finishedAt,omitempty"`
	Status   status         `json:"status"`
	ExitCode *int           `json:"exitCode,omitempty"`
	Detail   string         `json:"detail"`
	Log      string         `json:"log"`
	Config   *configuration `json:"configuration,omitempty"`
	Report   *report        `json:"report,omitempty"`
}

type historyCount struct {
	Candidates int `json:"candidates"`
	Deleted    int `json:"deleted"`
}

type imageSummary struct {
	Mode             string         `json:"mode"`
	Batches          int            `json:"batches"`
	Examined         int            `json:"examined"`
	Candidates       int            `json:"candidates"`
	CandidateBytes   int64          `json:"candidateBytes"`
	Deleted          int            `json:"deleted"`
	DeletedBytes     int64          `json:"deletedBytes"`
	MissingFinalized int            `json:"missingFinalized"`
	Errors           int            `json:"errors"`
	Reasons          map[string]int `json:"reasons"`
	NextAfterID      *string        `json:"nextAfterID,omitempty"`
	SweepComplete    bool           `json:"sweepComplete"`
	CursorCanAdvance bool           `json:"cursorCanAdvance"`
	UnconfirmedBatch *bool          `json:"unconfirmedBatch,omitempty"`
}

type report struct {
	Outcome           string                  `json:"outcome"`
	History           string                  `json:"history"`
	Images            *imageSummary           `json:"images,omitempty"`
	RestorationFailed bool                    `json:"restorationFailed"`
	Partial           bool                    `json:"partial"`
	Error             *string                 `json:"error,omitempty"`
	HistoryCounts     map[string]historyCount `json:"historyCounts"`
	DatabaseCheck     *string                 `json:"databaseCheck,omitempty"`
	Compaction        *string                 `json:"compaction,omitempty"`
}

// Codable rejects absent/null non-optionals. Never interpret an incomplete
// terminal result (in particular missing restoration flags) as a success.
func decodeRequired(data []byte, dst any, keys ...string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, k := range keys {
		if v := fields[k]; v == nil || string(v) == "null" {
			return fmt.Errorf("missing %s", k)
		}
	}
	return json.Unmarshal(data, dst)
}

func (r *report) UnmarshalJSON(b []byte) error {
	type raw report
	return decodeRequired(b, (*raw)(r), "outcome", "history", "restorationFailed", "partial")
}

func (h *historyCount) UnmarshalJSON(b []byte) error {
	type raw historyCount
	return decodeRequired(b, (*raw)(h), "candidates", "deleted")
}

func (i *imageSummary) UnmarshalJSON(b []byte) error {
	type raw imageSummary
	return decodeRequired(b, (*raw)(i), "mode", "batches", "examined", "candidates", "candidateBytes", "deleted", "deletedBytes", "missingFinalized", "errors", "reasons", "sweepComplete", "cursorCanAdvance")
}

func parseReport(output string) *report {
	const prefix = "CC_RESULT "
	for {
		pos := strings.LastIndexByte(output, '\n')
		if data, ok := strings.CutPrefix(output[pos+1:], prefix); ok {
			var r report
			if json.Unmarshal([]byte(data), &r) != nil {
				return nil
			}
			return &r
		}
		if pos < 0 {
			return nil
		}
		output = output[:pos]
	}
}

func (r *report) status(code int) status {
	if r == nil {
		return failed
	}
	if r.RestorationFailed {
		if r.Partial {
			return partial
		}
		return failed
	}
	if r.Outcome == "deferred" {
		return deferred
	}
	if code != 0 {
		if r.Outcome == "stopped" {
			return stopped
		}
		if r.Partial || r.Outcome == "partial" {
			return partial
		}
		return failed
	}
	switch status(r.Outcome) {
	case success, warning, incomplete:
		return status(r.Outcome)
	}
	return failed
}

func (r *report) permitsApply() bool {
	return r != nil && (r.Outcome == "success" || r.Outcome == "warning" || r.Outcome == "incomplete") && r.History == "dry_run_zero_deletions" && !r.Partial && !r.RestorationFailed
}
