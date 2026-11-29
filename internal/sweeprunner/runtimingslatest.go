package sweeprunner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/tiersweep"
)

// LatestRunTimings returns the newest run of rig under root that recorded a timing line:
// the one whose non-empty timings file was modified last, a tie going to the bytewise last id.
func LatestRunTimings(root, rig string) (run string, data []byte, err error) {
	return latestRunTimings(root, rig, os.Lstat)
}

// latestRunTimings is LatestRunTimings with the stat a test can make fail.
func latestRunTimings(root, rig string, lstat func(string) (fs.FileInfo, error)) (string, []byte, error) {
	if !nameSegment(rig) {
		return "", nil, fmt.Errorf("sweeprunner: latest run timings: rig %q is not one path segment", rig)
	}
	rigDir := filepath.Join(root, rig)
	entries, err := os.ReadDir(rigDir)
	if err != nil {
		return "", nil, fmt.Errorf("sweeprunner: latest run timings %s: %w", rigDir, err)
	}
	var best string
	var bestMod time.Time
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			continue
		}
		runDir := filepath.Join(rigDir, entry.Name())
		if !entry.IsDir() {
			return "", nil, fmt.Errorf("sweeprunner: latest run timings %s: not a directory; refusing to read it", runDir)
		}
		mod, recorded, err := timingsModTime(filepath.Join(runDir, LogsDirName), lstat)
		if err != nil {
			return "", nil, err
		}
		if recorded && (best == "" || mod.After(bestMod) || mod.Equal(bestMod) && entry.Name() > best) {
			best, bestMod = entry.Name(), mod
		}
	}
	if best == "" {
		return "", nil, fmt.Errorf("sweeprunner: latest run timings %s: no run recorded timings", rigDir)
	}
	data, err := ReadRunTimings(root, rig, best)
	if err != nil {
		return "", nil, err
	}
	return best, data, nil
}

// timingsModTime returns when the timings file in logs was last modified, and whether it holds bytes.
// A missing logs directory or file records nothing; any other kind of entry is an error.
func timingsModTime(logs string, lstat func(string) (fs.FileInfo, error)) (time.Time, bool, error) {
	info, err := lstat(logs)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("sweeprunner: latest run timings %s: %w", logs, err)
	}
	if !info.IsDir() {
		return time.Time{}, false, fmt.Errorf("sweeprunner: latest run timings %s: not a directory; refusing to read it", logs)
	}
	file := filepath.Join(logs, tiersweep.TimingsName)
	info, err = lstat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("sweeprunner: latest run timings %s: %w", file, err)
	}
	if !info.Mode().IsRegular() {
		return time.Time{}, false, fmt.Errorf("sweeprunner: latest run timings %s: not a regular file; refusing to read it", file)
	}
	return info.ModTime(), info.Size() > 0, nil
}
