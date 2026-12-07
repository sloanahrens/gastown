package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// unreadSeatSubmission is a seat whose submission an applied-outbox record
// counts two or more consecutive failed reads of: rig, polecat, bead, error text.
type unreadSeatSubmission struct {
	Rig, Polecat, Bead, Error string
}

// unreadSeatSubmissions returns the seats whose applied-outbox record counts two
// or more consecutive failed reads of their submission. A missing store is an
// empty list. A directory or record that cannot be read is an error, never
// skipped, and no seats are returned with it.
func unreadSeatSubmissions(townRoot string) ([]unreadSeatSubmission, error) {
	dir := appliedSeatOutboxDir(townRoot)
	rigs, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var unread []unreadSeatSubmission
	for _, rig := range rigs {
		rigPath := filepath.Join(dir, rig.Name())
		entries, err := os.ReadDir(rigPath)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name, isRecord := strings.CutSuffix(entry.Name(), ".json")
			if !isRecord {
				continue // an atomic write's temp file
			}
			rec, ok, err := readAppliedSeatOutbox(townRoot, rig.Name(), name)
			if err != nil {
				return nil, err
			}
			if ok && rec.ReadFails >= 2 {
				unread = append(unread, unreadSeatSubmission{rig.Name(), name, rec.Bead, rec.ReadError})
			}
		}
	}
	return unread, nil
}
