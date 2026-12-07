package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// maintenanceFirstSeenFileName is the first-seen record, beside the maintenance state.
const maintenanceFirstSeenFileName = "first_seen.json"

// firstSeenSeams returns the record's read and write for this daemon's town
// root. Without one it keeps no record: both return an error, never a path
// relative to the working directory.
func (d *Daemon) firstSeenSeams() (func() ([]byte, error), func(map[string]time.Time) error) {
	if d.config == nil || d.config.TownRoot == "" {
		err := errors.New("no town root to keep the first-seen record in")
		return func() ([]byte, error) { return nil, err },
			func(map[string]time.Time) error { return err }
	}
	path := filepath.Join(filepath.Dir(maintenanceGCStatePath(d.config.TownRoot)), maintenanceFirstSeenFileName)
	return func() ([]byte, error) { return os.ReadFile(path) },
		func(seen map[string]time.Time) error { return atomicfile.EnsureDirAndWriteJSON(path, seen) }
}

// parseFirstSeen reads each database's first sight from the record. JSON that
// does not decode to an object is not a record the daemon writes, so an error.
func parseFirstSeen(data []byte) (map[string]time.Time, error) {
	var seen map[string]time.Time
	if err := json.Unmarshal(data, &seen); err != nil {
		return nil, fmt.Errorf("parse the first-seen record: %w", err)
	}
	if seen == nil {
		return nil, errors.New("parse the first-seen record: not an object")
	}
	return seen, nil
}

// observeFirstSeen dates each database not yet in the record at now and writes
// the record when it changed. A missing record is the first run, so every
// database is written with the zero time ("has always existed"). A record that
// cannot be read or parsed is left alone and nil is passed on, so the duties
// judge strictly; a failed write is logged and the computed map used. The read
// and write are injected through dutyInputs; without them the duties judge
// strictly too.
func observeFirstSeen(now time.Time, in dutyInputs, databases []string) map[string]time.Time {
	if in.readFirstSeen == nil || in.writeFirstSeen == nil {
		return nil
	}
	data, err := in.readFirstSeen()
	known := err == nil
	if errors.Is(err, fs.ErrNotExist) {
		err, known = nil, false
	}
	var prior map[string]time.Time
	if known {
		prior, err = parseFirstSeen(data)
	}
	if err != nil {
		in.log("reconciler: first-seen record: %v", err)
		return nil
	}
	seen := reconcile.UpdateFirstSeen(prior, known, databases, now)
	if known && maps.Equal(seen, prior) {
		return seen
	}
	if err := in.writeFirstSeen(seen); err != nil {
		in.log("reconciler: first-seen record: cannot write: %v", err)
	}
	return seen
}
