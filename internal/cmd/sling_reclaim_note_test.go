package cmd

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
)

// reclaimOutcomeFake is the sweep's manager with the outcomes a test picks: a
// listing error, and a reclaim error per polecat name. Everything else is the
// existing brokenIdleReclaimerFake.
type reclaimOutcomeFake struct {
	brokenIdleReclaimerFake
	listErr error
	refuse  map[string]error
}

func (f *reclaimOutcomeFake) List() ([]*polecat.Polecat, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.brokenIdleReclaimerFake.List()
}

func (f *reclaimOutcomeFake) ReclaimBrokenIdlePolecat(name string) error {
	if err := f.refuse[name]; err != nil {
		return err
	}
	return f.brokenIdleReclaimerFake.ReclaimBrokenIdlePolecat(name)
}

// brokenIdlePolecat is an idle polecat whose worktree is gone, so the sweep
// finds it broken and tries to reclaim it.
func brokenIdlePolecat(t *testing.T, name string) *polecat.Polecat {
	t.Helper()
	return &polecat.Polecat{Name: name, State: polecat.StateIdle, ClonePath: filepath.Join(t.TempDir(), "gone")}
}

// runReclaimSweepSummary runs the sweep on a trace with a fixed clock and
// returns the summary the spec dispatcher logs for that sling.
func runReclaimSweepSummary(mgr brokenIdleReclaimer, opts SlingSpawnOptions) string {
	clock := time.Unix(1_000_000, 0)
	trace := session.NewSandboxTrace(func() time.Time { return clock })
	opts.trace = trace
	opts.Steps = trace.Steps()
	reclaimBrokenIdleUnlessNamed(mgr, opts)
	return trace.Summary()
}

// TestSlingReclaimNoteFires: a sweep that reclaims a polecat notes the reclaim
// stage with that polecat's name.
func TestSlingReclaimNoteFires(t *testing.T) {
	t.Parallel()
	mgr := &reclaimOutcomeFake{brokenIdleReclaimerFake: brokenIdleReclaimerFake{
		polecats: []*polecat.Polecat{brokenIdlePolecat(t, "agate")},
	}}

	got := runReclaimSweepSummary(mgr, SlingSpawnOptions{})
	if want := "reclaim 0s (reclaimed agate), total 0s"; got != want {
		t.Fatalf("Summary() = %q, want %q", got, want)
	}
}

// TestSlingReclaimNoteSilent: a sweep that tried nothing, and a named sling
// that skipped the sweep, leave the reclaim stage without a note.
func TestSlingReclaimNoteSilent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		mgr  brokenIdleReclaimer
		opts SlingSpawnOptions
	}{
		{
			name: "no candidate",
			mgr:  &reclaimOutcomeFake{},
			opts: SlingSpawnOptions{},
		},
		{
			name: "named sling",
			mgr: &reclaimOutcomeFake{brokenIdleReclaimerFake: brokenIdleReclaimerFake{
				polecats: []*polecat.Polecat{brokenIdlePolecat(t, "agate")},
			}},
			opts: SlingSpawnOptions{Name: "garnet"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := runReclaimSweepSummary(tc.mgr, tc.opts), "reclaim 0s, total 0s"; got != want {
				t.Fatalf("Summary() = %q, want %q", got, want)
			}
		})
	}
}

// TestSlingReclaimNoteRefused: a refused reclaim and a failed listing are each
// noted with their error.
func TestSlingReclaimNoteRefused(t *testing.T) {
	t.Parallel()
	refusal := errors.New("dirty worktree")
	tests := []struct {
		name string
		mgr  brokenIdleReclaimer
		want string
	}{
		{
			name: "reclaim refused",
			mgr: &reclaimOutcomeFake{
				brokenIdleReclaimerFake: brokenIdleReclaimerFake{
					polecats: []*polecat.Polecat{brokenIdlePolecat(t, "agate")},
				},
				refuse: map[string]error{"agate": refusal},
			},
			want: "reclaim 0s (reclaim refused agate: dirty worktree), total 0s",
		},
		{
			name: "refused, then reclaimed",
			mgr: &reclaimOutcomeFake{
				brokenIdleReclaimerFake: brokenIdleReclaimerFake{
					polecats: []*polecat.Polecat{brokenIdlePolecat(t, "agate"), brokenIdlePolecat(t, "garnet")},
				},
				refuse: map[string]error{"agate": refusal},
			},
			want: "reclaim 0s (reclaim refused agate: dirty worktree; reclaimed garnet), total 0s",
		},
		{
			name: "listing failed",
			mgr:  &reclaimOutcomeFake{listErr: errors.New("list boom")},
			want: "reclaim 0s (reclaim list failed: list boom), total 0s",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := runReclaimSweepSummary(tc.mgr, SlingSpawnOptions{}); got != tc.want {
				t.Fatalf("Summary() = %q, want %q", got, tc.want)
			}
		})
	}
}
