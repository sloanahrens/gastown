// Package landings reads a rig's append-only landings file: one JSON object
// per landing, written by the D2 landing worker after the
// target's tip is read back.
//
// This package also reads the rig's backoff snapshot, the landing worker's
// record of the landings that are failing and waiting for a retry
// (backoff.go).
//
// This package only reads. The writer owns the file's permissions and the
// record's meaning; Record mirrors the writer's JSON keys, and a test pins
// them to a line the writer produces.
package landings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/land"
)

// InWindow reports whether at lies in the half-open window (after, upTo]: after
// after and not after upTo. A record exactly at after is outside the window and
// one exactly at upTo is inside.
func InWindow(at, after, upTo time.Time) bool {
	return at.After(after) && !at.After(upTo)
}

// Record is one landing as the landing worker serializes land.LandingRecord.
type Record struct {
	Bead         string    `json:"bead"`
	Rig          string    `json:"rig"`
	Branch       string    `json:"branch"`
	Head         string    `json:"head"`
	Target       string    `json:"target"`
	Base         string    `json:"base"`
	LandedCommit string    `json:"landed_commit"`
	PatchID      string    `json:"patch_id"`
	GateResult   string    `json:"gate_result"`
	OMVerdict    string    `json:"om_verdict"`
	OMScore      float64   `json:"om_score"`
	Route        string    `json:"route"`
	LandedAt     time.Time `json:"landed_at"`
	// Agent is the agent the landing's polecat seat ran on, written from its
	// agent bead; a crew landing has no seat and leaves it empty.
	Agent string `json:"agent,omitempty"`
	// Priority is the landed bead's priority, as the landing worker read it
	// from the bead when it landed; a record written before the field existed
	// leaves it nil.
	Priority *int `json:"priority,omitempty"`
	// SPEstimate is the landed bead's sp: estimate, as the landing worker read
	// it from the bead when it landed; a record written before the field
	// existed, or a bead with no estimate, leaves it nil.
	SPEstimate *int `json:"sp_estimate,omitempty"`
	// PolecatSecs, PolecatAttempts and the two bound flags are the time the
	// bead's polecat seats spent hooked on it, as the landing worker read them
	// from the spans log; a crew landing, and a record written before the
	// fields existed, leaves them at zero. PolecatUpperBound marks
	// a time read from the bead's dispatch because the seat wrote no start.
	PolecatSecs       float64               `json:"polecat_secs,omitempty"`
	PolecatAttempts   []land.PolecatAttempt `json:"polecat_attempts,omitempty"`
	PolecatLowerBound bool                  `json:"polecat_lower_bound,omitempty"`
	PolecatUpperBound bool                  `json:"polecat_upper_bound,omitempty"`
	// AddedLines and FilesChanged are the landed change's added lines, tests
	// included, and its changed files, written by the landing worker from the
	// landed diff's numstat. A record written before the fields
	// existed, or for a landing whose diff could not be read, reads zero.
	AddedLines   int `json:"added_lines,omitempty"`
	FilesChanged int `json:"files_changed,omitempty"`
	// OMRounds is the review rounds the landed bead took; zero means no count.
	OMRounds int `json:"om_rounds,omitempty"`
}

// Path is <town>/.runtime/landings/<rig>.jsonl, the file the landing worker
// appends to. A rig name that could leave the directory is refused.
func Path(townRoot, rig string) (string, error) {
	// <rig>.jsonl must not collide with the om review log's file.
	if rig == "" || strings.ContainsAny(rig, `/\`) || rig == "." || rig == ".." || rig+".jsonl" == land.ReviewsFileName {
		return "", fmt.Errorf("invalid rig name %q for a landings file", rig)
	}
	return filepath.Join(constants.TownRuntimePath(townRoot), "landings", rig+".jsonl"), nil
}

// Reader tails one landings file by byte offset. Each ReadNew returns the
// complete lines appended since the previous call; a trailing line with no
// newline yet is left for the next call. A file that shrank or was replaced
// is read again from the start. The zero offset reads the whole file.
type Reader struct {
	Path string

	offset int64
	info   os.FileInfo
}

// ReadNew returns the records appended since the last call, and the text of
// any line that is not a record (reported, skipped, never fatal). A missing
// file has no landings yet and is not an error.
func (r *Reader) ReadNew() (recs []Record, bad []string, err error) {
	f, err := os.Open(r.Path)
	if errors.Is(err, os.ErrNotExist) {
		r.offset, r.info = 0, nil
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("opening landings file: %w", err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("checking landings file: %w", err)
	}
	if r.info != nil && (!os.SameFile(r.info, info) || info.Size() < r.offset) {
		r.offset = 0
	}
	r.info = info
	if info.Size() == r.offset {
		return nil, nil, nil
	}
	if _, err := f.Seek(r.offset, io.SeekStart); err != nil {
		return nil, nil, fmt.Errorf("seeking landings file: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, info.Size()-r.offset))
	if err != nil {
		return nil, nil, fmt.Errorf("reading landings file: %w", err)
	}
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		return nil, nil, nil
	}
	r.offset += int64(end + 1)
	for _, line := range bytes.Split(data[:end], []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil {
			bad = append(bad, string(line))
			continue
		}
		recs = append(recs, rec)
	}
	return recs, bad, nil
}
