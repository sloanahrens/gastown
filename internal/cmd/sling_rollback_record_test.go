package cmd

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// recordRollback drives a failed sling of gt-own on seat Toast whose
// intent-facts read returns facts or readErr, returning the fixture and its
// output.
func recordRollback(t *testing.T, agentHook string, facts seatfacts.Facts, readErr error) (*rollbackFixture, *fakeWorkReleaser, string) {
	t.Helper()
	rel := &fakeWorkReleaser{beads: map[string][2]string{"gt-own": {"hooked", "gastown/polecats/Toast"}}}
	f := newRollbackFixture(t, nil, rel)
	f.seedSeatAgentBead(t, "gastown", "Toast", agentHook, "spawning")
	f.r.readSeatFacts = func(string, intent.Seat) (seatfacts.Facts, error) { return facts, readErr }
	var out strings.Builder
	f.r.log = func(format string, args ...any) { fmt.Fprintf(&out, format, args...) }
	f.r.cleanupSpawned(&SpawnedPolecatInfo{RigName: "gastown", PolecatName: "Toast", HookBead: "gt-own",
		Branch: "polecat/Toast/gt-own", FreshSpawn: true, BranchCreated: true}, "gastown", "gt-own", "")
	return f, rel, out.String()
}

// TestSlingRollbackRecordRecord: the work bead the record names is the claimant
// the rollback reports, so it leaves that sling's seat alone even when the
// agent bead still names this sling's bead.
func TestSlingRollbackRecordRecord(t *testing.T) {
	t.Parallel()
	f, rel, out := recordRollback(t, "gt-own", seatfacts.Facts{WorkBead: "gt-other"}, nil)
	if len(f.sb.removed) != 0 || len(f.sb.branches) != 0 || len(rel.resets) != 0 {
		t.Errorf("undid the seat the record says another sling holds: sandbox %v, branches %v, resets %v", f.sb.removed, f.sb.branches, rel.resets)
	}
	if !strings.Contains(out, "gt-other") {
		t.Errorf("no line names the record's claimant (gt-other): %q", out)
	}
}

// TestSlingRollbackRecordSilent: a record that answers nothing keeps today's
// answer, the agent bead's hook.
func TestSlingRollbackRecordSilent(t *testing.T) {
	t.Parallel()
	f, _, out := recordRollback(t, "gt-other", seatfacts.Facts{}, nil)
	if len(f.sb.removed) != 0 || len(f.sb.branches) != 0 {
		t.Errorf("undid the seat the agent bead says another sling holds: sandbox %v, branches %v", f.sb.removed, f.sb.branches)
	}
	if !strings.Contains(out, "gt-other") {
		t.Errorf("no line names the agent bead's hook (gt-other): %q", out)
	}
}

// TestSlingRollbackRecordNoWorkBead: a record that answers with no work bead
// settles nothing, so the agent bead's hook still names the other claimant and
// the rollback leaves that seat alone. An escalated or deferred turn keeps its
// hook there (gt-jsnbb8).
func TestSlingRollbackRecordNoWorkBead(t *testing.T) {
	t.Parallel()
	f, _, out := recordRollback(t, "gt-other", seatfacts.Facts{TurnState: "stuck"}, nil)
	if len(f.sb.removed) != 0 || len(f.sb.branches) != 0 {
		t.Errorf("undid the seat the agent bead says another sling holds: sandbox %v, branches %v", f.sb.removed, f.sb.branches)
	}
	if !strings.Contains(out, "gt-other") {
		t.Errorf("the other-claimant guard did not name the agent bead's hook (gt-other): %q", out)
	}
}

// TestSlingRollbackRecordUnreadable: a record that cannot be read is an error,
// so the rollback leaves the seat the agent bead still names as this sling's,
// and its warning names the record, not the agent bead, as the failed source.
func TestSlingRollbackRecordUnreadable(t *testing.T) {
	t.Parallel()
	f, rel, out := recordRollback(t, "gt-own", seatfacts.Facts{}, errors.New("record unreadable"))
	if len(f.sb.removed) != 0 || len(f.sb.branches) != 0 || len(rel.resets) != 0 {
		t.Errorf("undid a seat whose record could not be read: sandbox %v, branches %v, resets %v", f.sb.removed, f.sb.branches, rel.resets)
	}
	if !strings.Contains(out, "intent record") || !strings.Contains(out, "record unreadable") {
		t.Errorf("no warning names the record and the read failure: %q", out)
	}
}
