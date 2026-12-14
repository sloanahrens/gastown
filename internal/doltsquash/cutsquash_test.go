package doltsquash

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestSquashAtCutSendsTheCutCommit(t *testing.T) {
	t.Parallel()
	initial, at, cut := hash(9), hash(0x21), cutOf()
	f := cutFake(initial, cutRow(at, "2026-11-09 01:58:18.483"), "5")
	f.Respond("CALL DOLT_", Rows{})
	got, err := SquashAtCut(context.Background(), f, Before{Tip: hash(7)}, cut)
	if err != nil || got.At != at || got.Squashed != 5 {
		t.Fatalf("SquashAtCut = %+v, %v, want At=%s Squashed=5", got, err, at)
	}
	want := []string{
		fmt.Sprintf("CALL DOLT_BRANCH('compact-base', %s)", quoteLiteral(initial)),
		fmt.Sprintf("CALL DOLT_BRANCH('compact-work', %s)", quoteLiteral(at)),
		"CALL DOLT_CHECKOUT('compact-work')",
		"CALL DOLT_RESET('--soft', 'compact-base')",
		fmt.Sprintf("CALL DOLT_COMMIT('-A', '--date', '2026-11-09T01:58:18.483', '-m', 'squash: history through %s cut %s')", at, formatCut(cut)),
	}
	if sent := f.Statements(); len(sent) != 3+len(want) || !slices.Equal(sent[3:], want) {
		t.Errorf("statements sent = %q, want cutPoint's three then %q", sent, want)
	}
}
func TestSquashAtCutRefusalsSendNoBranch(t *testing.T) {
	t.Parallel()
	initial, at := hash(9), hash(0x21)
	badTip := cutFake(initial, cutRow(at, "2026-11-09 01:58:18.483"), "5")
	if _, err := SquashAtCut(context.Background(), badTip, Before{Tip: "short"}, cutOf()); err == nil || len(badTip.Statements()) != 0 {
		t.Errorf("bad tip: err = %v, sent %q, want an error and no statement", err, badTip.Statements())
	}
	refused := cutFake(initial, cutRow(initial, "2026-11-09 01:58:18.483"), "5")
	if _, err := SquashAtCut(context.Background(), refused, Before{Tip: hash(7)}, cutOf()); err == nil {
		t.Errorf("cutPoint refusal: SquashAtCut accepted, want an error")
	}
	if slices.ContainsFunc(refused.Statements(), func(s string) bool { return strings.Contains(s, "DOLT_BRANCH") }) {
		t.Errorf("cutPoint refusal: sent %q, want no DOLT_BRANCH", refused.Statements())
	}
}
func TestSquashAtCutFailedStatementStopsAtItsPosition(t *testing.T) {
	t.Parallel()
	initial, at := hash(9), hash(0x21)
	for n := 4; n <= 8; n++ {
		f := cutFake(initial, cutRow(at, "2026-11-09 01:58:18.483"), "5")
		f.Respond("CALL DOLT_", Rows{})
		f.FailAt(n, context.DeadlineExceeded)
		_, err := SquashAtCut(context.Background(), f, Before{Tip: hash(7)}, cutOf())
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), fmt.Sprintf("statement %d (", n)) || len(f.Statements()) != n {
			t.Errorf("statement %d: err = %v, sent %d, want DeadlineExceeded naming statement %d after %d", n, err, len(f.Statements()), n, n)
		}
	}
}
