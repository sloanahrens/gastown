package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// specSlingEnvWith takes the function that makes the sling, so this test drives
// the background env's closure — its trace, the line it adds, the name and error
// it returns — with a fake sling and no bd, git, tmux or gateway (gt-wh4ihn).

//testpolicy:allow parallel — installs the process-wide design/notes cache specSlingEnvWith stores, which another test must not see mid-run
func TestSpecBackgroundSlingPhases(t *testing.T) {
	refused := errors.New("fake sling refused")
	tests := []struct {
		name     string
		slingErr error
		// wantOutcome is the outcome specSlingTraceLine gives this row's sling.
		wantOutcome string
	}{
		{name: "the fake sling succeeds", wantOutcome: "outcome: started"},
		{name: "the fake sling fails", slingErr: refused, wantOutcome: "outcome: error: fake sling refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			townRoot := t.TempDir()
			t.Cleanup(func() { specDetailCache.Store(nil) })
			traces := &specSlingTraces{}
			makeSling := func(_ specCandidate, _ string, _ specdispatch.SeatChoice, trace *session.SandboxTrace, staleSeats *specStaleSeats) (string, error) {
				if trace == nil || staleSeats == nil {
					t.Fatal("the sling function got no trace or stale-seat memo")
				}
				if err := trace.Phase("fake", func() error { return nil }); err != nil {
					t.Fatalf("marking a phase on the trace: %v", err)
				}
				return "fake-polecat", tt.slingErr
			}
			env := specSlingEnvWith(townRoot, "", traces, makeSling)
			name, err := env.Sling(specCandidate{Spec: specdispatch.Spec{ID: "gt-bgph01"}, Rig: "rig"}, "", specdispatch.SeatChoice{Agent: "fake-agent"})
			if name != "fake-polecat" {
				t.Errorf("Sling name = %q, want the sling function's name", name)
			}
			if err != tt.slingErr {
				t.Errorf("Sling error = %v, want the sling function's error unchanged", err)
			}
			notices := traces.notices()
			if len(notices) != 1 {
				t.Fatalf("traces.notices() = %v, want one line for the sling", notices)
			}
			if !strings.Contains(notices[0], "gt-bgph01") || !strings.Contains(notices[0], tt.wantOutcome) {
				t.Errorf("trace line %q does not name the bead and end with %q", notices[0], tt.wantOutcome)
			}
		})
	}
}
