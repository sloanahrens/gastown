package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// readAheadBd answers the seat build from fixtures and records each batched
// read's ids. bd sql fails, so no merge-request index can load through it; the
// seat build reads none (gt-z3hbwr), so a build that still asked for one would
// land in the recorded calls.
type readAheadBd struct {
	agent   []byte
	query   []byte // the active-work listing; nil answers the nux work row
	show    []byte // the batched read; nil answers the nux hook, source and work
	calls   [][]string
	batches [][]string
}

func (b *readAheadBd) run(_ context.Context, _ string, args []string) ([]byte, []byte, error) {
	if len(args) > 0 && args[0] == "--allow-stale" {
		args = args[1:]
	}
	b.calls = append(b.calls, slices.Clone(args))
	switch {
	case len(args) > 0 && args[0] == "sql":
		return nil, nil, errors.New("this test does not answer bd sql")
	case len(args) > 1 && args[0] == "show" && args[1] == "--json":
		b.batches = append(b.batches, slices.Clone(args[2:]))
		if b.show != nil {
			return b.show, nil, nil
		}
		return []byte(`[{"id":"gt-hook-nux","status":"hooked"},{"id":"gt-source-nux","status":"closed"},{"id":"gt-work-nux","status":"hooked","assignee":"gastown/polecats/nux"}]`), nil, nil
	case len(args) > 0 && args[0] == "list" && slices.Contains(args, "--label=gt:agent"):
		return b.agent, nil, nil
	case len(args) > 1 && args[0] == "mol":
		return []byte(`{"wisps":[]}`), nil, nil
	case len(args) > 0 && args[0] == "query":
		if b.query != nil {
			return b.query, nil, nil
		}
		return []byte(`[{"id":"gt-work-nux","status":"hooked","assignee":"gastown/polecats/nux"}]`), nil, nil
	}
	return []byte("[]"), nil, nil
}

// seatReadAheadBuild lays out one nux seat whose record names ids no seat read
// returns, and an agent bead that names none, so a bd call naming a record id
// took a seat field from the record rather than the seat read.
func seatReadAheadBuild(t *testing.T) (string, *rig.Rig, *readAheadBd) {
	t.Helper()
	rigPath := routeRigTown(t, "")
	seatBuildWorktree(t, rigPath)
	r := &rig.Rig{Name: "gastown", Path: rigPath}
	seatrecord.Write(t, filepath.Dir(rigPath), "gastown", "nux", seatrecord.Fields{
		AgentState: "working", HookBead: "gt-bead-hook", LastSourceIssue: "gt-bead-source",
	})
	agent, err := json.Marshal([]*beads.Issue{{
		ID:     polecatBeadIDForRig(r, "gastown", "nux"),
		Status: string(beads.StatusOpen),
		Labels: []string{"gt:agent"},
	}})
	if err != nil {
		t.Fatalf("marshal the agent bead: %v", err)
	}
	return rigPath, r, &readAheadBd{agent: agent}
}

// seatReadAheadRow runs the seat build with seatRead and returns nux's row. It
// also fails if any bd call named an agent bead's hook or last source.
func seatReadAheadRow(t *testing.T, rigPath string, r *rig.Rig, log *readAheadBd, seatRead seatFieldsReader) (PolecatListItem, bool) {
	t.Helper()
	bd := beads.New(rigPath, beads.WithDirRunner(log.run))
	seats := buildRigSeatsReading(&bytes.Buffer{}, bd, r, nil, time.Minute, time.Now(), "", seatRead)
	for _, args := range log.calls {
		if slices.Contains(args, "gt-bead-hook") || slices.Contains(args, "gt-bead-source") {
			t.Fatalf("the seat build asked bd about an agent-bead id: bd %v", args)
		}
	}
	for _, row := range resolvePolecatSeats(seats) {
		if row.Name == "nux" {
			return row, true
		}
	}
	return PolecatListItem{}, false
}

// TestAgentBeadRetireListReadAheadFromSeatRead is gt-0syosf: the read-ahead
// batch and the seat row take their hook and last-source issue from the
// injected seat read, never from an agent bead.
func TestAgentBeadRetireListReadAheadFromSeatRead(t *testing.T) {
	t.Parallel()
	rigPath, r, log := seatReadAheadBuild(t)
	log.query = []byte("[]")
	log.show = []byte(`[{"id":"gt-hook-nux","status":"hooked","assignee":"gastown/polecats/nux"},{"id":"gt-source-nux","status":"closed"}]`)
	row, ok := seatReadAheadRow(t, rigPath, r, log, func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{AgentState: string(beads.AgentStateWorking), HookBead: "gt-hook-nux", LastSourceIssue: "gt-source-nux"}, nil
	})
	var readAhead []string
	for _, ids := range log.batches {
		if slices.Contains(ids, "gt-source-nux") {
			readAhead = ids
		}
	}
	if want := []string{"gt-hook-nux", "gt-source-nux"}; !slices.Equal(readAhead, want) {
		t.Fatalf("read-ahead batch asked %v, want %v from the seat read", readAhead, want)
	}
	if !ok || row.Issue != "gt-hook-nux" {
		t.Fatalf("nux row = %+v, want its hook gt-hook-nux from the seat read", row)
	}
}

// TestAgentBeadRetireListReadAheadReadError is gt-0syosf: a seat whose injected
// read fails lists as holding work, never as free.
func TestAgentBeadRetireListReadAheadReadError(t *testing.T) {
	t.Parallel()
	rigPath, r, log := seatReadAheadBuild(t)
	log.query = []byte("[]")
	row, ok := seatReadAheadRow(t, rigPath, r, log, func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return nil, errors.New("reading its intent record: unreadable")
	})
	if !ok || row.Verdict != polecat.WorkstateVerdictNeedsRecovery || row.Reusable {
		t.Fatalf("nux row = %+v, want it present, NEEDS_RECOVERY and not reusable", row)
	}
}

// TestAgentBeadRetireListSilent is gt-fwhbcd: a seat whose intent record is
// silent lists with no state or work taken from its agent bead. The fake seat
// read answers the bead fields when the record answers nothing, the fallback
// townSeatAgentFields makes, so the nux agent bead's hook, last source and
// agent_state reach the list only if the list still parses them out of the bead.
// seatReadAheadRow also fails if any bd call named one of those bead ids.
func TestAgentBeadRetireListSilent(t *testing.T) {
	t.Parallel()
	rigPath, r, log := seatReadAheadBuild(t)
	log.query = []byte("[]")
	row, ok := seatReadAheadRow(t, rigPath, r, log, func(_, _, _ string, beadFields *beads.AgentFields) (*beads.AgentFields, error) {
		return beadFields, nil
	})
	if !ok {
		t.Fatal("the seat build returned no nux row")
	}
	if row.Issue != "" || row.State != polecat.StateIdle {
		t.Fatalf("nux row = state %q issue %q, want idle with no work: a silent seat takes no state or work from its agent bead", row.State, row.Issue)
	}
}

// TestPolecatListReadAheadAsksNoMergeRequestID is gt-z3hbwr: the seat build
// resolves no merge-request id — not the rig index it used to load, not a
// seat's active_mr, which the row builder leaves empty (gt-t9yiiw). The one
// label read left is the dashboard's preload, which the check skips (gt-s01245).
func TestPolecatListReadAheadAsksNoMergeRequestID(t *testing.T) {
	t.Parallel()
	rigPath, r, log := seatReadAheadBuild(t)
	log.query = []byte("[]")
	log.show = []byte(`[{"id":"gt-hook-nux","status":"hooked","assignee":"gastown/polecats/nux"}]`)
	row, ok := seatReadAheadRow(t, rigPath, r, log, func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{AgentState: string(beads.AgentStateWorking), HookBead: "gt-hook-nux", ActiveMR: "gt-mr-nux"}, nil
	})
	preload := preloadSeatArgs(t)
	for _, args := range log.calls {
		if !sameBDCall(args, preload) && (slices.Contains(args, "gt-mr-nux") || strings.Contains(strings.Join(args, " "), "gt:merge-request")) {
			t.Fatalf("the seat build asked bd for a merge-request id: bd %v", args)
		}
	}
	if !ok || row.ActiveMR != "" {
		t.Fatalf("nux row = %+v, want a row with no active_mr", row)
	}
}

// TestPolecatListReadAheadHookResolvesWithoutMRIndex is gt-z3hbwr: hook and
// source lookups read the rig's beads, not a merge-request index. With bd sql
// failing, the reader this replaced answered every id with an error; the batch
// now answers the closed hook, clearing its working agent_state rather than
// reading it as a stall.
func TestPolecatListReadAheadHookResolvesWithoutMRIndex(t *testing.T) {
	t.Parallel()
	rigPath, r, log := seatReadAheadBuild(t)
	log.query = []byte("[]")
	log.show = []byte(`[{"id":"gt-hook-nux","status":"closed"}]`)
	row, ok := seatReadAheadRow(t, rigPath, r, log, func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{AgentState: string(beads.AgentStateWorking), HookBead: "gt-hook-nux"}, nil
	})
	if !ok || row.State != polecat.StateIdle {
		t.Fatalf("nux row = %+v, want idle: a closed hook still resolves when bd sql fails", row)
	}
}
