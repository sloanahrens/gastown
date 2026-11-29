package daemon

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/stretchr/testify/require"
)

// TestRedHoldPruneRigs pins the scoped prune: a reason of a rig the sweep no
// longer lists is dropped, a town reason, a swept rig's reason and the whole
// record under an empty rig list stay. It also pins that the step prunes before
// an unreadable sweep record returns, so a removed rig is released anyway, and
// that a failed prune write returns its error with the record unchanged.
func TestRedHoldPruneRigs(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	scoped := func(rig string) dispatch.RedHoldReason {
		return dispatch.RedHoldReason{Kind: dispatch.RedHoldSweepRed, Rig: rig, Since: at, Detail: rig + ": 2 red cycles"}
	}
	town := dispatch.RedHoldReason{Kind: dispatch.RedHoldMainRed, Since: at, Detail: "main red: alpha"}
	rec := func(reasons ...dispatch.RedHoldReason) dispatch.RedHoldRecord {
		return dispatch.RedHoldRecord{Reasons: reasons}
	}
	tests := []struct {
		name      string
		rigs      []string
		rec, want dispatch.RedHoldRecord
	}{
		{"a town reason is kept", []string{"alpha"}, rec(town), rec(town)},
		{"a swept rig's reason is kept", []string{"alpha", "beta"}, rec(scoped("alpha")), rec(scoped("alpha"))},
		{"a removed rig's reason is dropped, the rest keep their order", []string{"alpha"}, rec(scoped("devops"), town, scoped("alpha")), rec(town, scoped("alpha"))},
		{"dropping the last reason yields an empty record", []string{"alpha"}, rec(scoped("devops")), rec()},
		{"a nil rig list keeps every reason", nil, rec(town, scoped("devops")), rec(town, scoped("devops"))},
		{"an empty rig list keeps a removed rig's reason", []string{}, rec(scoped("devops")), rec(scoped("devops"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, redHoldPruneRigs(tt.rec, tt.rigs))
		})
	}

	t.Run("an unreadable sweep record still drops a removed rig", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		require.NoError(t, dispatch.WriteRedHold(townRoot, rec(scoped("alpha"), scoped("devops"))))
		var logs []string
		src := redHoldSources{
			Rigs: []string{"alpha", "gastown"},
			Read: func(rig string) (tierSweepState, error) {
				if rig == "gastown" {
					return tierSweepState{}, errors.New("reading the record")
				}
				return tierSweepState{}, nil
			},
			Now: func() time.Time { return at },
		}
		require.NoError(t, runRedHold(townRoot, src, map[string]bool{}, func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }))
		got, err := dispatch.ReadRedHold(townRoot)
		require.NoError(t, err)
		require.Equal(t, []dispatch.RedHoldReason{scoped("alpha")}, got.Reasons, "the removed rig is released; the unreadable sweep keeps the rest")
		require.Equal(t, []string{"red hold: set: sweep-red (alpha)", "red hold: sweep record unreadable for gastown; keeping the previous state"}, logs)
	})

	t.Run("a failed prune write releases nothing", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		prev := rec(scoped("alpha"), scoped("devops"))
		require.NoError(t, dispatch.WriteRedHold(townRoot, prev))
		boom := errors.New("prune write refused")
		src := redHoldSources{
			Rigs:  []string{"alpha"},
			Read:  func(string) (tierSweepState, error) { return tierSweepState{}, nil },
			Write: func(string, dispatch.RedHoldRecord) error { return boom },
			Now:   func() time.Time { return at },
		}
		err := runRedHold(townRoot, src, map[string]bool{}, func(string, ...any) {})
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "write pruned red hold")
		got, readErr := dispatch.ReadRedHold(townRoot)
		require.NoError(t, readErr)
		require.Equal(t, prev, got, "a failed write leaves the record as it was")
	})
}
