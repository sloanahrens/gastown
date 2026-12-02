package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// readAheadBd answers the seat build from fixtures and records each batched
// read's ids. bd sql fails, so the merge-request index is unreadable; the seat
// build must not look a legacy active_mr up even so.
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

// TestPolecatListReadAhead is gt-5aqaqp: the read-ahead buildRigSeatsOn pays
// before building its seats no longer gathers a seat's active_mr, which nothing
// writes since the merge queue was deleted, while the same batch still reads
// the hook, the last source issue and the listed work. Without the change the
// legacy active_mr id joins the batch.
func TestPolecatListReadAhead(t *testing.T) {
	t.Parallel()

	rigPath := routeRigTown(t, "")
	seatBuildWorktree(t, rigPath)
	r := &rig.Rig{Name: "gastown", Path: rigPath}
	agent, err := json.Marshal([]*beads.Issue{{
		ID:     polecatBeadIDForRig(r, "gastown", "nux"),
		Status: string(beads.StatusOpen),
		Labels: []string{"gt:agent"},
		Description: beads.FormatAgentDescription("Polecat nux", &beads.AgentFields{
			RoleType: "polecat", Rig: "gastown", AgentState: string(beads.AgentStateWorking),
			HookBead: "gt-hook-nux", LastSourceIssue: "gt-source-nux", ActiveMR: "gt-mr-legacy",
		}),
	}})
	if err != nil {
		t.Fatalf("marshal the agent bead: %v", err)
	}

	log := &readAheadBd{agent: agent}
	bd := beads.New(rigPath, beads.WithDirRunner(log.run))
	buildRigSeatsOn(&bytes.Buffer{}, bd, r, nil, time.Minute, time.Now(), "")

	for _, args := range log.calls {
		if slices.Contains(args, "gt-mr-legacy") {
			t.Fatalf("the seat build asked bd about the legacy active_mr id: bd %v", args)
		}
	}
	var readAhead []string
	for _, ids := range log.batches {
		if slices.Contains(ids, "gt-source-nux") {
			readAhead = slices.Clone(ids)
		}
	}
	slices.Sort(readAhead)
	if want := []string{"gt-hook-nux", "gt-source-nux", "gt-work-nux"}; !slices.Equal(readAhead, want) {
		t.Fatalf("read-ahead batch asked %v, want %v", readAhead, want)
	}
}

// seatReadAheadBuild lays out one nux seat whose agent bead carries ids no seat
// read returns, so a bd call naming one took a seat field from the bead.
func seatReadAheadBuild(t *testing.T) (string, *rig.Rig, *readAheadBd) {
	t.Helper()
	rigPath := routeRigTown(t, "")
	seatBuildWorktree(t, rigPath)
	r := &rig.Rig{Name: "gastown", Path: rigPath}
	agent, err := json.Marshal([]*beads.Issue{{
		ID:     polecatBeadIDForRig(r, "gastown", "nux"),
		Status: string(beads.StatusOpen),
		Labels: []string{"gt:agent"},
		Description: beads.FormatAgentDescription("Polecat nux", &beads.AgentFields{
			RoleType: "polecat", Rig: "gastown", AgentState: string(beads.AgentStateWorking),
			HookBead: "gt-bead-hook", LastSourceIssue: "gt-bead-source",
		}),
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
