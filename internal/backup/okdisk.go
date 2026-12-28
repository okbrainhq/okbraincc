package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	davPageTimeout   = 20 * time.Second
	davDetailTimeout = 15 * time.Second
	davAnchorTimeout = 15 * time.Second
)

var remoteSnapshotIDRe = regexp.MustCompile(`^20[0-9]{2}-[0-9]{2}-[0-9]{2}-[0-9]{4}(?:-[0-9]{2}(?:-(?:[0-9]{2}|[0-9a-f]{8}))?)?$`)

// validRemoteSnapshotID matches only timestamp-formatted snapshot IDs produced
// by the backup scripts (YYYY-MM-DD-HHMM[-SS]) or collision-avoided uploads
// (YYYY-MM-DD-HHMM-SS-NN / -<8hex>), never arbitrary 20*.zip user files.
func validRemoteSnapshotID(id string) bool {
	if !validSnapshot(id) || !remoteSnapshotIDRe.MatchString(id) {
		return false
	}
	if _, err := time.ParseInLocation(runLayout, id[:len(runLayout)], time.Local); err != nil {
		return false
	}
	if len(id) >= len(runLayout)+3 {
		sec, err := strconv.Atoi(id[len(runLayout)+1 : len(runLayout)+3])
		if err != nil || sec < 0 || sec > 59 {
			return false
		}
	}
	return true
}

func (s *Service) stagingParent() (string, error) {
	if s.stageBase != "" {
		if err := os.MkdirAll(s.stageBase, 0700); err != nil {
			return "", err
		}
		return s.stageBase, nil
	}
	if s.cfg.StateDir != "" {
		dir := filepath.Join(s.cfg.StateDir, "okdisk-staging")
		if info, err := os.Lstat(dir); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return "", fmt.Errorf("staging root is not a private directory: %s", dir)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
		if err := os.Chmod(dir, 0700); err != nil {
			return "", err
		}
		return dir, nil
	}
	return "", nil
}

func (s *Service) makeStageDir(prefix string) (string, error) {
	parent, err := s.stagingParent()
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(parent, "okbraincc-"+prefix)
	if err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// cleanOrphanStaging removes abandoned staging directories left by a prior
// crash when StateDir is locked exclusively by this backend instance.
func (s *Service) cleanOrphanStaging() {
	if s.cfg.Mock || s.cfg.StateDir == "" {
		return
	}
	dir := filepath.Join(s.cfg.StateDir, "okdisk-staging")
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "okbraincc-") {
			_ = os.RemoveAll(filepath.Join(dir, entry.Name()))
		}
	}
}

func okDiskSnapshotEntries(entries []davEntry) (zipIDs []string, hasZip, hasManifest map[string]bool) {
	hasZip = make(map[string]bool)
	hasManifest = make(map[string]bool)
	for _, e := range entries {
		if e.directory {
			continue
		}
		switch {
		case strings.HasSuffix(e.name, ".zip"):
			id := strings.TrimSuffix(e.name, ".zip")
			if validRemoteSnapshotID(id) {
				hasZip[id] = true
			}
		case strings.HasSuffix(e.name, ".manifest.json"):
			id := strings.TrimSuffix(e.name, ".manifest.json")
			if validRemoteSnapshotID(id) {
				hasManifest[id] = true
			}
		}
	}
	zipIDs = make([]string, 0, len(hasZip))
	for id := range hasZip {
		zipIDs = append(zipIDs, id)
	}
	slices.Sort(zipIDs)
	slices.Reverse(zipIDs)
	return zipIDs, hasZip, hasManifest
}

func (s *Service) loadOkDiskManifest(ctx context.Context, runsURL diskURL, id string) *manifest {
	data, err := s.dav.getBytes(ctx, runsURL.child(id+".manifest.json"), maxManifestBytes)
	if err != nil {
		return nil
	}
	var m manifest
	if json.Unmarshal(data, &m) != nil || m.Components == nil {
		return nil
	}
	return &m
}

func (s *Service) loadOkDiskManifests(ctx context.Context, runsURL diskURL, ids []string, hasManifest map[string]bool) map[string]*manifest {
	result := make(map[string]*manifest)
	var mu sync.Mutex
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, id := range ids {
		if !hasManifest[id] || ctx.Err() != nil {
			continue
		}
		id := id
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			if m := s.loadOkDiskManifest(ctx, runsURL, id); m != nil {
				mu.Lock()
				result[id] = m
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return result
}

func okDiskComponents(def definition, runsURL diskURL, id string, ids []string, manifests map[string]*manifest, succeeded bool) []componentStatus {
	counts := map[string]int{}
	for _, otherID := range ids {
		if m := manifests[otherID]; m != nil {
			for _, part := range m.Components {
				if part.Exists {
					counts[part.ID]++
				}
			}
		}
	}
	selected := map[string]manifestComponent{}
	if m := manifests[id]; m != nil {
		for _, part := range m.Components {
			selected[part.ID] = part
		}
	}
	today := id != "" && strings.HasPrefix(id, time.Now().Format(time.DateOnly))
	defaultPath := runsURL.parent().String()
	var result []componentStatus
	for _, c := range def.components {
		part, ok := selected[c.id]
		cs := componentStatus{ID: c.id, Title: c.title, Required: c.required, Size: "Missing", Path: defaultPath, Count: counts[c.id]}
		if id != "" {
			cs.Path = runsURL.child(id + ".zip").String()
		}
		if part.Exists {
			idCopy := id
			cs.LatestDate = &idCopy
			cs.Current = today && succeeded
		}
		if ok {
			cs.Size = part.Size
		}
		result = append(result, cs)
	}
	return result
}

func (s *Service) latestOkDisk(ctx context.Context, def definition, dest destination) (time.Time, error) {
	if !dest.folder.isValidFolder() {
		return time.Time{}, errors.New("OkDisk folder is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, davAnchorTimeout)
	defer cancel()
	runsURL := dest.runsURL(def)
	entries, err := s.dav.list(ctx, runsURL)
	if errors.Is(err, errDAVNotFound) {
		exists, isDir, statErr := s.dav.statDir(ctx, dest.folder)
		if statErr != nil {
			return time.Time{}, statErr
		}
		if !exists || !isDir {
			return time.Time{}, fmt.Errorf("selected OkDisk folder does not exist: %s", dest.folder.String())
		}
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	ids, _, hasManifest := okDiskSnapshotEntries(entries)
	if len(ids) == 0 {
		return time.Time{}, nil
	}
	id := ids[0]
	completed := runDate(id)
	if hasManifest[id] {
		if m := s.loadOkDiskManifest(ctx, runsURL, id); m != nil {
			if finished := parseTimestamp(m.FinishedAt); !finished.IsZero() {
				completed = finished
			}
		}
	}
	return completed, nil
}

func (s *Service) loadOkDiskPage(ctx context.Context, def definition, dest destination, limit int) page {
	empty := func(errMsg string) page {
		errs := []string{}
		if errMsg != "" {
			errs = []string{errMsg}
		}
		var comps []componentStatus
		rootPath := dest.effectivePath(def)
		for _, c := range def.components {
			comps = append(comps, componentStatus{ID: c.id, Title: c.title, Required: c.required, Size: "Missing", Path: rootPath})
		}
		return page{
			status: systemStatus{exists: false, current: false, components: comps, errors: errs},
			dates:  nil,
		}
	}
	if !dest.folder.isValidFolder() {
		return empty("OkDisk folder is not configured. Select a folder in Backup Settings.")
	}
	ctx, cancel := context.WithTimeout(ctx, davPageTimeout)
	defer cancel()
	runsURL := dest.runsURL(def)
	entries, err := s.dav.list(ctx, runsURL)
	if errors.Is(err, errDAVNotFound) {
		exists, isDir, statErr := s.dav.statDir(ctx, dest.folder)
		if statErr != nil {
			return empty("OkDisk error: " + statErr.Error())
		}
		if !exists || !isDir {
			return empty("Selected OkDisk folder was not found: " + dest.folder.String())
		}
		return empty("")
	}
	if err != nil {
		return empty("OkDisk error: " + err.Error())
	}

	allIDs, _, hasManifest := okDiskSnapshotEntries(entries)
	ids := allIDs[:min(len(allIDs), limit)]
	manifests := s.loadOkDiskManifests(ctx, runsURL, ids, hasManifest)

	var id string
	var snap snapshot
	if len(ids) > 0 {
		id = ids[0]
		snap.completed = runDate(id)
		snap.found = true
		if m := manifests[id]; m != nil {
			snap.manifest = m
			snap.logs = logTails{m.BackupLog, m.Stdout, m.Stderr}
			snap.succeeded = m.Status == success
			if finished := parseTimestamp(m.FinishedAt); !finished.IsZero() {
				snap.completed = finished
			}
		}
	}
	status := systemStatus{
		exists:     true,
		current:    snap.succeeded,
		completion: snap.completed,
		logs:       snap.logs,
		errors:     snap.logs.errors(),
	}
	status.components = okDiskComponents(def, runsURL, id, ids, manifests, snap.succeeded)
	for _, c := range status.components {
		if c.Required && !c.Current {
			status.current = false
		}
	}
	return page{status: status, dates: ids}
}

func (s *Service) loadOkDiskDetails(ctx context.Context, def definition, dest destination, id string) details {
	if !validRemoteSnapshotID(id) {
		return details{"Invalid backup run id: " + id, []componentStatus{}}
	}
	if !dest.folder.isValidFolder() {
		return details{"OkDisk folder is not configured.", []componentStatus{}}
	}
	ctx, cancel := context.WithTimeout(ctx, davDetailTimeout)
	defer cancel()
	runsURL := dest.runsURL(def)
	entries, err := s.dav.list(ctx, runsURL)
	if err != nil {
		return details{"Could not load OkDisk snapshot " + id + ": " + err.Error(), []componentStatus{}}
	}
	allIDs, hasZip, hasManifest := okDiskSnapshotEntries(entries)
	if !hasZip[id] {
		return details{"No backup run found for " + id + ".", []componentStatus{}}
	}
	ids := allIDs[:min(len(allIDs), 30)]
	if !slices.Contains(ids, id) {
		ids = append(ids, id)
	}
	manifests := s.loadOkDiskManifests(ctx, runsURL, ids, hasManifest)
	m := manifests[id]
	var log string
	succeeded := false
	if m != nil {
		succeeded = m.Status == success
		log = (logTails{m.BackupLog, m.Stdout, m.Stderr}).combined()
	}
	if log == "" {
		log = "No logs found for " + id + "."
	}
	return details{log, okDiskComponents(def, runsURL, id, ids, manifests, succeeded)}
}

func (d destination) effectivePath(def definition) string {
	if d.kind != okDisk {
		return def.root
	}
	return d.systemURL(def).String()
}

func chooseUniqueRunID(now time.Time, existing map[string]bool) string {
	base := now.Format(runLayout)
	if !existing[base] {
		return base
	}
	withSec := base + "-" + now.Format("05")
	if !existing[withSec] {
		return withSec
	}
	for i := 1; i <= 99; i++ {
		cand := fmt.Sprintf("%s-%02d", withSec, i)
		if !existing[cand] {
			return cand
		}
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	return withSec + "-" + hex.EncodeToString(b[:])
}

func findStagedBackup(stageRoot, preferredID string) (runID, zipPath, manifestPath string, err error) {
	runsDir := filepath.Join(stageRoot, "runs")
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return "", "", "", fmt.Errorf("staged runs directory unavailable: %w", err)
	}
	var zipIDs []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".zip") {
			continue
		}
		full := filepath.Join(runsDir, name)
		if !regular(full) {
			continue
		}
		id := strings.TrimSuffix(name, ".zip")
		if validRemoteSnapshotID(id) {
			zipIDs = append(zipIDs, id)
		}
	}
	if len(zipIDs) == 0 {
		return "", "", "", errors.New("backup script did not produce a completed ZIP archive")
	}
	if preferredID != "" && slices.Contains(zipIDs, preferredID) {
		runID = preferredID
	} else if len(zipIDs) == 1 {
		runID = zipIDs[0]
	} else {
		return "", "", "", fmt.Errorf("expected one staged ZIP archive, found %d", len(zipIDs))
	}
	if isDir(filepath.Join(runsDir, runID)) {
		return "", "", "", errors.New("backup script kept unarchived run directory (zip verification failed)")
	}
	zipPath = filepath.Join(runsDir, runID+".zip")
	if mp := filepath.Join(runsDir, runID+".manifest.json"); regular(mp) {
		manifestPath = mp
		var m manifest
		data, readErr := os.ReadFile(mp)
		if readErr != nil {
			return "", "", "", fmt.Errorf("reading staged manifest: %w", readErr)
		}
		if json.Unmarshal(data, &m) != nil {
			return "", "", "", errors.New("staged manifest is not valid JSON")
		}
		if m.RunID != "" && m.RunID != runID {
			return "", "", "", fmt.Errorf("staged manifest run_id %q does not match %q", m.RunID, runID)
		}
		if m.Status != "" && m.Status != success {
			return "", "", "", fmt.Errorf("staged manifest status is %q, refusing to upload", m.Status)
		}
	}
	return runID, zipPath, manifestPath, nil
}

func (s *Service) runOkDiskBackup(ctx context.Context, b *system, r *run, def definition, dest destination, host string, retention int) {
	appendLog := func(text string) {
		s.mu.Lock()
		r.append(text)
		s.mu.Unlock()
	}
	finishRun := func(status string, code *int, msg, errSummary, snapID string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if snapID != "" {
			r.snapshotID = snapID
		}
		switch {
		case errSummary != "":
			b.lastError = errSummary
		case status == success:
			b.lastError = ""
		}
		s.finish(b, r, status, code, msg)
	}

	if !validHost(host) {
		appendLog("\nInvalid SSH host.\n")
		finishRun(failed, nil, "Failed to launch script", "Backup failed: Invalid SSH host.", "")
		return
	}
	if dest.kind != okDisk || !dest.folder.isValidFolder() {
		appendLog("\nOkDisk destination folder is not configured.\n")
		finishRun(failed, nil, "OkDisk destination is not configured", "Backup failed: OkDisk destination folder is not configured.", "")
		return
	}

	parentDir, sysDir := def.namespace()
	runsURL := dest.runsURL(def)

	appendLog("Preparing OkDisk destination: " + dest.systemURL(def).String() + "\n")
	if err := s.dav.ensureDir(ctx, dest.folder, parentDir, sysDir, "runs"); err != nil {
		if ctx.Err() != nil {
			finishRun(stopped, nil, "Stopped", "", "")
			return
		}
		appendLog("\nERROR: " + err.Error() + "\n")
		finishRun(failed, nil, "OkDisk destination preparation failed", "Backup failed: "+err.Error(), "")
		return
	}

	existingEntries, err := s.dav.list(ctx, runsURL)
	if err != nil {
		if ctx.Err() != nil {
			finishRun(stopped, nil, "Stopped", "", "")
			return
		}
		appendLog("\nERROR: Could not list OkDisk runs folder: " + err.Error() + "\n")
		finishRun(failed, nil, "OkDisk listing failed", "Backup failed: "+err.Error(), "")
		return
	}
	_, existingZips, existingManifests := okDiskSnapshotEntries(existingEntries)
	existingIDs := make(map[string]bool, len(existingZips)+len(existingManifests))
	for id := range existingZips {
		existingIDs[id] = true
	}
	for id := range existingManifests {
		existingIDs[id] = true
	}
	plannedID := chooseUniqueRunID(time.Now(), existingIDs)

	stageRoot, err := s.makeStageDir(def.id + "-backup-")
	if err != nil {
		appendLog("\nERROR: Could not create temporary staging directory: " + err.Error() + "\n")
		finishRun(failed, nil, "Staging setup failed", "Backup failed: "+err.Error(), "")
		return
	}
	defer os.RemoveAll(stageRoot)

	v := s.commandFor(def, host, stageRoot, retention, plannedID, "", restoreOption{})
	code, err := s.execute(ctx, v, appendLog)
	if ctx.Err() != nil {
		finishRun(stopped, &code, "Stopped", "", "")
		return
	}
	if err != nil {
		appendLog("\n" + err.Error() + "\n")
		finishRun(failed, nil, "Failed to launch script", "Backup failed: "+err.Error(), "")
		return
	}
	if code != 0 {
		finishRun(failed, &code, fmt.Sprintf("Finished with exit code %d", code), fmt.Sprintf("Backup failed: Backup script exited with code %d", code), "")
		return
	}

	stagedID, zipPath, manifestPath, err := findStagedBackup(stageRoot, plannedID)
	if err != nil {
		appendLog("\nERROR: " + err.Error() + "\n")
		finishRun(failed, &code, "Staged backup validation failed", "Backup failed: "+err.Error(), "")
		return
	}
	if err := validateBackupZip(zipPath, stagedID); err != nil {
		appendLog("\nERROR: Staged ZIP archive validation failed: " + err.Error() + "\n")
		finishRun(failed, &code, "Staged backup validation failed", "Backup failed: "+err.Error(), "")
		return
	}

	zipURL := runsURL.child(stagedID + ".zip")
	manifestURL := runsURL.child(stagedID + ".manifest.json")

	// Preflight HEAD avoids streaming a large ZIP when the snapshot already
	// exists; PUT also sends If-None-Match: * for atomic creation. Never issue
	// an unconditional DELETE on failed PUT, timeout, or cancellation because
	// another writer may own the target and OkDisk PUT commits atomically.
	st, headErr := s.dav.head(ctx, zipURL)
	if headErr != nil {
		if ctx.Err() != nil {
			finishRun(stopped, &code, "Stopped", "", "")
			return
		}
		appendLog("\nERROR: Checking OkDisk snapshot collision failed: " + headErr.Error() + "\n")
		finishRun(failed, &code, "OkDisk collision check failed", "Backup failed: "+headErr.Error(), "")
		return
	}
	if st.exists {
		msg := fmt.Sprintf("Snapshot %s already exists on OkDisk; refusing to overwrite", stagedID)
		appendLog("\nERROR: " + msg + "\n")
		finishRun(failed, &code, msg, "Backup failed: "+msg, "")
		return
	}

	appendLog("Uploading " + stagedID + ".zip to " + runsURL.String() + "...\n")
	uploadedBytes, _, err := s.dav.putFile(ctx, zipURL, zipPath, "application/zip", true)
	if err != nil {
		if ctx.Err() != nil {
			finishRun(stopped, &code, "Stopped", "", "")
			return
		}
		appendLog("\nERROR: Uploading ZIP to OkDisk failed: " + err.Error() + "\n")
		finishRun(failed, &code, "OkDisk upload failed", "Backup failed: "+err.Error(), "")
		return
	}
	appendLog(fmt.Sprintf("Verified upload: %s.zip (%d bytes)\n", stagedID, uploadedBytes))

	// Sidecar manifest is optional metadata written by the backup scripts AFTER
	// zipping. If uploading it fails, keep the verified ZIP intact and restorable,
	// skip retention, and surface the warning in logs and recentErrors.
	if manifestPath != "" {
		if _, _, err := s.dav.putFile(ctx, manifestURL, manifestPath, "application/json", true); err != nil {
			if ctx.Err() != nil {
				appendLog("\nWARNING: Verified ZIP " + stagedID + ".zip was kept on OkDisk; stopped before sidecar manifest finished.\n")
				finishRun(stopped, &code, "Stopped after ZIP upload", "", stagedID)
				return
			}
			warn := "Verified backup ZIP uploaded, but sidecar manifest upload failed: " + err.Error()
			appendLog("\nWARNING: " + warn + "\n")
			zero := 0
			finishRun(success, &zero, fmt.Sprintf("Uploaded %s.zip to OkDisk (sidecar manifest failed)", stagedID), warn, stagedID)
			return
		}
		appendLog("Verified upload: " + stagedID + ".manifest.json\n")
	}

	// Scoped remote retention runs ONLY after upload & verification succeeded.
	if err := s.pruneOkDiskRuns(ctx, runsURL, retention, stagedID, appendLog); err != nil {
		appendLog("WARNING: OkDisk retention cleanup encountered an error: " + err.Error() + "\n")
	}

	zero := 0
	finishRun(success, &zero, fmt.Sprintf("Finished and uploaded %s to OkDisk", stagedID), "", stagedID)
}

func (s *Service) pruneOkDiskRuns(ctx context.Context, runsURL diskURL, retention int, keepID string, log func(string)) error {
	if retention < 1 {
		retention = 1
	}
	entries, err := s.dav.list(ctx, runsURL)
	if err != nil {
		return err
	}
	// Count and prune ONLY valid timestamp-style ZIP snapshots. Orphan manifests
	// without a ZIP must never consume retention slots or trigger ZIP deletions.
	zipIDs, _, hasManifest := okDiskSnapshotEntries(entries)

	kept := 0
	var firstErr error
	for _, id := range zipIDs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if id == keepID || kept < retention {
			kept++
			continue
		}
		if err := s.dav.deleteFile(ctx, runsURL.child(id+".zip")); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if hasManifest[id] {
			if err := s.dav.deleteFile(ctx, runsURL.child(id+".manifest.json")); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		log("Removed old OkDisk run: " + id + "\n")
	}
	return firstErr
}

func (s *Service) runOkDiskRestore(ctx context.Context, b *system, r *run, def definition, dest destination, host, date string, opt restoreOption) {
	appendLog := func(text string) {
		s.mu.Lock()
		r.append(text)
		s.mu.Unlock()
	}
	finishRun := func(status string, code *int, msg, errSummary string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if status == failed && errSummary != "" {
			b.lastError = "Restore failed: " + errSummary
		} else if status == success {
			b.lastError = ""
		}
		s.finish(b, r, status, code, msg)
	}

	if !validHost(host) {
		appendLog("\nInvalid SSH host.\n")
		finishRun(failed, nil, "Failed to launch script", "Invalid SSH host.")
		return
	}
	if !validRemoteSnapshotID(date) {
		appendLog("\nInvalid backup run id.\n")
		finishRun(failed, nil, "Invalid backup run id", "Invalid backup run id.")
		return
	}
	if dest.kind != okDisk || !dest.folder.isValidFolder() {
		appendLog("\nOkDisk destination folder is not configured.\n")
		finishRun(failed, nil, "OkDisk destination is not configured", "OkDisk destination folder is not configured.")
		return
	}

	stageRoot, err := s.makeStageDir(def.id + "-restore-")
	if err != nil {
		appendLog("\nERROR: Could not create temporary restore directory: " + err.Error() + "\n")
		finishRun(failed, nil, "Restore staging failed", err.Error())
		return
	}
	defer os.RemoveAll(stageRoot)

	zipURL := dest.runsURL(def).child(date + ".zip")
	downloadPath := filepath.Join(stageRoot, "download.zip")
	appendLog("Downloading " + zipURL.String() + "...\n")
	downloadedBytes, err := s.dav.downloadFile(ctx, zipURL, downloadPath, maxArchiveBytes)
	if err != nil {
		if ctx.Err() != nil {
			finishRun(stopped, nil, "Stopped", "")
			return
		}
		appendLog("\nERROR: Downloading snapshot from OkDisk failed: " + err.Error() + "\n")
		finishRun(failed, nil, "OkDisk download failed", err.Error())
		return
	}
	appendLog(fmt.Sprintf("Downloaded %s.zip (%d bytes). Validating and extracting...\n", date, downloadedBytes))

	if _, err := extractBackupZip(ctx, downloadPath, filepath.Join(stageRoot, "runs"), date); err != nil {
		if ctx.Err() != nil {
			finishRun(stopped, nil, "Stopped", "")
			return
		}
		appendLog("\nERROR: Snapshot validation/extraction failed: " + err.Error() + "\n")
		finishRun(failed, nil, "Snapshot archive validation failed", err.Error())
		return
	}
	_ = os.Remove(downloadPath)

	v := s.commandFor(def, host, stageRoot, 0, "", date, opt)
	code, err := s.execute(ctx, v, appendLog)
	if ctx.Err() != nil {
		finishRun(stopped, &code, "Stopped", "")
		return
	}
	if err != nil {
		appendLog("\n" + err.Error() + "\n")
		finishRun(failed, nil, "Failed to launch script", err.Error())
		return
	}
	status := success
	errSummary := ""
	if code != 0 {
		status = failed
		errSummary = fmt.Sprintf("Restore script exited with code %d", code)
	}
	finishRun(status, &code, fmt.Sprintf("Finished with exit code %d", code), errSummary)
}
