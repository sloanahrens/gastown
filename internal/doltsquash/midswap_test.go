package doltsquash

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// TestRecoverMidSwapSettlesTheInPlaceSwap drives the in-place swap's mid-swap
// recovery rows: reset done, reset not done dropped or resumable, main lacking
// main-pre-squash's tip, and a failed statement.
func TestRecoverMidSwapSettlesTheInPlaceSwap(t *testing.T) {
	t.Parallel()
	fx := newRunFixture()
	pre, work, stored, from := fx.before.Tip, hash(0x60), cutOf().Add(-24*time.Hour), hash(0x31)
	done := map[string]string{"main": work, "main-pre-squash": pre, "compact-work": work, "compact-base": fx.initial}
	notDone := map[string]string{"main": pre, "main-pre-squash": pre, "compact-work": work, "compact-base": fx.initial}
	count := func(commit string) string {
		return fmt.Sprintf("SELECT COUNT(*) FROM dolt_log('main') WHERE commit_hash = %s", quoteLiteral(commit))
	}
	cases := []struct {
		name                string
		found               map[string]string
		workCount, preCount string
		failAt              int
		want                RecoveryState
		dropped, kept       []string
		statements          int
	}{
		{"reset done", done, "1", "", 0, RecoverySwappedKept, []string{"compact-work"}, []string{"compact-base", "main-pre-squash"}, 4},
		{"reset not done, dropped", notDone, "0", "1", 0, RecoveryBeforeSwap, []string{"main-pre-squash", "compact-work", "compact-base"}, nil, 16},
		{"reset not done, resumable", notDone, "0", "1", 0, RecoveryResumable, []string{"main-pre-squash"}, nil, 14},
		{"main lacks main-pre-squash's tip", notDone, "0", "0", 0, RecoveryBeforeSwap, nil, []string{"compact-base", "compact-work", "main-pre-squash"}, 4},
		{"failed statement", done, "1", "", 3, "", nil, nil, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			script := func(f *FakeExec) {
				f.Respond(branchesStatement, branchesRows(tc.found))
				f.Respond("CALL DOLT_CHECKOUT", Rows{})
				f.Respond(count(work), single("n", tc.workCount))
				f.Respond(count(pre), single("n", tc.preCount))
				f.Respond("CALL DOLT_BRANCH", Rows{})
				f.Respond(branchesStatement, branchesRows(map[string]string{"main": pre}))
				if tc.want == RecoveryResumable {
					respondResume(f, fx.cutAt, stored, from)
				} else if len(tc.dropped) > 1 {
					respondSquashMark(f, logRows())
					f.Respond(recoveryNewerStatement("main"), identitiesRows(fx.newer))
					f.Respond(recoveryNewerStatement("compact-work"), identitiesRows(fx.newer))
					f.Respond(recoveryNewerStatement("compact-base"), identitiesRows(nil))
				}
			}
			f := NewFakeExec()
			script(f)
			if tc.failAt > 0 {
				f.FailAt(tc.failAt, errDeath)
			}
			got, err := Recover(context.Background(), f, cutOf())
			if tc.failAt > 0 {
				if !errors.Is(err, errDeath) || got != nil {
					t.Fatalf("Recover = %+v, %v; want the injected error and no recovery", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Recover: %v", err)
			}
			if got.State != tc.want || got.Complete() != (tc.want == RecoverySwappedKept) || !slices.Equal(got.Dropped, tc.dropped) || !slices.Equal(got.Kept, tc.kept) || (tc.want == RecoveryResumable && (got.From != from || !got.Cut.Equal(stored))) {
				t.Errorf("Recover = %+v, want state %q dropped %q kept %q complete %v", got, tc.want, tc.dropped, tc.kept, tc.want == RecoverySwappedKept)
			}
			if n := len(f.Statements()); n != tc.statements {
				t.Errorf("sent %d statements, want %d: %q", n, tc.statements, f.Statements())
			}
			checkRecoveryStopsAtEveryStatement(t, script, tc.statements)
		})
	}
}
