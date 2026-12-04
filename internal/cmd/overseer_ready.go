package cmd

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// overseerBacklog counts the ready beads waiting for a polecat seat. The board
// is the ready board itself, not a dry-run tick report: a held tick returns
// before it reads candidates, so a report would read zero while the hold stalls
// the town. A board with read errors is an error and never a count, so an
// unread board cannot pass for an empty one. A candidate a live sandbox record
// holds is left out, since the dispatcher skips it; a records read error is
// returned, never a count.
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

// countUnheldCandidates is the number of ready candidates no live sandbox
// record holds: the dispatcher skips a candidate whose id a record's branch
// names (specdispatch.LiveSeatHold), so the overseer beat's backlog must not
// count it (gt-ic2vsw). gt-abc is counted while a record names gt-abcd, because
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
