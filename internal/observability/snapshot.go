// Package observability reads the private, bounded OKBrain snapshot on demand.
package observability

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const maxBytes = 512 << 10

var errInvalid = errors.New("invalid snapshot")

type snapshot struct {
	Version   int       `json:"version"`
	Generated time.Time `json:"generated_at"`
	Started   time.Time `json:"started_at"`
	State     string    `json:"state"`
	Interval  int       `json:"interval_seconds"`
	Samples   []sample  `json:"samples"`
	Events    []event   `json:"events"`
}

type sample struct {
	At   time.Time `json:"at"`
	Host metrics   `json:"host"`
	App  metrics   `json:"app"`
	Jobs metrics   `json:"jobs,omitempty"`
}

// A missing gauge must not become a zero, including after JSON round trips.
type metrics map[string]*float64

var hostFields = strings.Fields("cpu_count cpu_pct load1 mem_total_bytes mem_used_bytes disk_total_bytes disk_free_bytes rx_bps tx_bps")
var appFields = strings.Fields("cpu_pct rss_bytes goroutines heap_bytes gc_total rx_bps tx_bps requests_total errors_total in_flight")
var jobFields = strings.Fields("running queued scheduled active_runs pending_wakes")

func (m metrics) valid(fields []string, limit float64) bool {
	for k, p := range m {
		if !slices.Contains(fields, k) || p == nil || *p < 0 || *p > limit {
			return false
		}
		switch k {
		case "cpu_pct", "load1", "rx_bps", "tx_bps":
		default:
			if *p != math.Trunc(*p) {
				return false
			}
		}
	}
	return true
}

type event struct {
	At       time.Time `json:"at"`
	Level    string    `json:"level"`
	Code     string    `json:"code"`
	Method   string    `json:"method,omitempty"`
	Route    string    `json:"route_group,omitempty"`
	Job      string    `json:"job_group,omitempty"`
	Status   *int      `json:"status,omitempty"`
	Duration *float64  `json:"duration_ms,omitempty"`
}

func (e event) valid() bool {
	if e.Level != "info" && e.Level != "warn" && e.Level != "error" {
		return false
	}
	switch e.Code {
	case "http_request", "http_panic", "http_aborted":
		switch e.Method {
		case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "OTHER":
		default:
			return false
		}
		switch e.Route {
		case "auth", "static", "chat", "jobs", "agents", "web_app", "api", "page", "other":
		default:
			return false
		}
		return e.Job == "" && (e.Status == nil || *e.Status >= 100 && *e.Status <= 599) && e.Duration != nil && *e.Duration >= 0 && *e.Duration <= 1e13
	case "server_started", "server_stopping", "server_stopped", "snapshot_write_failed", "jobs_unavailable", "jobs_recovered":
		if e.Job != "" {
			return false
		}
	case "job_started", "job_succeeded", "job_stopped", "job_failed", "job_save_failed", "job_poll_failed", "job_recovery_failed":
		switch e.Job {
		case "", "chat", "tools", "memory", "other":
		default:
			return false
		}
	default:
		return false
	}
	return e.Method == "" && e.Route == "" && e.Status == nil && e.Duration == nil
}

func utc(t time.Time) bool {
	_, offset := t.Zone()
	return !t.IsZero() && offset == 0
}

// Fail closed on schema drift. Never include decoder errors or raw bytes in the API.
func parse(data []byte) (*snapshot, error) {
	if len(data) > maxBytes || !utf8.Valid(data) {
		return nil, errInvalid
	}
	var s snapshot
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&s) != nil || d.Decode(new(any)) != io.EOF || s.Version != 1 || s.Interval != 10 ||
		!utc(s.Generated) || !utc(s.Started) || s.Generated.Before(s.Started) ||
		(s.State != "running" && s.State != "stopping" && s.State != "stopped") ||
		s.Samples == nil || s.Events == nil || len(s.Samples) > 360 || len(s.Events) > 100 {
		return nil, errInvalid
	}
	prev := s.Started
	for _, v := range s.Samples {
		if !utc(v.At) || v.At.Before(prev) || v.At.After(s.Generated) || v.Host == nil || v.App == nil ||
			!v.Host.valid(hostFields, 1<<53-1) || !v.App.valid(appFields, 1<<53-1) || !v.Jobs.valid(jobFields, 10000) {
			return nil, errInvalid
		}
		if cpu := v.Host["cpu_pct"]; cpu != nil && *cpu > 100 {
			return nil, errInvalid
		}
		prev = v.At
	}
	prev = s.Started
	for _, e := range s.Events {
		if !utc(e.At) || e.At.Before(prev) || e.At.After(s.Generated) || !e.valid() {
			return nil, errInvalid
		}
		prev = e.At
	}
	return &s, nil
}

func (s snapshot) status(now time.Time) string {
	if s.State != "running" {
		return s.State
	}
	if age := now.Sub(s.Generated); age > 45*time.Second || age < -45*time.Second {
		return "stale"
	}
	if len(s.Samples) == 0 {
		return "empty"
	}
	return "live"
}
