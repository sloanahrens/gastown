package cmd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// TestDeadHookedSeatAwaitingPatrol pins the class of an unjudged seat (gt-8t1s66).
func TestDeadHookedSeatAwaitingPatrol(t *testing.T) {
	t.Parallel()
	const rigName, polecat = "gastown", "dag"
	now := time.Date(2026, 12, 6, 17, 18, 0, 0, time.UTC)
	tests := []struct {
		name, class, want                                     string
		sandbox, badSandbox, badIntent, noProgress, confirmed bool
	}{
		{name: "unconfirmed samples read awaiting-patrol", class: deadClassNeedsRecovery, sandbox: true, want: deadClassAwaitingPatrol},
		{name: "no progress reads awaiting-patrol", class: deadClassNeedsRecovery, sandbox: true, noProgress: true, want: deadClassAwaitingPatrol},
		{name: "no sandbox record keeps needs-recovery", class: deadClassNeedsRecovery, want: deadClassNeedsRecovery},
		{name: "unreadable sandbox record keeps needs-recovery", class: deadClassNeedsRecovery, sandbox: true, badSandbox: true, want: deadClassNeedsRecovery},
		{name: "unreadable intent record keeps needs-recovery", class: deadClassNeedsRecovery, sandbox: true, badIntent: true, want: deadClassNeedsRecovery},
		{name: "confirmed samples keep needs-recovery", class: deadClassNeedsRecovery, sandbox: true, confirmed: true, want: deadClassNeedsRecovery},
		{name: "another class is unchanged", class: deadClassEnding, sandbox: true, want: deadClassEnding},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			sandbox := session.PolecatSessionName(beads.GetPrefixForRig(townRoot, rigName), polecat)
			if tc.badSandbox {
				writeUnparsableRecord(t, filepath.Join(session.SandboxRegistryDir(townRoot), sandbox+".json"))
			} else if tc.sandbox {
				if err := session.WriteSandboxRecord(townRoot, session.SandboxRecord{Session: sandbox, Rig: rigName, Polecat: polecat, Profile: "sandbox", Image: "img", CreatedAt: now}); err != nil {
					t.Fatal(err)
				}
			}
			dead := sandboxDeadSamples(townRoot) - 1 // one sample short of the patrol's count
			if tc.confirmed {
				dead++
			}
			if tc.badIntent {
				writeUnparsableRecord(t, polecatIntentSeat(rigName, polecat).Path(townRoot))
			} else if _, err := intent.Update(townRoot, polecatIntentSeat(rigName, polecat), func(r *intent.Record) error {
				if !tc.noProgress {
					r.Progress = &intent.Progress{SampledAt: now, DeadSamples: dead}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if got := deadHookedSeat(townRoot, rigName, polecat, "claude", "", tc.class, false, now).deadClass; got != tc.want {
				t.Errorf("deadClass = %q, want %q", got, tc.want)
			}
		})
	}
}

// writeUnparsableRecord leaves path holding bytes no record parses from.
func writeUnparsableRecord(t *testing.T, path string) {
	t.Helper()
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = os.WriteFile(path, []byte("{not json"), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}
