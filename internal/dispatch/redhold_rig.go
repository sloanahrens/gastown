package dispatch

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"
)

// RigRedHold returns the reason the red hold file holds dispatch for rig: ""
// for an empty town root or rig, a missing file, or no reason naming rig, and
// redHoldUnreadable's wording for a record it cannot trust (gt-kk2n8r).
func RigRedHold(townRoot, rig string) string {
	if townRoot == "" || rig == "" {
		return ""
	}
	path := RedHoldPath(townRoot)
	// ReadRedHold maps a missing file to an empty record, so absence is settled here.
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	rec, err := ReadRedHold(townRoot)
	if err != nil {
		return redHoldUnreadable(err)
	}
	if len(rec.Reasons) == 0 {
		return redHoldUnreadable(fmt.Errorf("%s names no reasons", path))
	}
	var kinds []string
	var oldest time.Time
	for _, reason := range rec.Reasons {
		if reason.Rig != rig {
			continue
		}
		kinds = append(kinds, reason.Kind)
		if oldest.IsZero() || reason.Since.Before(oldest) {
			oldest = reason.Since
		}
	}
	if len(kinds) == 0 {
		return ""
	}
	return fmt.Sprintf("red hold (%s): %s since %s (%s)",
		rig, strings.Join(kinds, ", "), oldest.UTC().Format(time.RFC3339), path)
}
