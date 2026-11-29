package daemon

// The alert clock remembers when an attention item was last raised: one small
// file per item under a directory the caller names, so a "once per window"
// rule survives the daemon's rolls (the landing backpressure alert was raised
// four times in a day under a once-per-24-hours rule, gt-nhmh0w).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// alertClock persists when each named attention item was last raised. dir
// names the directory holding the entries; the zero value is not usable.
type alertClock struct {
	dir string
}

// entry returns the file that holds key. A key that could name a file outside
// dir, or no file at all, is refused before anything is touched, so a bad key
// can neither read nor write beside the clock. A colon is a legal file name and
// is kept as it is, so the squash clocks' existing entries stay readable.
func (c alertClock) entry(key string) (string, error) {
	if key == "" || key == "." || key == ".." || strings.ContainsAny(key, `/\`) {
		return "", fmt.Errorf("refusing alert clock key %q: a key must be a non-empty name with no path separator and not . or ..", key)
	}
	return filepath.Join(c.dir, key), nil
}

// last returns when key was last raised. A missing file, an unreadable file, a
// file that does not hold one RFC3339 line, or a refused key reads as never
// raised. The read has no error return because every caller only asks whether
// the alert window that started at the raise has passed: a forgotten raise
// costs one extra alert, while an error that suppressed the raise would hide
// the condition the clock exists to report.
func (c alertClock) last(key string) (time.Time, bool) {
	path, err := c.entry(key)
	if err != nil {
		return time.Time{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSuffix(string(data), "\n"))
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}

// stamp records at as when key was last raised. The directory is created at
// 0700 on first use and the entry is replaced atomically at 0600, so a reader
// never sees a partial line and a crash cannot leave a half-written instant.
func (c alertClock) stamp(key string, at time.Time) error {
	path, err := c.entry(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return fmt.Errorf("creating the alert clock directory: %w", err)
	}
	line := at.UTC().Format(time.RFC3339) + "\n"
	if err := atomicfile.WriteFile(path, []byte(line), 0o600); err != nil {
		return fmt.Errorf("writing the alert clock entry for %q: %w", key, err)
	}
	return nil
}

// due reports whether key should be raised at now: it is due when it was never
// raised or was last raised every or more before now. A due item is stamped
// with now; a raise inside the window leaves the stamp alone. A stamp that
// cannot be written still reports due, with the write error, so the caller
// raises the item and logs the failure rather than suppressing the alert.
func (c alertClock) due(key string, now time.Time, every time.Duration) (bool, error) {
	if at, ok := c.last(key); ok && now.Sub(at) < every {
		return false, nil
	}
	return true, c.stamp(key, now)
}
