package backup

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Foundation's default JSONEncoder writes fractional seconds since 2001,
// not Unix seconds or an ISO date. Keep the Swift files readable both ways.
const referenceEpoch = 978307200
const recoveryNote = "\nRestore was still marked running when the app loaded this saved session.\n"

type swiftDate struct{ time.Time }

func (d swiftDate) MarshalJSON() ([]byte, error) {
	return json.Marshal(float64(d.Unix()-referenceEpoch) + float64(d.Nanosecond())/1e9)
}

func (d *swiftDate) UnmarshalJSON(data []byte) error {
	seconds, err := strconv.ParseFloat(string(data), 64)
	if err != nil {
		return err
	}
	whole, fraction := math.Modf(seconds)
	d.Time = time.Unix(int64(whole)+referenceEpoch, int64(math.Round(fraction*1e9)))
	return nil
}

func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".restore-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// As in the native app, restore history is best effort; an unwritable history
// directory must not discard the live log or abort a running restore.
func (d definition) saveRestore(r run) {
	if r.Operation != restore {
		return
	}
	dir := filepath.Join(d.root, "restore-runs")
	if err := os.MkdirAll(dir, 0700); err != nil || !isDir(dir) {
		return
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return
	}
	base := filepath.Join(dir, r.ID)
	if writeAtomic(base+".json", data) == nil {
		_ = writeAtomic(base+".log", []byte(r.Log))
	}
}

func (d definition) recentRestores(limit int) []*run {
	dir := filepath.Join(d.root, "restore-runs")
	if !isDir(dir) {
		return nil
	}
	entries, _ := os.ReadDir(dir)
	var runs []*run
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		var r run
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil || json.Unmarshal(data, &r) != nil || !validUUID.MatchString(r.ID) || r.Operation != restore || r.SystemID != d.id || r.StartedAt.IsZero() || statusTitles[r.Status] == "" || (r.Trigger != manual && r.Trigger != automatic) {
			continue
		}
		r.ID = strings.ToUpper(r.ID)
		if r.Status == running {
			r.Status = stopped
			if r.FinishedAt == nil {
				r.FinishedAt = &r.StartedAt
			}
			r.Log += recoveryNote
		}
		runs = append(runs, &r)
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].StartedAt.After(runs[j].StartedAt.Time) })
	return runs[:min(len(runs), limit)]
}

func (b *system) mergeHistory(loaded []*run, dates []string) {
	// Snapshots replace transient succeeded backups. Keep failed/stopped runs
	// so their failure status and logs remain inspectable even if a same-minute
	// file exists remotely. A concurrent page load may have read an older copy
	// of a running restore, so prefer the live record.
	_ = dates
	current := make(map[string]*run)
	var merged []*run
	failedKept := 0
	const maxRetainedFailed = 30
	for _, r := range b.runs {
		keepFailed := r.Operation == backup && r.Status != success && failedKept < maxRetainedFailed
		if r.Operation == restore || r.Status == running || keepFailed {
			if keepFailed && r.Status != running {
				failedKept++
			}
			current[r.ID] = r
			merged = append(merged, r)
		}
	}
	for _, r := range loaded {
		if old := current[r.ID]; old != nil {
			if old.Status != running && len(old.Log) < len(r.Log) && !strings.HasSuffix(r.Log, recoveryNote) {
				*old = *r
			}
			continue
		}
		merged = append(merged, r)
		current[r.ID] = r
	}
	b.runs = merged
}
