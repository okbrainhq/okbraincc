package backup

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func integer(value any) (int, bool) {
	n, ok := value.(float64)
	return int(n), ok && float64(int(n)) == n
}

func object(r *http.Request) map[string]any {
	body := map[string]any{}
	if r.Body == nil {
		return body
	}
	data, err := io.ReadAll(r.Body)
	if err != nil || (len(data) > 0 && json.Unmarshal(data, &body) != nil) {
		return nil
	}
	return body
}

func apiError(code int, message string) (int, map[string]any) {
	return code, map[string]any{"error": message}
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	status, result := s.handle(r)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(result)
}

func (s *Service) handle(r *http.Request) (int, map[string]any) {
	path, ok := strings.CutPrefix(r.URL.Path, "/api/backups/")
	parts := strings.FieldsFunc(path, func(c rune) bool { return c == '/' })
	if !ok || len(parts) != 2 || s.systems[parts[0]] == nil {
		return apiError(404, "Unknown backup system or endpoint.")
	}
	b, action := s.systems[parts[0]], parts[1]
	if r.Method == http.MethodGet && action == "item" {
		return s.item(b, r)
	}
	if r.Method != http.MethodPost {
		return apiError(405, "Method not allowed.")
	}
	if action == "browse" {
		return s.browse(r)
	}
	var body map[string]any
	if action == "restore" || action == "settings" {
		body = object(r)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return apiError(503, "Backup service is closed.")
	}
	var id string
	switch action {
	case "refresh":
		s.refresh(b)
	case "stop":
		s.stopRun(b)
	case "run":
		id = s.launch(b, manual, "", restoreOption{})
	case "restore":
		date, _ := body["date"].(string)
		optionID, ok := body["optionId"].(string)
		if date == "" || !ok || body["confirmed"] != true {
			return apiError(400, "Restore requires date, optionId, and confirmed: true.")
		}
		var opt restoreOption
		for _, choice := range b.options {
			if choice.ID == optionID {
				opt = choice
				break
			}
		}
		if opt.ID == "" {
			return apiError(400, fmt.Sprintf("Unknown restore option: %s.", optionID))
		}
		if !validSnapshot(date) {
			return apiError(400, "Invalid backup run id: "+date)
		}
		id = s.launch(b, manual, date, opt)
	case "settings":
		if body == nil {
			return apiError(400, "Invalid JSON body.")
		}
		if code, msg := s.updateSettings(b, body); code != 0 {
			return apiError(code, msg)
		}
	default:
		return apiError(405, "Method not allowed.")
	}
	result := map[string]any{"ok": true, "backup": b.state()}
	if id != "" {
		result["runId"], result["itemId"] = id, "run-"+id
	}
	return 200, result
}

func (s *Service) item(b *system, r *http.Request) (int, map[string]any) {
	q := r.URL.Query()
	id, date := q.Get("itemId"), q.Get("date")
	snapDate, snapshot := strings.CutPrefix(id, "snapshot-")
	uuid, isRun := strings.CutPrefix(id, "run-")
	if snapshot {
		date = snapDate
	} else if !isRun || !validUUID.MatchString(uuid) {
		return apiError(400, "Invalid backup item identifier.")
	}
	s.mu.Lock()
	if snapshot || date != "" {
		done := s.loadDetails(b, date)
		if snapshot && done != nil {
			wait := 375 * time.Millisecond
			if b.dest.kind == okDisk {
				wait = 1500 * time.Millisecond
			}
			s.mu.Unlock()
			select {
			case <-done:
			case <-s.ctx.Done():
			case <-r.Context().Done():
			case <-time.After(wait):
			}
			s.mu.Lock()
		}
	}
	defer s.mu.Unlock()
	detail, ok := b.cache[date]
	if !ok && len(b.dates) > 0 && date == b.dates[0] && b.status != nil {
		detail.components = b.status.components
	}
	if detail.components == nil {
		detail.components = []componentStatus{}
	}
	log := ""
	if snapshot {
		log = detail.log
		if !ok {
			log = "Loading logs for " + date + "..."
		}
		for _, run := range b.runs {
			if run.Operation == backup && run.runSnapshotID() == date {
				log = run.Log
				break
			}
		}
	} else {
		if b.status != nil {
			log = b.status.logs.combined()
		}
		for _, run := range b.runs {
			if strings.EqualFold(uuid, run.ID) {
				log = run.Log
				if log == "" {
					log = run.Detail + "\n" + statusTitles[run.Status]
				}
				break
			}
		}
	}
	return 200, map[string]any{"date": date, "itemId": id, "log": log, "components": detail.components}
}
