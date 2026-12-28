package maintenance

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const prefix = "/api/db-maintenance/"

type object = map[string]any

func nullable(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func byteCount(n int64) string {
	if n == 0 {
		return "Zero KB"
	}
	if n == 1 {
		return "1 byte"
	}
	if n < 1000 {
		return fmt.Sprintf("%d bytes", n)
	}
	units := [...]string{"bytes", "KB", "MB", "GB", "TB", "PB", "EB"}
	value := float64(n)
	i := 0
	for value >= 1000 && i < len(units)-1 {
		value /= 1000
		i++
	}
	p := math.Pow10(min(i-1, 2))
	return strconv.FormatFloat(math.RoundToEven(value*p)/p, 'f', -1, 64) + " " + units[i]
}

func encodeReport(r *report) object {
	v := object{
		"outcome": r.Outcome, "history": r.History, "restorationFailed": r.RestorationFailed,
		"partial": r.Partial, "error": r.Error, "databaseCheck": r.DatabaseCheck, "compaction": r.Compaction,
	}
	if r.HistoryCounts != nil {
		total := 0
		for _, h := range r.HistoryCounts {
			total += h.Deleted
		}
		v["historyDeletedTotal"] = total
	}
	if i := r.Images; i != nil {
		protected := 0
		for _, n := range i.Reasons {
			protected += n
		}
		v["images"] = object{
			"examined": i.Examined, "deleted": i.Deleted, "deletedBytes": i.DeletedBytes,
			"deletedBytesFormatted": byteCount(i.DeletedBytes), "protectedCount": protected,
			"errors": i.Errors, "sweepComplete": i.SweepComplete,
			"needsAnotherPass": i.Errors > 0 || !i.SweepComplete || i.UnconfirmedBatch != nil && *i.UnconfirmedBatch,
		}
	}
	return v
}

func encodeRun(r *run, includeLog bool, now time.Time) object {
	started := r.Started.time()
	end := now
	var finished any
	if r.Finished != nil {
		end = r.Finished.time()
		finished = end.UTC().Format(time.RFC3339)
	}
	source := "Manual"
	if r.Trigger == automatic {
		source = "Automatic"
	}
	v := object{
		"id": r.ID, "runType": r.Type, "runTypeTitle": actions[r.Type].title, "trigger": r.Trigger, "triggerTitle": source,
		"startedAt": started.UTC().Format(time.RFC3339), "startedAtDisplay": started.Local().Format("Jan 2, 2006 at 3:04 PM"), "finishedAt": finished,
		"durationSeconds": max(0, int(end.Sub(started)/time.Second)), "status": r.Status, "statusTitle": titles[r.Status], "isRunning": r.Status == running,
		"exitCode": r.ExitCode, "detail": r.Detail, "configuration": nil, "report": nil,
	}
	if c := r.Config; c != nil {
		v["configuration"] = object{"remoteHost": c.Host, "retentionDays": c.Days}
	}
	if r.Report != nil {
		v["report"] = encodeReport(r.Report)
	}
	if includeLog {
		v["log"] = r.Log
	}
	return v
}

func (s *Service) snapshot(selected string) object {
	now := s.now()
	var active string
	var kind any
	stopping := false
	if op := s.active; op != nil {
		active = op.r.ID
		kind = op.r.Type
		stopping = op.stopping
	}
	if !uuid.MatchString(selected) {
		selected = active
		if selected == "" && len(s.runs) > 0 {
			selected = s.runs[0].ID
		}
	}
	runs := make([]object, 0, len(s.runs))
	for _, r := range s.runs {
		runs = append(runs, encodeRun(r, r.Status == running || strings.EqualFold(r.ID, selected), now))
	}
	return object{
		"remoteHost": s.host, "nextRunCountdown": s.countdown(now), "isRunning": s.active != nil, "isStopping": stopping,
		"activeRunId": nullable(active), "activeRunType": kind, "persistenceError": nullable(s.persistenceError),
		"schedule": s.schedule,
		"safety":   object{"database": s.safety.Database, "uploadsDirectory": s.safety.Uploads, "writerServices": s.safety.Writers, "deleteImages": s.safety.DeleteImages},
		"runs":     runs,
	}
}

// State returns the dbMaintenance portion of /api/state, including the selected log.
func (s *Service) State(q url.Values) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return object{"dbMaintenance": s.snapshot(q.Get("dbRunId"))}
}

func (s *Service) applySettings(body object) error {
	host, v, enabled, days := s.host, s.safety, s.schedule.Enabled, s.schedule.Days
	if x, ok := body["remoteHost"].(string); ok {
		host = x
	}
	if x, ok := body["database"].(string); ok {
		v.Database = x
	}
	if x, ok := body["uploadsDirectory"].(string); ok {
		v.Uploads = x
	}
	if x, ok := body["writerServices"].(string); ok {
		v.Writers = x
	}
	if x, ok := body["isEnabled"].(bool); ok {
		enabled = x
	}
	if x, ok := body["retentionDays"].(float64); ok && x == math.Trunc(x) {
		days = int(min(max(x, 1), 365))
	}
	return s.updateSettings(host, v, enabled, days)
}

func parseObject(r *http.Request) object {
	v := object{}
	if r.Body == nil {
		return v
	}
	data, err := io.ReadAll(r.Body)
	if err != nil || len(data) > 0 && json.Unmarshal(data, &v) != nil {
		return nil
	}
	return v
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body object
	if r.Method == http.MethodPost && (r.URL.Path == prefix+"vacuum" || r.URL.Path == prefix+"settings") {
		body = parseObject(r)
	}
	code, v := s.handle(r.Method, r.URL.Path, body)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Service) handle(method, path string, body object) (int, object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if method == http.MethodGet && strings.HasPrefix(path, prefix+"runs/") {
		id := strings.TrimPrefix(path, prefix+"runs/")
		if uuid.MatchString(id) {
			for _, r := range s.runs {
				if strings.EqualFold(r.ID, id) {
					return 200, encodeRun(r, true, s.now())
				}
			}
		}
		return 404, object{"error": "Maintenance run not found."}
	}
	if method != http.MethodPost {
		return 404, object{"error": "API route not found."}
	}
	if s.closed {
		return 503, object{"error": "Maintenance is shutting down."}
	}
	var id string
	response := object{"ok": true}
	switch path {
	case prefix + "refresh":
		s.reload()
	case prefix + "cleanup":
		id = s.start(apply, manual, false)
		response["runId"] = nullable(id)
	case prefix + "vacuum":
		if confirmed, _ := body["confirmed"].(bool); !confirmed {
			return 400, object{"error": "Vacuum requires explicit confirmation ({ confirmed: true })."}
		}
		id = s.start(vacuum, manual, true)
		response["runId"] = nullable(id)
	case prefix + "stop":
		s.stop()
	case prefix + "settings":
		if body == nil {
			return 400, object{"error": "Invalid JSON body."}
		}
		if err := s.applySettings(body); err != nil {
			return 400, object{"error": err.Error()}
		}
	default:
		return 404, object{"error": "API route not found."}
	}
	response["dbMaintenance"] = s.snapshot(id)
	return 200, response
}
