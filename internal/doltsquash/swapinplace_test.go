package doltsquash

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
)

// swapInPlaceStatements is the swap's sequence with no tail, spelled out so the
// test pins what the run sends: no rename, no --hard and no commit.
var swapInPlaceStatements = []string{
	"CALL DOLT_CHECKOUT('main')", "SELECT active_branch()",
	"SET @@dolt_force_transaction_commit = 0", "SET @@dolt_allow_commit_conflicts = 0",
	"SELECT dolt_hashof('compact-work')", "SELECT COUNT(*) FROM dolt_branches WHERE name = 'main-pre-squash'",
	"CALL DOLT_BRANCH('main-pre-squash', 'main')", "CALL DOLT_RESET('--soft', 'compact-work')",
	"SELECT dolt_hashof('main-pre-squash')", "CALL DOLT_BRANCH('-D', 'compact-work')",
}

// swapInPlaceFake answers the swap on main: the tips and the count of branches
// named main-pre-squash.
func swapInPlaceFake(swappedTip, oldTip, occupied string) *FakeExec {
	f := NewFakeExec()
	f.Respond(sqlCheckoutMain, Rows{})
	f.Respond(sqlActiveBranch, single("branch", "main"))
	f.Respond("SET @@dolt_", Rows{})
	f.Respond(sqlCompactWorkTip, single("dolt_hashof('compact-work')", swappedTip))
	f.Respond(sqlMainPreSquashCount, single("COUNT(*)", occupied))
	f.Respond("CALL DOLT_", Rows{})
	f.Respond(sqlMainPreSquashTip, single("dolt_hashof('main-pre-squash')", oldTip))
	return f
}

func TestSwapInPlaceSendsTheStatementsInOrder(t *testing.T) {
	t.Parallel()
	verified, swapped, oldTip := hash(verifiedCommit), hash(swappedCommit), hash(oldTipCommit)
	tail := tailStatement(verified, oldTip)
	tests := []struct {
		name string
		tip  string
		want []string
		n    int
	}{
		{"no tail", verified, swapInPlaceStatements, 0},
		{"with tail", oldTip, append(slices.Clone(swapInPlaceStatements), tail), 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := swapInPlaceFake(swapped, tc.tip, "0")
			f.Respond(tail, tailRows(hash(tailFirst), hash(tailSecond), hash(tailThird)))
			got, err := SwapInPlace(context.Background(), f, verified)
			if err != nil {
				t.Fatalf("SwapInPlace: %v", err)
			}
			if !slices.Equal(f.Statements(), tc.want) {
				t.Errorf("statements = %q, want %q", f.Statements(), tc.want)
			}
			want := SwapResult{SwappedTip: swapped, OldTip: tc.tip, Tail: tc.n,
				Reason: fmt.Sprintf("swapped in place: Tail %d, the commits the old main gained after the verified tip", tc.n)}
			if got != want {
				t.Errorf("SwapInPlace returned %+v, want %+v", got, want)
			}
		})
	}
}

func TestSwapInPlaceRefusesBeforeWriting(t *testing.T) {
	t.Parallel()
	verified, swapped := hash(verifiedCommit), hash(swappedCommit)
	off := NewFakeExec()
	off.Respond(sqlCheckoutMain, Rows{})
	off.Respond(sqlActiveBranch, single("branch", "compact-work"))
	tests := []struct {
		name string
		ex   *FakeExec
		tip  string
		want []string
	}{
		{"existing main-pre-squash", swapInPlaceFake(swapped, verified, "1"), verified, swapInPlaceStatements[:6]},
		{"session not on main", off, verified, swapInPlaceStatements[:2]},
		{"verified tip not a hash", swapInPlaceFake(swapped, verified, "0"), "not-a-hash", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := SwapInPlace(context.Background(), tc.ex, tc.tip); err == nil {
				t.Fatal("SwapInPlace accepted the refused input")
			}
			if got := tc.ex.Statements(); !slices.Equal(got, tc.want) {
				t.Errorf("statements = %q, want %q: nothing is written", got, tc.want)
			}
		})
	}
}

func TestSwapInPlaceStopsAtAFailureWithItsError(t *testing.T) {
	t.Parallel()
	verified, swapped, oldTip := hash(verifiedCommit), hash(swappedCommit), hash(oldTipCommit)
	boom := errors.New("dolt refused the statement")
	tail := tailStatement(verified, oldTip)
	want := append(slices.Clone(swapInPlaceStatements), tail)
	for n := 1; n <= len(want); n++ {
		t.Run(fmt.Sprintf("statement %d", n), func(t *testing.T) {
			t.Parallel()
			f := swapInPlaceFake(swapped, oldTip, "0")
			f.Respond(tail, tailRows(hash(tailFirst)))
			f.FailAt(n, boom)
			if _, err := SwapInPlace(context.Background(), f, verified); !errors.Is(err, boom) {
				t.Fatalf("SwapInPlace = %v, want the error of statement %d", err, n)
			}
			if got := f.Statements(); !slices.Equal(got, want[:n]) {
				t.Errorf("statements = %q, want %q: nothing is sent after the failure", got, want[:n])
			}
		})
	}
}
