package land

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/constants"
)

// The review-ahead store keeps the verdict of a review made before its landing
// asks for one, so the landing can reuse that verdict when nothing it depends
// on has changed (gt-ofzu2e). It keeps the verdict only: om's raw replies go to
// the verdict store (verdictstore.go), which a reader asking "why" needs.

// aheadRecordVersion is the v every record carries, so a reader can tell the
// layout it was written in.
const aheadRecordVersion = 1

// The outcomes a stored review may carry. Put refuses any other spelling, so a
// reader switching on these two never meets a record it cannot trust.
const (
	aheadOutcomeVerdict  = "verdict"
	aheadOutcomeConflict = "conflict"
)

// AheadRecord is one review made ahead of a landing, as the store keeps it.
type AheadRecord struct {
	V int `json:"v"`
	// Bead and Rig name the work the review judged; Put stamps Rig from the store.
	Bead string `json:"bead"`
	Rig  string `json:"rig"`
	// Head is the commit reviewed. Put keeps one record per bead, so a reader
	// compares Head with the head in front of it and never assumes a match.
	Head         string `json:"head"`
	PatchID      string `json:"patch_id"`
	OMVersion    string `json:"om_version"`
	OMConfigHash string `json:"om_config_hash"`
	InputDigest  string `json:"input_digest"`
	Base         string `json:"base"`
	// StartedAt and ReviewedAt bracket the review; ReviewSecs is their span.
	StartedAt  time.Time `json:"started_at"`
	ReviewedAt time.Time `json:"reviewed_at"`
	ReviewSecs float64   `json:"review_secs"`
	// Outcome is "verdict" or "conflict"; Source is "pool" or "inline".
	Outcome string  `json:"outcome"`
	Source  string  `json:"source"`
	Verdict Verdict `json:"verdict"`
	// Rescored says a borderline rejection was re-scored. The rescore detail is
	// not stored: a reader needs only whether the verdict was re-scored.
	Rescored bool `json:"rescored"`
}

// AheadStore keeps one review-ahead record per bead under
// <town>/.runtime/landings/review-ahead/<rig>/<bead>.json.
type AheadStore struct {
	// TownRoot is the town the records belong to; the store lives in its runtime tree.
	TownRoot string
	// Rig is the rig whose landings the store keeps, and the rig every record carries.
	Rig string
	// Now is the store's clock; nil means time.Now. Nothing in this file reads
	// it yet: the reuse age check in a later bead does.
	Now func() time.Time

	// writeFile is the test seam for the write Put makes; nil means atomicfile.WriteFile.
	writeFile func(path string, data []byte, perm os.FileMode) error
	// readFile is the test seam for the reads Put and Get make; nil means
	// os.ReadFile.
	readFile func(path string) ([]byte, error)
	// removeFile is the test seam for the remove Delete makes; nil means
	// os.Remove.
	removeFile func(path string) error
	// betweenReadAndWrite is the test seam Put calls once, under the lock, between
	// its read and its write; nil means nothing.
	betweenReadAndWrite func()
}

// TownAheadStore is the review-ahead store for one rig's landings.
func TownAheadStore(townRoot, rig string) *AheadStore {
	return &AheadStore{TownRoot: townRoot, Rig: rig}
}

// aheadStoreLocks holds one lock per record path, under aheadStoreMu. Put's
// read-compare-write and Delete hold their bead's lock, so an older Put cannot
// overwrite a newer record and a Delete is not undone by a Put (gt-guahwz).
// Package-level, since Put takes a store copy; it orders writers in this process
// only (a second process writing the same file is not ordered by it). The map
// holds one small mutex per bead the process has stored and is never pruned: its
// size is bounded by the number of beads, which the landing worker closes out.
var aheadStoreMu sync.Mutex
var aheadStoreLocks = map[string]*sync.Mutex{}

// aheadStoreLock returns the lock for one record path.
func aheadStoreLock(path string) *sync.Mutex {
	aheadStoreMu.Lock()
	defer aheadStoreMu.Unlock()
	if aheadStoreLocks[path] == nil {
		aheadStoreLocks[path] = &sync.Mutex{}
	}
	return aheadStoreLocks[path]
}

// Put stores rec as its bead's record unless the record already stored began
// its review later: a slow review of an old head finishes after a new head's
// review, and only the start can tell them apart. A stored file that does not
// decode is replaced. A failed write is returned as an error; the atomic write
// (atomicfile.WriteFile) is what leaves no partial file behind.
func (s AheadStore) Put(rec AheadRecord) error {
	if err := rec.refuseToStore(); err != nil {
		return err
	}
	path, err := s.path(rec.Bead)
	if err != nil {
		return err
	}
	// The store's tree is checked before the record is read, so a landings dir
	// that is not private is refused as that, not as a record that will not read.
	if err := ensureLandingsDir(filepath.Dir(path)); err != nil {
		return err
	}
	// The comparison and the write share one lock hold (gt-guahwz).
	lock := aheadStoreLock(path)
	lock.Lock()
	defer lock.Unlock()
	stored, err := s.recordAt(path)
	if err != nil {
		return err
	}
	if s.betweenReadAndWrite != nil {
		s.betweenReadAndWrite()
	}
	if stored != nil && stored.StartedAt.After(rec.StartedAt) {
		return nil
	}
	rec.V, rec.Rig = aheadRecordVersion, s.Rig
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encoding review-ahead record: %w", err)
	}
	write := s.writeFile
	if write == nil {
		write = atomicfile.WriteFile
	}
	if err := write(path, data, 0o600); err != nil {
		return fmt.Errorf("writing review-ahead record: %w", err)
	}
	return nil
}

// Get returns the record the store keeps for bead. A bead with no record is
// (zero, false, nil), so a caller with nothing to reuse runs its own review. A
// file the store could not have written, or one that names another bead, is an
// error and no record: a read that cannot be trusted must run a fresh review
// rather than read as a miss.
func (s AheadStore) Get(bead string) (AheadRecord, bool, error) {
	path, err := s.path(bead)
	if err != nil {
		return AheadRecord{}, false, err
	}
	read := s.readFile
	if read == nil {
		read = os.ReadFile
	}
	data, err := read(path)
	// Absence is the checked answer "nothing to reuse", and it is read before
	// the failure branch so it is not mistaken for a read that failed.
	if errors.Is(err, os.ErrNotExist) {
		return AheadRecord{}, false, nil
	}
	if err != nil {
		return AheadRecord{}, false, fmt.Errorf("reading review-ahead record: %w", err)
	}
	var rec AheadRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return AheadRecord{}, false, fmt.Errorf("decoding review-ahead record for %q: %w", bead, err)
	}
	if rec.V != aheadRecordVersion {
		return AheadRecord{}, false, fmt.Errorf("review-ahead store: record for %q has version %d, want %d", bead, rec.V, aheadRecordVersion)
	}
	if rec.Bead != bead {
		return AheadRecord{}, false, fmt.Errorf("review-ahead store: record for %q names bead %q", bead, rec.Bead)
	}
	// The refusals Put applies are the store's own answer to whether it would
	// have written this record, so the reader refuses exactly what Put refuses:
	// a head that is not a sha, or an outcome and verdict om never reached.
	if err := rec.refuseToStore(); err != nil {
		return AheadRecord{}, false, fmt.Errorf("review-ahead store: unusable record for %q: %w", bead, err)
	}
	return rec, true, nil
}

// Hint answers, without running a review, whether bead has a stored review and
// whether that review refuses the work. head is the head the record judged, ""
// when there is no record. rejecting is true for a conflict, a request_changes,
// or an approval whose findings block the landing: the three stored answers that
// refuse the work. A record Get cannot trust is an error, never a miss.
//
// rejecting judges the head the record names and is not a decision on its own:
// the caller compares head with the head it is about to land, so a rejection
// stored at an older head never rejects a newer one.
func (s AheadStore) Hint(bead string) (head string, rejecting bool, err error) {
	rec, ok, err := s.Get(bead)
	if err != nil {
		return "", false, err
	}
	if !ok {
		return "", false, nil
	}
	return rec.Head, rec.rejecting(), nil
}

// Delete removes the record the store keeps for bead. Nothing stored is not a
// failure: Delete answers "leave nothing stored", and a miss already does. A path
// that is not a regular file is refused and left alone: the store writes only
// files here, so anything else is state Delete must not remove.
func (s AheadStore) Delete(bead string) error {
	path, err := s.path(bead)
	if err != nil {
		return err
	}
	// Delete takes its bead's Put lock, so a remove that ran between a Put's read
	// and its write cannot be undone by that Put writing the record back (gt-guahwz).
	lock := aheadStoreLock(path)
	lock.Lock()
	defer lock.Unlock()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking review-ahead record for %q: %w", bead, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("review-ahead store: refusing to delete %q: path is %s, not a regular file", bead, info.Mode().Type())
	}
	remove := s.removeFile
	if remove == nil {
		remove = os.Remove
	}
	// A record that vanished since the check is already gone, the outcome wanted.
	if err := remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("deleting review-ahead record for %q: %w", bead, err)
	}
	return nil
}

// Prune deletes the record of every bead in this rig's store that keep does not
// name, and answers how many records it deleted. A missing store directory is
// nothing to prune. A failed delete does not stop the others: the errors are
// joined. Anything in the directory that is not a record the store wrote is left
// alone: another name, a directory, a symlink.
func (s AheadStore) Prune(keep map[string]bool) (removed int, err error) {
	dir, err := s.storeDir()
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("reading review-ahead store directory: %w", err)
	}
	var errs []error
	for _, entry := range entries {
		bead, ok := aheadRecordBead(entry)
		if !ok || keep[bead] {
			continue
		}
		if delErr := s.Delete(bead); delErr != nil {
			errs = append(errs, delErr)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// aheadRecordBead answers the bead whose record entry names, when entry is a
// regular file named <bead>.json. ok is false for anything else the directory
// holds: another name, a directory, a symlink.
func aheadRecordBead(entry os.DirEntry) (string, bool) {
	stem, isJSON := strings.CutSuffix(entry.Name(), ".json")
	if !isJSON || !validComponent(stem) || !entry.Type().IsRegular() {
		return "", false
	}
	return stem, true
}

// rejecting reports whether rec's review refuses the head it judged: a
// conflict, a request_changes, or an approval its findings block.
func (rec AheadRecord) rejecting() bool {
	if rec.Outcome == aheadOutcomeConflict || rec.Verdict.Verdict == VerdictRequestChanges {
		return true
	}
	return findingsRejection(rec.Verdict) != nil
}

// recordAt returns the record stored at path. A nil record with a nil error
// means there is no record to keep: no file, a path that is not a regular
// file, or a file that does not decode as a record. A regular file that cannot
// be read is an error: it may be the newer record Put exists to keep, so Put
// must not write over it.
func (s AheadStore) recordAt(path string) (*AheadRecord, error) {
	read := s.readFile
	if read == nil {
		read = os.ReadFile
	}
	data, err := read(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		// Only this store writes a record to that path, and it writes a file.
		if info, statErr := os.Stat(path); statErr == nil && !info.Mode().IsRegular() {
			return nil, nil
		}
		return nil, fmt.Errorf("reading review-ahead record: %w", err)
	}
	var rec AheadRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, nil
	}
	return &rec, nil
}

// refuseToStore reports whether the store may keep rec: nil when it may, and
// the error naming why not otherwise.
func (rec AheadRecord) refuseToStore() error {
	if !validComponent(rec.Bead) {
		return fmt.Errorf("review-ahead store: refusing bead %q: not one path component", rec.Bead)
	}
	if !isHexSHA(rec.Head) {
		return fmt.Errorf("review-ahead store: refusing head %q: not a lowercase hex sha", rec.Head)
	}
	// Only a verdict om itself reached may be reused. A skip, an error, a
	// waiver, an empty or unknown outcome, or a case-variant name is refused
	// rather than kept by default, so a later reader cannot reuse a review
	// that never decided the work.
	switch rec.Outcome {
	case aheadOutcomeVerdict:
		if rec.Verdict.Verdict == VerdictApprove || rec.Verdict.Verdict == VerdictRequestChanges {
			return nil
		}
	case aheadOutcomeConflict:
		if rec.Verdict.Verdict == "" {
			return nil
		}
	}
	return fmt.Errorf("review-ahead store: refusing outcome %q with verdict %q", rec.Outcome, rec.Verdict.Verdict)
}

// path is the bead's record file. The rig and the bead each stand for one path
// component, so an id that climbs out of the store is refused, not written elsewhere.
func (s AheadStore) path(bead string) (string, error) {
	dir, err := s.storeDir()
	if err != nil {
		return "", err
	}
	if !validComponent(bead) {
		return "", fmt.Errorf("review-ahead store: invalid bead %q", bead)
	}
	return filepath.Join(dir, bead+".json"), nil
}

// storeDir is the directory holding this rig's records.
func (s AheadStore) storeDir() (string, error) {
	if s.TownRoot == "" {
		return "", errors.New("review-ahead store: no town root configured")
	}
	if !validComponent(s.Rig) {
		return "", fmt.Errorf("review-ahead store: invalid rig %q", s.Rig)
	}
	return filepath.Join(constants.TownRuntimePath(s.TownRoot), "landings", "review-ahead", s.Rig), nil
}
