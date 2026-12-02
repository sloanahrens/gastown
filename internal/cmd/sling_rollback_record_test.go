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
// intent-record read returns facts or readErr, returning the fixture, the
// releaser and the rollback's logged output.
func recordRollback(t *testing.T, facts seatfacts.Facts, readErr error) (*rollbackFixture, *fakeWorkReleaser, string) {
	t.Helper()
	rel := &fakeWorkReleaser{beads: map[string][2]string{"gt-own": {"hooked", "gastown/polecats/Toast"}}}
	f := newRollbackFixture(t, nil, rel)
	f.r.readSeatFacts = func(string, intent.Seat) (seatfacts.Facts, error) { return facts, readErr }
	var out strings.Builder
	f.r.log = func(format string, args ...any) { fmt.Fprintf(&out, format, args...) }
	f.r.cleanupSpawned(&SpawnedPolecatInfo{RigName: "gastown", PolecatName: "Toast", HookBead: "gt-own",
		Branch: "polecat/Toast/gt-own", FreshSpawn: true, BranchCreated: true}, "gastown", "gt-own", "")
	return f, rel, out.String()
}

// TestAgentBeadRetireRollbackSilentRecord: a silent intent record names no held
// bead, so the rollback undoes the seat this sling spawned. It never falls back
// to the agent bead: the work store answers no Show at all here, and the
// rollback still completes without a warning.
func TestAgentBeadRetireRollbackSilentRecord(t *testing.T) {
	t.Parallel()
	rel := &fakeWorkReleaser{beads: map[string][2]string{"gt-own": {"hooked", "gastown/polecats/Toast"}}}
	f := newRollbackFixture(t, nil, rel)
	f.work.FailWith("show", errors.New("agent bead unavailable"))
	f.r.readSeatFacts = func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, nil }
	var out strings.Builder
	f.r.log = func(format string, args ...any) { fmt.Fprintf(&out, format, args...) }

	f.r.cleanupSpawned(&SpawnedPolecatInfo{RigName: "gastown", PolecatName: "Toast", HookBead: "gt-own",
		Branch: "polecat/Toast/gt-own", FreshSpawn: true, BranchCreated: true}, "gastown", "gt-own", "")

	if len(f.sb.removed) != 1 || f.sb.removed[0] != "Toast" {
		t.Fatalf("a silent record did not undo the seat it spawned: sandbox %v, output %q", f.sb.removed, out.String())
	}
	if out.String() != "" {
		t.Fatalf("a silent record warned: %q", out.String())
	}
}

// TestAgentBeadRetireRollbackRecordRows: the intent record alone says which
// bead the seat holds. A record that names a work bead reports that claimant; a
// silent record names none, so the seat is this sling's; an unreadable record
// is an error, never a seat with no claimant.
func TestAgentBeadRetireRollbackRecordRows(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		facts    seatfacts.Facts
		readErr  error
		wantSeat bool     // the seat is left to another sling: no sandbox removal
		wantWarn []string // substrings the rollback's output must carry
	}{
		{name: "a record that names a work bead", facts: seatfacts.Facts{WorkBead: "gt-other"}, wantSeat: true, wantWarn: []string{"gt-other"}},
		{name: "a silent record"},
		{name: "an unreadable record", readErr: errors.New("record unreadable"), wantSeat: true, wantWarn: []string{"intent record", "record unreadable"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _, out := recordRollback(t, tc.facts, tc.readErr)
			if gotSeat := len(f.sb.removed) == 0; gotSeat != tc.wantSeat {
				t.Fatalf("seat left alone = %v, want %v: sandbox %v, output %q", gotSeat, tc.wantSeat, f.sb.removed, out)
			}
			for _, want := range tc.wantWarn {
				if !strings.Contains(out, want) {
					t.Fatalf("output %q does not carry %q", out, want)
				}
			}
		})
	}
}
