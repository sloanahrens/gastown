package doltsquash

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// swapInPlaceStatements is the swap with no tail. Its exact equality is the
// check that there is no rename, no --hard reset and no commit.
var swapInPlaceStatements = []string{
	"CALL DOLT_CHECKOUT('main')", "SELECT active_branch()",
	"SET @@dolt_force_transaction_commit = 0", "SET @@dolt_allow_commit_conflicts = 0",
	"SELECT dolt_hashof('compact-work')", sqlMainPreSquashCount,
	"CALL DOLT_BRANCH('main-pre-squash', 'main')", "CALL DOLT_RESET('--soft', 'compact-work')",
	"SELECT dolt_hashof('main-pre-squash')", "CALL DOLT_BRANCH('-D', 'compact-work')",
}

// keptCopyStatement copies the old branch to a name retention never drops.
const keptCopyStatement = "CALL DOLT_BRANCH('main-pre-squash-kept', 'main-pre-squash')"

// windowDiffSQL and workingDiffCountSQL pin the window check's SQL.
func windowDiffSQL(verifiedTip, oldTip string) string {
	return "SELECT COALESCE(NULLIF(to_table_name, ''), from_table_name) FROM dolt_diff_summary('" + verifiedTip + "', '" + oldTip + "')"
}

func workingDiffCountSQL(swappedTip, table string) string {
	return "SELECT COUNT(*) FROM dolt_diff_summary('" + swappedTip + "', 'WORKING', '" + table + "')"
}

// swapInPlaceFake answers the swap on main with the given tips and branch count.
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
	withTail := append(slices.Clone(swapInPlaceStatements), tail,
		windowDiffSQL(verified, oldTip), workingDiffCountSQL(swapped, "comments"))
	for _, tc := range []struct {
		name string
		tip  string
		want []string
		n    int
	}{
		{"no tail", verified, swapInPlaceStatements, 0},
		{"with tail", oldTip, withTail, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := swapInPlaceFake(swapped, tc.tip, "0")
			f.Respond(tail, tailRows(hash(tailFirst), hash(tailSecond), hash(tailThird)))
			f.Respond(windowDiffSQL(verified, oldTip), single("table", "comments"))
			f.Respond(workingDiffCountSQL(swapped, "comments"), single("COUNT(*)", "1"))
			got, err := SwapInPlace(context.Background(), f, verified)
			if err != nil {
				t.Fatalf("SwapInPlace: %v", err)
			}
			if !slices.Equal(f.Statements(), tc.want) {
				t.Errorf("statements = %q, want %q", f.Statements(), tc.want)
			}
			if !strings.Contains(got.Reason, "Tail") {
				t.Errorf("Reason = %q, want it to name Tail", got.Reason)
			}
			if want := (SwapResult{SwappedTip: swapped, OldTip: tc.tip, Tail: tc.n, Reason: got.Reason}); got != want {
				t.Errorf("SwapInPlace returned %+v, want %+v", got, want)
			}
		})
	}
}

func TestSwapInPlaceChecksWindowChangesStillDiffer(t *testing.T) {
	t.Parallel()
	verified, swapped, oldTip := hash(verifiedCommit), hash(swappedCommit), hash(oldTipCommit)
	const table = "comments"
	tail := tailStatement(verified, oldTip)
	windowSQL, countSQL := windowDiffSQL(verified, oldTip), workingDiffCountSQL(swapped, table)
	counted := append(slices.Clone(swapInPlaceStatements), tail, windowSQL, countSQL)
	refusal := "a window change is no longer in the working set: " + table
	copyBoom := errors.New("dolt refused the copy")
	for _, tc := range []struct {
		name    string
		count   string
		copyErr error
		want    []string
	}{
		{"difference present", "1", nil, counted},
		{"difference absent", "0", nil, append(slices.Clone(counted), keptCopyStatement)},
		{"difference absent and the copy fails", "0", copyBoom, append(slices.Clone(counted), keptCopyStatement)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := swapInPlaceFake(swapped, oldTip, "0")
			f.Respond(tail, tailRows(hash(tailFirst)))
			f.Respond(windowSQL, single("table", table))
			f.Respond(countSQL, single("COUNT(*)", tc.count))
			f.RespondErr(keptCopyStatement, tc.copyErr)
			got, err := SwapInPlace(context.Background(), f, verified)
			if !slices.Equal(f.Statements(), tc.want) {
				t.Errorf("statements = %q, want %q", f.Statements(), tc.want)
			}
			if tc.count == "1" {
				if err != nil {
					t.Fatalf("SwapInPlace: %v", err)
				}
				if want := (SwapResult{SwappedTip: swapped, OldTip: oldTip, Tail: 1, Reason: got.Reason}); got != want {
					t.Errorf("SwapInPlace returned %+v, want %+v", got, want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), refusal) || !strings.Contains(err.Error(), "main-pre-squash-kept") {
				t.Fatalf("SwapInPlace error = %v, want it to name %q and main-pre-squash-kept", err, refusal)
			}
			if tc.copyErr != nil && !errors.Is(err, tc.copyErr) {
				t.Errorf("error %v does not join the failed copy's error", err)
			}
		})
	}
}

func TestSwapInPlaceRefusesAndSendsNothingMore(t *testing.T) {
	t.Parallel()
	verified, swapped := hash(verifiedCommit), hash(swappedCommit)
	off := NewFakeExec()
	off.Respond(sqlCheckoutMain, Rows{})
	off.Respond(sqlActiveBranch, single("branch", "compact-work"))
	for _, tc := range []struct {
		name string
		ex   *FakeExec
		tip  string
		want []string
	}{
		{"existing main-pre-squash", swapInPlaceFake(swapped, verified, "1"), verified, swapInPlaceStatements[:6]},
		{"session not on main", off, verified, swapInPlaceStatements[:2]},
		{"verified tip not a hash", swapInPlaceFake(swapped, verified, "0"), "not-a-hash", nil},
		{"compact-work tip not a hash", swapInPlaceFake("not-a-hash", verified, "0"), verified, swapInPlaceStatements[:5]},
		{"main-pre-squash tip not a hash", swapInPlaceFake(swapped, "not-a-hash", "0"), verified, swapInPlaceStatements[:9]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := SwapInPlace(context.Background(), tc.ex, tc.tip); err == nil {
				t.Fatal("SwapInPlace accepted the refused input")
			} else if tc.name == "session not on main" && !strings.Contains(err.Error(), `answered "compact-work", want main`) {
				t.Errorf("SwapInPlace error = %v, want onBranch to name the branch and main", err)
			}
			if got := tc.ex.Statements(); !slices.Equal(got, tc.want) {
				t.Errorf("statements = %q, want %q: nothing more is sent", got, tc.want)
			}
		})
	}
}

func TestSwapInPlaceStopsAtAFailureWithItsError(t *testing.T) {
	t.Parallel()
	verified, swapped, oldTip := hash(verifiedCommit), hash(swappedCommit), hash(oldTipCommit)
	boom := errors.New("dolt refused the statement")
	tail := tailStatement(verified, oldTip)
	want := append(slices.Clone(swapInPlaceStatements), tail, windowDiffSQL(verified, oldTip), workingDiffCountSQL(swapped, "comments"))
	for n := 1; n <= len(want); n++ {
		t.Run(fmt.Sprintf("statement %d", n), func(t *testing.T) {
			t.Parallel()
			f := swapInPlaceFake(swapped, oldTip, "0")
			f.Respond(tail, tailRows(hash(tailFirst)))
			f.Respond(windowDiffSQL(verified, oldTip), single("table", "comments"))
			f.Respond(workingDiffCountSQL(swapped, "comments"), single("COUNT(*)", "1"))
			f.FailAt(n, boom)
			if _, err := SwapInPlace(context.Background(), f, verified); !errors.Is(err, boom) {
				t.Fatalf("SwapInPlace = %v, want the error of statement %d", err, n)
			}
			if got := f.Statements(); !slices.Equal(got, want[:n]) {
				t.Errorf("statements = %q, want %q", got, want[:n])
			}
		})
	}
}

func TestSwapConflictStringNamesTheCommits(t *testing.T) {
	t.Parallel()
	if got, want := (SwapConflict{Commit: "abc", Unpicked: []string{"abc", "def"}, Landed: []string{"ghi"}}).String(), "the pick of abc left conflicts, 2 tail commits are not on the new main (abc, def), and 1 commits landed on the new main since the swap (ghi)"; got != want {
		t.Fatalf("SwapConflict.String() = %q, want %q", got, want)
	}
}
