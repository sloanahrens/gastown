package cmd

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// overseerBacklog counts the ready beads waiting for a polecat seat. The board
// is the ready board itself, not a dry-run tick report: a held tick returns
// before it reads candidates, so a report would read zero while the hold stalls
// the town. A board with read errors is an error and never a count, so an
// unread board cannot pass for an empty one. A candidate a live sandbox record
// holds is left out, since the dispatcher skips it; a records read error is
// returned, never a count. A candidate whose rig landed within overseerSlingDue
// is not backlog, held or not, and a candidate a landing queue holds is not
// backlog while its rig landed within townhealth.LandingWaitBudget.
func overseerBacklog(board func() specBoardRead, records func() ([]session.SandboxRecord, error)) (int, error) {
	read := board()
	if len(read.Errors) > 0 {
		return 0, fmt.Errorf("reading the ready board: %s", strings.Join(read.Errors, "; "))
	}
	held, err := records()
	if err != nil {
		return 0, fmt.Errorf("reading the sandbox records: %w", err)
	}
	return countUnheldCandidates(read.Candidates, held), nil
}

// overseerSlingDue is how long after a landing a sling is still due: one dispatcher tick
// (60s by default) and the time the tick takes.
const overseerSlingDue = 90 * time.Second

// overseerDropPaused drops the candidates the dispatcher's next sling is still
// due for: those on a rig that landed within overseerSlingDue, and those a
// landing queue holds on a rig that landed within townhealth.LandingWaitBudget.
// A landing is only dropped when it is not after now. Every other candidate is
// kept, in order, so a stuck landing worker keeps its candidates.
func overseerDropPaused(candidates []specCandidate, queueHold map[string]string, lastLanded map[string]time.Time, now time.Time) []specCandidate {
	var kept []specCandidate
	for _, c := range candidates {
		last := lastLanded[c.Rig]
		if !last.IsZero() && !last.After(now) {
			age := now.Sub(last)
			if age <= overseerSlingDue || (queueHold[c.Spec.ID] != "" && age <= townhealth.LandingWaitBudget) {
				continue
			}
		}
		kept = append(kept, c)
	}
	return kept
}

// overseerLastLanding returns the newest LandedAt in the rig's landing log, or
// the zero time when the rig has no record; a read error is an error, never no
// landing.
func overseerLastLanding(townRoot, rig string) (time.Time, error) {
	lf, err := land.RigLandingsFile(townRoot, rig)
	if err != nil {
		return time.Time{}, err
	}
	recs, err := lf.Since(time.Time{})
	if err != nil {
		return time.Time{}, err
	}
	var last time.Time
	for _, rec := range recs {
		if rec.LandedAt.After(last) {
			last = rec.LandedAt
		}
	}
	return last, nil
}

// overseerDropPausedBoard wraps a board read with the dispatcher's landing
// gate: a failed queue read holds nothing but is appended to the board, as is a
// landing read error, and a board with errors asks neither the hold hook nor
// the landing log. Every candidate's rig is asked for its last landing once,
// held or not, so overseerDropPaused can drop a candidate whose rig just landed.
func overseerDropPausedBoard(board func() specBoardRead, hook func(rig string) (string, error), lastLanding func(rig string) (time.Time, error), now func() time.Time) func() specBoardRead {
	return func() specBoardRead {
		read := board()
		if len(read.Errors) > 0 {
			return read
		}
		gate := newSpecLandingGate(hook)
		queueHold := make(map[string]string)
		var rigs []string
		seenRig := make(map[string]bool)
		for _, c := range read.Candidates {
			if !seenRig[c.Rig] {
				seenRig[c.Rig] = true
				rigs = append(rigs, c.Rig)
			}
			reason, notice := gate.hold(c.Rig, c.Spec.Labels)
			if notice != "" {
				read.Errors = append(read.Errors, notice)
			}
			if reason != "" {
				queueHold[c.Spec.ID] = reason
			}
		}
		lastLanded := make(map[string]time.Time, len(rigs))
		for _, rig := range rigs {
			last, err := lastLanding(rig)
			if err != nil {
				read.Errors = append(read.Errors, fmt.Sprintf("%s: reading the last landing: %v", rig, err))
				continue
			}
			lastLanded[rig] = last
		}
		read.Candidates = overseerDropPaused(read.Candidates, queueHold, lastLanded, now())
		return read
	}
}

// countUnheldCandidates is the number of ready candidates no live sandbox
// record holds: the dispatcher skips a candidate whose id a record's branch
// names (specdispatch.LiveSeatHold), so the overseer beat's backlog must not
// count it. gt-abc is counted while a record names gt-abcd, because
// the hold matches a whole id token and not a shared prefix.
func countUnheldCandidates(candidates []specCandidate, records []session.SandboxRecord) int {
	n := 0
	for _, c := range candidates {
		if _, held := specdispatch.LiveSeatHold(c.Spec.ID, records); !held {
			n++
		}
	}
	return n
}

// overseerBoard builds the ready board the backlog counter reads: the held
// tick's board, specTickBoard with no retry, memo or drop, so the read writes no
// bead. Its dependencies are the ones of the `board := specTickBoard(` call in
// internal/cmd/spec.go, with an ownerless quiet-rig memory and IsRigParkedOrDocked.
//
// A town whose settings or rig list cannot be read returns a board whose read
// reports the error, never an empty board, so the counter fails loud. The ready
// read itself runs bd, which a unit test cannot fake; its failures reach the
// counter the same way, through specBoardRead.Errors.
func overseerBoard(townRoot string) func() specBoardRead {
	ts, _, err := specTickTown(townRoot)
	if err != nil {
		return overseerBoardFailure(err)
	}
	// A registry that will not load fails the board, not an empty rig list.
	rigs, err := specTownRigs(townRoot)
	if err != nil {
		return overseerBoardFailure(fmt.Errorf("cannot read the town's rig list: %w", err))
	}
	reads := newSpecTickReads()
	board := specTickBoard(specTickBoardDeps{
		townRoot:    townRoot,
		maxPriority: ts.PolecatPool.GetMaxPriority(),
		reads:       reads,
		ready:       specReadyBoard,
		rigStatus:   IsRigParkedOrDocked,
		// The heads notice has no reader here, and nil heads read every rig.
		heads:  specTickHeadsHold(townRoot, rigs, slingStores{}, func(string, ...any) {}),
		memory: loadSpecAnnotated("", ""),
		now:    time.Now,
		detailStore: func(rig string) beads.Client {
			return beads.NewPinned(beads.ResolveBeadsDir(filepath.Join(townRoot, rig)))
		},
		rigs: rigs,
		blocked: func(beadsDir string) ([]*beads.Issue, error) {
			return beads.NewPinned(beadsDir).Blocked()
		},
	})
	return func() specBoardRead { return board(nil, nil, nil) }
}

// overseerBoardFailure answers every read of a board that could not be built
// with err: a dependency that will not read is an error the counter reports,
// never an empty board.
func overseerBoardFailure(err error) func() specBoardRead {
	return func() specBoardRead {
		return specBoardRead{Errors: []string{err.Error()}}
	}
}
