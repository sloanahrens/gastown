package cmd

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// A missing cleanup_status is reusable only as the one blocker with every other
// fact safe on a bead that is not terminal; each refusal row breaks one of them.
func TestReusableSeatBlockedOnlyByCleanup(t *testing.T) {
	t.Parallel()
	missing := []string{cleanupStatusBlocker("")}
	tests := []struct {
		name                            string
		status                          polecat.CleanupStatus
		reasons                         []string
		hookSafe, gitSafe, beadTerminal bool
		want                            bool
	}{
		{name: "only its blocker, safe facts", reasons: missing, hookSafe: true, gitSafe: true, want: true},
		{name: "unknown status", status: polecat.CleanupUnknown, reasons: []string{cleanupStatusBlocker(polecat.CleanupUnknown)}, hookSafe: true, gitSafe: true},
		{name: "second reason", reasons: append([]string{"has open MR (mr-1)"}, missing...), hookSafe: true, gitSafe: true},
		{name: "unsafe hook", reasons: missing, gitSafe: true},
		{name: "unsafe git", reasons: missing, hookSafe: true},
		{name: "terminal bead", reasons: missing, hookSafe: true, gitSafe: true, beadTerminal: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := reusableSeatBlockedOnlyByCleanup(tt.status, tt.reasons, tt.hookSafe, tt.gitSafe, tt.beadTerminal); got != tt.want {
				t.Fatalf("reusableSeatBlockedOnlyByCleanup = %v, want %v", got, tt.want)
			}
		})
	}
}

// A sling's claim refuses the nuke while it is under five minutes old with no
// turn ended on it; each row breaks one of those (gt-gfxvut).
func TestCheckPolecatSafetySlingClaim(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 14, 10, 0, 0, time.UTC)
	tests := []struct {
		name    string
		rec     intent.Record
		readErr error
		want    bool
	}{
		{name: "fresh open claim", rec: intent.Record{SlungBead: "gt-work", SlungAt: now.Add(-time.Minute)}, want: true},
		{name: "claim at the window's edge", rec: intent.Record{SlungBead: "gt-work", SlungAt: now.Add(-5 * time.Minute)}},
		{name: "claim older than the window", rec: intent.Record{SlungBead: "gt-work", SlungAt: now.Add(-6 * time.Minute)}},
		{name: "turn ended", rec: intent.Record{SlungBead: "gt-work", SlungAt: now.Add(-time.Minute), TurnEndedAt: now.Add(-30 * time.Second)}},
		{name: "turn state set", rec: intent.Record{SlungBead: "gt-work", SlungAt: now.Add(-time.Minute), TurnState: "done"}},
		{name: "no claimed bead", rec: intent.Record{SlungAt: now.Add(-time.Minute)}},
		{name: "unreadable record", rec: intent.Record{SlungBead: "gt-work", SlungAt: now.Add(-time.Minute)}, readErr: errors.New("unreadable"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
			fake := mrlessBeads{beadsfake.New()}
			// The seat's fields are clean and sandbox-free, so the only reason the
			// check can add is the sling claim read from the intent record.
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false },
				seatFields: func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
					return &beads.AgentFields{CleanupStatus: string(polecat.CleanupClean)}, nil
				},
				intentRead: func(string, intent.Seat) (intent.Record, error) { return tt.rec, tt.readErr },
				now:        func() time.Time { return now },
			}
			get := func(string) (*polecat.Polecat, error) {
				return &polecat.Polecat{Name: "ember", Branch: "polecat/ember/gt-a+x", ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}, nil
			}

			result := checkPolecatSafetyWith("gastown", "ember", r, get, fake, env)

			reasons := strings.Join(result.Reasons, " | ")
			if got := strings.Contains(reasons, "claimed by a sling for gt-work"); got != tt.want {
				t.Fatalf("claim refusal = %v, want %v; reasons = %q", got, tt.want, reasons)
			}
		})
	}
}

// A seat with a missing cleanup_status on an open bead, whose branch is pushed,
// is reusable when its git is safe; the refusal keeps its blocker either way.
func TestCheckPolecatSafetyReusable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		running      bool
		wantReusable bool
	}{
		{name: "stopped sandbox is reusable", wantReusable: true},
		{name: "unmeasured running sandbox is not", running: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
			fake := mrlessBeads{beadsfake.New()}
			// The seat's facts live in its intent record. A record cannot hold
			// spawning, and a turn-end state with no work bead answers with no
			// hook; the branch the sandbox pushed is the probe's answer, read
			// from the sandbox record rather than the bead.
			seatrecord.Write(t, town, "gastown", "ember", seatrecord.Fields{
				AgentState: "done", Agent: sandboxSeatAgent, LastSourceIssue: "gt-work",
			})
			if _, err := fake.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
				t.Fatal(err)
			}
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					return polecat.SandboxSeatGitState("polecat/ember/gt-a+x", tt.running, nil, "gt-ember"), true
				},
				hostGitState: gatewayOnlySeat,
				remoteBranch: func(string, string) (bool, error) { return true, nil },
			}
			get := func(string) (*polecat.Polecat, error) {
				return &polecat.Polecat{Name: "ember", Branch: "polecat/ember/gt-a+x", ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}, nil
			}

			result := checkPolecatSafetyWith("gastown", "ember", r, get, fake, env)

			if !result.Blocked || len(result.Reasons) != 1 || result.Reasons[0] != "cleanup_status=<missing>" {
				t.Fatalf("blocked = %v reasons = %q, want exactly [cleanup_status=<missing>]", result.Blocked, strings.Join(result.Reasons, " | "))
			}
			if result.Reusable != tt.wantReusable {
				t.Errorf("Reusable = %v, want %v", result.Reusable, tt.wantReusable)
			}
		})
	}
}
