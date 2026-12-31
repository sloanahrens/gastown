package presubmit

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// StableTimes sets every tracked file and directory's modification time from its git object id, so a
// fresh checkout of unchanged content keeps the times Go's test cache keys on.
//
// The root and each directory take the time of their tree id, and each regular file that of its blob
// id: time.Unix(946684800+n%400000000, 0), where n is the first 8 hex digits of the id. Symlinks and
// submodules are skipped. A path that cannot be set is counted and the rest are still set; a git
// failure sets nothing.
func StableTimes(run Runner, set func(path string, t time.Time) error) error {
	tree, err := run([]string{"rev-parse", "HEAD^{tree}"})
	if err != nil {
		return fmt.Errorf("stabletimes: git rev-parse HEAD^{tree}: %w", err)
	}
	root, err := stableTime(strings.TrimSpace(string(tree)), "HEAD^{tree}")
	if err != nil {
		return err
	}
	out, err := run([]string{"ls-tree", "-r", "-t", "-z", "HEAD"})
	if err != nil {
		return fmt.Errorf("stabletimes: git ls-tree HEAD: %w", err)
	}
	entries, err := stableEntries(out)
	if err != nil {
		return err
	}
	entries = append([]stableEntry{{path: ".", at: root}}, entries...)
	var failed int
	var firstPath string
	var firstErr error
	for _, e := range entries {
		if err := set(e.path, e.at); err != nil {
			if failed == 0 {
				firstPath, firstErr = e.path, err
			}
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("stabletimes: could not set %d path(s); first %s: %w", failed, firstPath, firstErr)
	}
	return nil
}

type stableEntry struct {
	path string
	at   time.Time
}

// stableEntries parses git ls-tree -r -t -z output into the paths whose times are set.
func stableEntries(out []byte) ([]stableEntry, error) {
	var entries []stableEntry
	for _, rec := range strings.Split(string(out), "\x00") {
		if rec == "" {
			continue
		}
		meta, path, ok := strings.Cut(rec, "\t")
		if !ok {
			return nil, fmt.Errorf("stabletimes: ls-tree entry has no tab")
		}
		f := strings.Fields(meta)
		if len(f) != 3 {
			return nil, fmt.Errorf("stabletimes: ls-tree entry has %d fields, want mode, type and id", len(f))
		}
		switch f[0] + " " + f[1] {
		case "120000 blob", "160000 commit":
			continue
		case "040000 tree", "100644 blob", "100755 blob":
		default:
			return nil, fmt.Errorf("stabletimes: unexpected ls-tree mode and type %q %q for %s", f[0], f[1], path)
		}
		at, err := stableTime(f[2], path)
		if err != nil {
			return nil, err
		}
		entries = append(entries, stableEntry{path: path, at: at})
	}
	return entries, nil
}

// stableTime is the time derived from the first 8 hex digits of an object id.
func stableTime(id, what string) (time.Time, error) {
	if len(id) < 8 {
		return time.Time{}, fmt.Errorf("stabletimes: object id for %s is %q, shorter than 8 hex digits", what, id)
	}
	n, err := strconv.ParseUint(id[:8], 16, 32)
	if err != nil {
		return time.Time{}, fmt.Errorf("stabletimes: object id for %s starts with %q, not 8 hex digits", what, id[:8])
	}
	return time.Unix(946684800+int64(n%400000000), 0), nil //nolint:gosec // G115: a 32-bit value modulo 400000000 fits in int64
}
