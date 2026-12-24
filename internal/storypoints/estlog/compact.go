package estlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Compact rewrites the log of townRoot without records that a later line names
// and whose time is before cutoff; every other line stays as it was, in order.
func Compact(townRoot string, cutoff time.Time) error {
	return compactLog(osLogFS{}, townRoot, cutoff, os.Rename)
}
func compactLog(fsys logFS, townRoot string, cutoff time.Time, rename func(string, string) error) error {
	path := Path(townRoot)
	if path == "" {
		return ErrNoTownRoot
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	unlock, err := fsys.Lock(path + ".lock")
	if err != nil {
		return fmt.Errorf("storypoints/estlog: locking %s: %w", path, err)
	}
	defer unlock()
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the path is under the town root
	if err != nil {
		return fmt.Errorf("storypoints/estlog: reading %s: %w", path, err)
	}
	lines := bytes.SplitAfter(raw, []byte("\n"))
	last := map[string]int{}
	for i, line := range lines {
		var r *Record
		if json.Unmarshal(bytes.TrimSpace(line), &r) == nil && r != nil && r.BeadID != "" {
			last[r.BeadID] = i
		}
	}
	var kept bytes.Buffer
	for i, line := range lines {
		var r *Record
		if json.Unmarshal(bytes.TrimSpace(line), &r) == nil && r != nil && r.BeadID != "" && last[r.BeadID] > i && r.Time.Before(cutoff) {
			continue
		}
		kept.Write(line)
	}
	tmp := filepath.Join(filepath.Dir(path), ".estimates.jsonl.tmp")
	if err := os.WriteFile(tmp, kept.Bytes(), 0o644); err != nil {
		return fmt.Errorf("storypoints/estlog: writing the temp file for %s: %w", path, err)
	}
	if err := rename(tmp, path); err != nil {
		return errors.Join(fmt.Errorf("storypoints/estlog: replacing %s: %w", path, err), os.Remove(tmp))
	}
	return nil
}
