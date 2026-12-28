package maintenance

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The JSON is the authoritative audit and includes the full log. Commit it
// last so a failed .log write can never leave a successful JSON on disk.
func (s *Service) persist(r *run) bool {
	if s.config.Mock {
		return true
	}
	if err := s.writeAudit(r); err != nil {
		s.persistenceError = fmt.Sprintf("Audit log write failed: %v. Maintenance cannot be reported as successful.", err)
		return false
	}
	return true
}

func (s *Service) writeAudit(r *run) error {
	if !filepath.IsAbs(s.dir) {
		return errors.New("missing maintenance home")
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	base := filepath.Join(s.dir, r.ID)
	if err = atomicWrite(base+".log", []byte(r.Log)); err != nil {
		return err
	}
	return atomicWrite(base+".json", data)
}

func atomicWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".audit-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func (s *Service) reload() {
	if s.active != nil || s.config.Mock || !filepath.IsAbs(s.dir) {
		return
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.persistenceError = "Cannot read maintenance audits: " + err.Error()
		return
	}
	var runs []*run
	for _, entry := range entries {
		if !entry.Type().IsRegular() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if err != nil {
			continue
		}
		var r run
		if decodeRequired(b, &r, "id", "runType", "trigger", "startedAt", "status", "detail", "log") != nil || !uuid.MatchString(r.ID) || actions[r.Type].title == "" || titles[r.Status] == "" || r.Trigger != manual && r.Trigger != automatic {
			continue
		}
		r.ID = strings.ToUpper(r.ID)
		if r.Status == running {
			r.Status = stopped
			if r.Finished == nil {
				r.Finished = ptr(r.Started)
			}
			r.Log += "\nCC restarted during this run. Remote outcome/service restoration UNCONFIRMED; inspect before retrying.\n"
		}
		runs = append(runs, &r)
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].Started > runs[j].Started })
	s.runs = runs
}

func (s *Service) prune(now time.Time) {
	cutoff := dateOf(now.Add(-24 * time.Hour * time.Duration(s.schedule.Days)))
	keep := s.runs[:0]
	for _, r := range s.runs {
		if r.Finished == nil || *r.Finished >= cutoff {
			keep = append(keep, r)
			continue
		}
		if !s.config.Mock {
			for _, ext := range []string{".log", ".json"} {
				_ = os.Remove(filepath.Join(s.dir, r.ID+ext))
			}
		}
	}
	clear(s.runs[len(keep):])
	s.runs = keep
}
