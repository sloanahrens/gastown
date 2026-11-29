package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// touchNewestCommitArchive sets the newest dolt-log-*.csv.gz file directly in
// dir to the access and modification time at, so a run that appended no file
// still dates itself. A dir that cannot be listed, a candidate that cannot be
// stat'd or stamped, and a dir with no candidate are errors, so a run that
// cannot record itself never reads as one that did.
func touchNewestCommitArchive(dir string, at time.Time, chtimes func(string, time.Time, time.Time) error) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("listing the history archive %s: %w", dir, err)
	}
	newest := ""
	var newestAt time.Time
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "dolt-log-") || !strings.HasSuffix(name, ".csv.gz") {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("reading the history archive file %s: %w", path, err)
		}
		if newest == "" || info.ModTime().After(newestAt) {
			newest, newestAt = path, info.ModTime()
		}
	}
	if newest == "" {
		return fmt.Errorf("the history archive %s holds no dolt-log file to date a run by", dir)
	}
	if err := chtimes(newest, at, at); err != nil {
		return fmt.Errorf("recording the archive run on %s: %w", newest, err)
	}
	return nil
}
