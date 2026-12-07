package beads

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/townconfig"
)

// SlingContextRecord is one open sling context and the store it came from.
type SlingContextRecord struct {
	Issue    *Issue
	WorkDir  string
	BeadsDir string
}

// SlingContextSearchDirs returns the directories that can hold sling
// contexts: the town root plus every registered rig's directory that has a
// .beads directory, and its mayor/rig when that holds a store (see
// mayorRigHasStore).
//
// The rigs come from the town's registry, read through townconfig.Load: the
// same load the bd gateway's BuildWorkspaceDocument makes, so the scan holds
// exactly the rigs the gateway workspace does. A folder that merely has a
// .beads is not searched: a stale leftover or a route target is not a rig, and
// reading one fails the scan where the gateway has no workspace for it. The
// load is the town's whole config kernel, so a root that is not a town, or
// whose kernel files do not load, is returned as an error too; the scan never
// falls back to the folders on disk, and a registry it cannot read is never
// treated as an empty rig list.
func SlingContextSearchDirs(townRoot string) ([]string, error) {
	town, err := townconfig.Load(townRoot)
	if err != nil {
		return nil, fmt.Errorf("discovering scheduler beads search dirs: %w", err)
	}
	dirs := []string{townRoot}
	seen := map[string]bool{townRoot: true}
	for _, rig := range town.RigNames() {
		// The registry's name reaches the filesystem, so it must be one path
		// element: a name that escapes the town, or one with a separator in
		// it, would search a directory the registry does not name.
		if !filepath.IsLocal(rig) || filepath.Base(rig) != rig {
			return nil, fmt.Errorf("discovering scheduler beads search dirs: rig %q in the town registry is not one path element", rig)
		}
		rigDir := filepath.Join(townRoot, rig)
		beadsDir := filepath.Join(rigDir, ".beads")
		if _, err := os.Stat(beadsDir); err == nil && !seen[rigDir] {
			dirs = append(dirs, rigDir)
			seen[rigDir] = true
		}
		mayorRigDir := filepath.Join(rigDir, "mayor", "rig")
		if mayorRigHasStore(mayorRigDir) && !seen[mayorRigDir] {
			dirs = append(dirs, mayorRigDir)
			seen[mayorRigDir] = true
		}
	}
	return dirs, nil
}

// mayorRigHasStore reports whether a mayor/rig's .beads holds a metadata.json
// or a redirect. A stat that fails for any reason but not-exist counts as
// present, so the read fails loudly instead of dropping the store.
func mayorRigHasStore(mayorRigDir string) bool {
	for _, name := range []string{"metadata.json", "redirect"} {
		if _, err := os.Stat(filepath.Join(mayorRigDir, ".beads", name)); !os.IsNotExist(err) {
			return true
		}
	}
	return false
}

// ListOpenSlingContextRecords returns every open sling context across the
// town's stores. Sling contexts are created in the target rig's beads dir
// (GH#3468), so it scans the town plus every registered rig. It does not
// filter by readiness or circuit breaker.
//
// Each database is read once: two search dirs can resolve to one database
// (a rig's top-level .beads redirecting to mayor/rig/.beads, or the reverse),
// and the first such dir in SlingContextSearchDirs order is the one queried.
// Its records carry that dir as WorkDir, and they are still deduplicated by
// store and context ID.
func ListOpenSlingContextRecords(townRoot string) ([]SlingContextRecord, error) {
	return listOpenSlingContextRecords(townRoot, nil)
}

// ListOpenSlingContextRecordsPartial returns the open sling contexts of the
// town's stores that answered, plus one error per store that did not, naming
// its beads directory.
//
// Unlike ListOpenSlingContextRecords, a store that fails does not hide the
// records of the stores that answered. A town or registry that cannot be
// loaded is a single error and no records.
func ListOpenSlingContextRecordsPartial(townRoot string) ([]SlingContextRecord, []error) {
	return listOpenSlingContextRecordsPartial(townRoot, nil)
}

// listOpenSlingContextRecordsPartial is ListOpenSlingContextRecordsPartial
// reading each database once through open (nil is bd at the first search
// directory that resolves to it).
func listOpenSlingContextRecordsPartial(townRoot string, open func(dir string) Client) ([]SlingContextRecord, []error) {
	dirs, err := SlingContextSearchDirs(townRoot)
	if err != nil {
		return nil, []error{err}
	}
	var records []SlingContextRecord
	var errs []error
	seen := make(map[string]bool)
	queried := make(map[string]bool)
	for _, dir := range dirs {
		beadsDir := ResolveBeadsDir(dir)
		if queried[beadsDir] {
			continue
		}
		queried[beadsDir] = true
		var store Client
		if open != nil {
			store = open(dir)
		} else {
			store = NewWithBeadsDir(dir, beadsDir)
		}
		contexts, err := store.List(openSlingContexts)
		if err != nil {
			errs = append(errs, fmt.Errorf("listing sling contexts in %s: %w", beadsDir, err))
			continue
		}
		for _, ctx := range contexts {
			key := beadsDir + "\x00" + ctx.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			records = append(records, SlingContextRecord{Issue: ctx, WorkDir: dir, BeadsDir: beadsDir})
		}
	}
	return records, errs
}

// listOpenSlingContextRecords is ListOpenSlingContextRecords reading each
// database once through open (nil is bd at the first search directory that
// resolves to it). It fails closed, so a partial list never reads as "only
// these are scheduled".
func listOpenSlingContextRecords(townRoot string, open func(dir string) Client) ([]SlingContextRecord, error) {
	records, errs := listOpenSlingContextRecordsPartial(townRoot, open)
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return records, nil
}

// AreScheduled reports which of beadIDs have an open sling context under
// townRoot. It fails closed: when the contexts cannot be listed, every ID is
// reported scheduled, so no caller dispatches on a guess.
func AreScheduled(townRoot string, beadIDs []string) map[string]bool {
	return AreScheduledIn(townRoot, beadIDs, nil)
}

// AreScheduledIn is AreScheduled reading each store through open; nil runs
// bd, exactly AreScheduled.
func AreScheduledIn(townRoot string, beadIDs []string, open func(dir string) Client) map[string]bool {
	result := make(map[string]bool)
	if len(beadIDs) == 0 {
		return result
	}

	contexts, err := listOpenSlingContextRecords(townRoot, open)
	if err != nil {
		for _, id := range beadIDs {
			result[id] = true
		}
		return result
	}

	// Cleanup owns stale-state closure; idempotency must not use a different
	// definition of scheduled.
	scheduledWorkBeads := make(map[string]bool)
	for _, rec := range contexts {
		if fields := ParseSlingContextFields(rec.Issue.Description); fields != nil {
			scheduledWorkBeads[fields.WorkBeadID] = true
		}
	}
	for _, id := range beadIDs {
		if scheduledWorkBeads[id] {
			result[id] = true
		}
	}
	return result
}
