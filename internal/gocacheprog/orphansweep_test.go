package gocacheprog

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var sweepNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// sweepHas reports whether the orphan body ab/abcd-d is still in dir.
func sweepHas(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, "ab", "abcd-d"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func TestSweepOrphansKeepsFirstSightingThenDeletes(t *testing.T) {
	t.Parallel()
	dir := orphanStore(t, map[string]int64{"ab/abcd-d": 4})
	must(t, sweepOrphans(dir, "", Index{}, sweepNow, os.ReadDir))
	kept := sweepHas(t, dir)
	must(t, sweepOrphans(dir, "", Index{}, sweepNow.Add(time.Hour), os.ReadDir))
	if !kept || sweepHas(t, dir) {
		t.Errorf("orphan kept after first call = %v, after later call = %v; want true then false", kept, sweepHas(t, dir))
	}
}

func TestSweepOrphansKeptBesideOlderLiveJournal(t *testing.T) {
	t.Parallel()
	dir := orphanStore(t, map[string]int64{"ab/abcd-d": 4})
	live, err := OpenJournal(dir, func() time.Time { return sweepNow }) // starts before minute 1
	must(t, err)
	t.Cleanup(func() { _ = live.Close() })
	must(t, sweepOrphans(dir, "", Index{}, sweepNow.Add(time.Minute), os.ReadDir))
	must(t, sweepOrphans(dir, "", Index{}, sweepNow.Add(time.Hour), os.ReadDir))
	if !sweepHas(t, dir) {
		t.Error("orphan deleted while a live journal started before its first sighting")
	}
}

func TestSweepOrphansReturnsFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		listRel string                         // a directory whose listing fails, relative to the store
		setup   func(t *testing.T, dir string) // the store state the row needs
		now     time.Time                      // zero makes the orphans.jsonl write refuse the first sighting
		wantErr error                          // the error to wrap; nil when any error will do
	}{
		{name: "store listing fails", listRel: ".", now: sweepNow, wantErr: errOrphanList},
		{name: "shard listing fails", listRel: "ab", now: sweepNow, wantErr: errOrphanList},
		{name: "journal unreadable", now: sweepNow, setup: func(t *testing.T, dir string) { writeDiskFile(t, filepath.Join(dir, "journal"), nil) }},
		{name: "orphans.jsonl unreadable", now: sweepNow, setup: func(t *testing.T, dir string) { must(t, os.Mkdir(filepath.Join(dir, "orphans.jsonl"), 0o755)) }},
		{name: "eviction rename blocked", now: sweepNow.Add(time.Hour), setup: func(t *testing.T, dir string) {
			must(t, WriteFirstSeen(filepath.Join(dir, "orphans.jsonl"), map[string]time.Time{"abcd": sweepNow}))
			must(t, os.Mkdir(filepath.Join(dir, "ab", "abcd-d.evicting"), 0o755))
		}},
		{name: "orphans.jsonl write fails", now: time.Time{}},
	}
	for _, c := range cases {
		dir := orphanStore(t, map[string]int64{"ab/abcd-d": 4})
		if c.setup != nil {
			c.setup(t, dir)
		}
		err := sweepOrphans(dir, "", Index{}, c.now, orphanReadDir(dir, c.listRel, "", nil))
		if err == nil || (c.wantErr != nil && !errors.Is(err, c.wantErr)) || !sweepHas(t, dir) {
			t.Errorf("%s: sweepOrphans = %v, want an error wrapping %v and the orphan kept", c.name, err, c.wantErr)
		}
	}
}
