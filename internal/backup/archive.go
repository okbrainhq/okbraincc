package backup

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	maxZipEntries           = 250000
	maxZipUncompressedBytes = 128 << 30
)

func safeZipEntryParts(name, expectedRunID string) ([]string, bool) {
	if !validSnapshot(expectedRunID) || name == "" || !utf8.ValidString(name) {
		return nil, false
	}
	if strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\\x00") {
		return nil, false
	}
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" {
		return nil, false
	}
	parts := strings.Split(trimmed, "/")
	if parts[0] != expectedRunID {
		return nil, false
	}
	for _, part := range parts {
		if !safeSegment(part) {
			return nil, false
		}
	}
	return parts, true
}

func validateZipEntryMode(f *zip.File) error {
	mode := f.Mode()
	if mode&os.ModeSymlink != 0 {
		return fmt.Errorf("archive contains disallowed symlink: %s", f.Name)
	}
	if mode&(os.ModeDevice|os.ModeNamedPipe|os.ModeSocket|os.ModeCharDevice|os.ModeIrregular) != 0 {
		return fmt.Errorf("archive contains disallowed special file: %s", f.Name)
	}
	if f.FileInfo().IsDir() {
		if !strings.HasSuffix(f.Name, "/") && f.UncompressedSize64 != 0 {
			return fmt.Errorf("archive contains invalid directory entry: %s", f.Name)
		}
		return nil
	}
	if strings.HasSuffix(f.Name, "/") {
		return fmt.Errorf("archive entry has trailing slash without directory mode: %s", f.Name)
	}
	if mode.Type() != 0 {
		return fmt.Errorf("archive contains non-regular entry: %s", f.Name)
	}
	return nil
}

// validateBackupZip inspects a snapshot archive before upload or extraction.
// The backup scripts write the manifest sidecar AFTER zipping $RUN_ID/, so
// archives are validated for safe $RUN_ID/data/... structure without requiring
// manifest.json inside the zip.
func validateBackupZip(zipPath, expectedRunID string) error {
	if !validSnapshot(expectedRunID) {
		return fmt.Errorf("invalid backup run id: %s", expectedRunID)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("invalid zip archive: %w", err)
	}
	defer zr.Close()
	if len(zr.File) == 0 {
		return errors.New("zip archive is empty")
	}
	if len(zr.File) > maxZipEntries {
		return fmt.Errorf("zip archive has too many entries (%d)", len(zr.File))
	}
	var total uint64
	hasData := false
	seenFiles := make(map[string]bool, len(zr.File))
	for _, f := range zr.File {
		parts, ok := safeZipEntryParts(f.Name, expectedRunID)
		if !ok {
			return fmt.Errorf("archive entry escapes run root %s: %q", expectedRunID, f.Name)
		}
		if err := validateZipEntryMode(f); err != nil {
			return err
		}
		key := strings.Join(parts, "/")
		if !f.FileInfo().IsDir() {
			if seenFiles[key] {
				return fmt.Errorf("archive contains duplicate file entry: %s", key)
			}
			seenFiles[key] = true
		}
		if len(parts) >= 2 && parts[1] == "data" {
			hasData = true
		}
		if f.UncompressedSize64 > maxZipUncompressedBytes || total > maxZipUncompressedBytes-f.UncompressedSize64 {
			return errors.New("zip archive exceeds maximum allowed uncompressed size")
		}
		total += f.UncompressedSize64
	}
	if !hasData {
		return fmt.Errorf("zip archive does not contain %s/data", expectedRunID)
	}
	return nil
}

// ensureNoSymlinkParents verifies every path component from base down to target
// does not traverse an existing symlink.
func ensureNoSymlinkParents(base, rel string) error {
	cur := base
	for _, seg := range strings.Split(rel, string(os.PathSeparator)) {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("disallowed symlink in extraction path: %s", cur)
		}
	}
	return nil
}

// extractBackupZip validates and safely extracts a downloaded snapshot archive
// into destRunsDir/<expectedRunID> so existing restore scripts consume the
// verified directory directly without invoking unzip on untrusted input.
func extractBackupZip(ctx context.Context, zipPath, destRunsDir, expectedRunID string) (string, error) {
	if err := validateBackupZip(zipPath, expectedRunID); err != nil {
		return "", err
	}
	if err := os.MkdirAll(destRunsDir, 0700); err != nil {
		return "", err
	}
	absRuns, err := filepath.Abs(destRunsDir)
	if err != nil {
		return "", err
	}
	runDir := filepath.Join(absRuns, expectedRunID)
	if _, err := os.Lstat(runDir); !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("extraction target already exists: %s", runDir)
	}
	if err := os.Mkdir(runDir, 0700); err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(runDir)
		}
	}()

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", err
	}
	defer zr.Close()

	var extracted uint64
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		parts, valid := safeZipEntryParts(f.Name, expectedRunID)
		if !valid {
			return "", fmt.Errorf("archive entry escapes run root %s: %q", expectedRunID, f.Name)
		}
		if err := validateZipEntryMode(f); err != nil {
			return "", err
		}
		rel := filepath.Join(parts...)
		target := filepath.Join(absRuns, rel)
		checkRel, err := filepath.Rel(absRuns, target)
		if err != nil || checkRel == ".." || strings.HasPrefix(checkRel, ".."+string(os.PathSeparator)) || (checkRel != expectedRunID && !strings.HasPrefix(checkRel, expectedRunID+string(os.PathSeparator))) {
			return "", fmt.Errorf("archive target escapes destination: %q", f.Name)
		}
		if err := ensureNoSymlinkParents(absRuns, checkRel); err != nil {
			return "", err
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0700); err != nil {
				return "", err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return "", err
		}
		if err := ensureNoSymlinkParents(absRuns, checkRel); err != nil {
			return "", err
		}
		perm := (f.Mode().Perm() & 0755) | 0600
		if err := extractZipFile(ctx, f, target, perm, &extracted); err != nil {
			return "", err
		}
	}
	if !isDir(filepath.Join(runDir, "data")) {
		return "", fmt.Errorf("extracted archive is missing %s/data", expectedRunID)
	}
	ok = true
	return runDir, nil
}

func extractZipFile(ctx context.Context, f *zip.File, target string, perm os.FileMode, total *uint64) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer out.Close()

	remaining := uint64(maxZipUncompressedBytes) - *total
	limit := f.UncompressedSize64
	if limit > remaining {
		limit = remaining
	}
	var buf [32 * 1024]byte
	var written uint64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := rc.Read(buf[:])
		if n > 0 {
			if uint64(n) > limit-written {
				return fmt.Errorf("archive entry %s exceeded declared/allowed uncompressed size", f.Name)
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			written += uint64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if written != f.UncompressedSize64 {
		return fmt.Errorf("archive entry %s size mismatch: extracted %d, declared %d", f.Name, written, f.UncompressedSize64)
	}
	*total += written
	return out.Close()
}
