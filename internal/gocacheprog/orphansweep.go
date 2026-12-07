package gocacheprog

import (
	"io/fs"
	"path/filepath"
	"time"
)

// sweepOrphans deletes the orphan bodies in dir that decideOrphans allows at now and records the rest's
// first sightings in orphans.jsonl. Deletion goes through applyEviction, which restores a body put during it.
func sweepOrphans(dir, ownJournal string, idx Index, now time.Time, readDir func(string) ([]fs.DirEntry, error)) error {
	records, protectFrom, _, err := readJournals(dir, ownJournal)
	if err != nil {
		return err
	}
	orphans, err := orphanBodies(dir, idx, records, readDir)
	if err != nil {
		return err
	}
	firstSeen, err := ReadFirstSeen(filepath.Join(dir, "orphans.jsonl"))
	if err != nil {
		return err
	}
	var ids []string
	for _, o := range orphans {
		ids = append(ids, o.ID)
	}
	del, keep := decideOrphans(ids, firstSeen, protectFrom, now)
	first := make(map[Record]bool, len(records))
	for _, r := range records {
		first[utcRecord(r)] = true
	}
	var outputs [][]byte
	for _, id := range del {
		outputs = append(outputs, []byte(id))
	}
	if _, _, err := applyEviction(dir, nil, outputs, gainedSince(dir, ownJournal, first, idx)); err != nil {
		return err
	}
	return WriteFirstSeen(filepath.Join(dir, "orphans.jsonl"), keep)
}
