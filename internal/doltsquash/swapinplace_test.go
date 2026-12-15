package doltsquash

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// swapInPlaceStatements is the swap with no tail, up to the compact-work drop.
// Its exact equality is the check that there is no rename, no --hard reset and
// no commit.
var swapInPlaceStatements = []string{
	"CALL DOLT_CHECKOUT('main')", "SELECT active_branch()",
	"SET @@dolt_force_transaction_commit = 0", "SET @@dolt_allow_commit_conflicts = 0",
	"SELECT dolt_hashof('compact-work')", sqlMainPreSquashCount,
	"CALL DOLT_BRANCH('main-pre-squash', 'main')", keptCopyStatement, "CALL DOLT_RESET('--soft', 'compact-work')",
	"SELECT dolt_hashof('main-pre-squash')", "CALL DOLT_BRANCH('-D', 'compact-work')",
}

// keptCopyStatement copies the old branch to a name retention never drops.
const keptCopyStatement = "CALL DOLT_BRANCH('main-pre-squash-kept', 'main-pre-squash')"

// keptDropStatement removes the kept copy, sent last and only when the check passed or there is no tail.
const keptDropStatement = "CALL DOLT_BRANCH('-D', 'main-pre-squash-kept')"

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
	noTail := append(slices.Clone(swapInPlaceStatements), keptDropStatement)
	withTail := append(slices.Clone(swapInPlaceStatements), tail,
		windowDiffSQL(verified, oldTip), workingDiffCountSQL(swapped, "comments"), keptDropStatement)
	for _, tc := range []struct {
		name string
		tip  string
		want []string
		n    int
	}{
		{"no tail", verified, noTail, 0},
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
	for _, tc := range []struct {
		name  string
		count string
		want  []string
	}{
		// A passed check is followed by the kept copy's drop, the last statement.
		{"difference present", "1", append(slices.Clone(counted), keptDropStatement)},
		// A refused check sends no drop, so the kept copy stays.
		{"difference absent", "0", counted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := swapInPlaceFake(swapped, oldTip, "0")
			f.Respond(tail, tailRows(hash(tailFirst)))
			f.Respond(windowSQL, single("table", table))
			f.Respond(countSQL, single("COUNT(*)", tc.count))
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
		})
	}
}

func TestSwapInPlaceRefusesAndSendsNothingMore(t *testing.T) {
	t.Parallel()
	verified, swapped := hash(verifiedCommit), hash(swappedCommit)
	off := NewFakeExec()
	off.Respond(sqlCheckoutMain, Rows{})
	off.Respond(sqlActiveBranch, single("branch", "compact-work"))
	keptLeft := swapInPlaceFake(swapped, verified, "0")
	keptLeft.RespondErr(keptCopyStatement, errors.New("branch main-pre-squash-kept already exists"))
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
		// A kept copy left by an earlier failure stops the swap before main moves.
		{"kept copy already exists", keptLeft, verified, swapInPlaceStatements[:8]},
		{"main-pre-squash tip not a hash", swapInPlaceFake(swapped, "not-a-hash", "0"), verified, swapInPlaceStatements[:10]},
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
	want := append(slices.Clone(swapInPlaceStatements), tail, windowDiffSQL(verified, oldTip), workingDiffCountSQL(swapped, "comments"), keptDropStatement)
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

// TestSwapInPlaceNeverDropsTheKeptCopyOnAFailure fails each statement after the
// kept copy, up to the drop itself: no delete of main-pre-squash-kept is sent,
// so the copy stays beside the old main.
func TestSwapInPlaceNeverDropsTheKeptCopyOnAFailure(t *testing.T) {
	t.Parallel()
	verified, swapped, oldTip := hash(verifiedCommit), hash(swappedCommit), hash(oldTipCommit)
	boom := errors.New("dolt refused the statement")
	tail := tailStatement(verified, oldTip)
	full := append(slices.Clone(swapInPlaceStatements), tail, windowDiffSQL(verified, oldTip), workingDiffCountSQL(swapped, "comments"), keptDropStatement)
	copied := slices.Index(full, keptCopyStatement)
	for i := copied + 1; i < len(full)-1; i++ {
		t.Run(fmt.Sprintf("after statement %d", i+1), func(t *testing.T) {
			t.Parallel()
			f := swapInPlaceFake(swapped, oldTip, "0")
			f.Respond(tail, tailRows(hash(tailFirst)))
			f.Respond(windowDiffSQL(verified, oldTip), single("table", "comments"))
			f.Respond(workingDiffCountSQL(swapped, "comments"), single("COUNT(*)", "1"))
			f.FailAt(i+1, boom)
			if _, err := SwapInPlace(context.Background(), f, verified); !errors.Is(err, boom) {
				t.Fatalf("SwapInPlace = %v, want the error of statement %d", err, i+1)
			}
			if slices.Contains(f.Statements(), keptDropStatement) {
				t.Errorf("statements = %q, want no delete of main-pre-squash-kept after the failure", f.Statements())
			}
		})
	}
}
