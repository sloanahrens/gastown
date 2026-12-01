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
	"github.com/steveyegge/gastown/internal/rig"
)

// readAheadBd answers the seat build from fixtures and records each batched
// read's ids. bd sql fails, so the merge-request index is unreadable and the
// active_mr policy refuses a legacy pointer without a read of its own.
type readAheadBd struct {
	agent   []byte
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
		return []byte(`[{"id":"gt-hook-nux","status":"hooked"},{"id":"gt-source-nux","status":"closed"},{"id":"gt-work-nux","status":"hooked","assignee":"gastown/polecats/nux"}]`), nil, nil
	case len(args) > 0 && args[0] == "list" && slices.Contains(args, "--label=gt:agent"):
		return b.agent, nil, nil
	case len(args) > 1 && args[0] == "mol":
		return []byte(`{"wisps":[]}`), nil, nil
	case len(args) > 0 && args[0] == "query":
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
