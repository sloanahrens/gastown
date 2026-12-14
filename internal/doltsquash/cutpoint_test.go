package doltsquash

import (
	"context"
	"errors"
	"testing"
)

func cutRow(at, date string) Rows {
	return Rows{Columns: []string{"commit_hash", "author_date"}, Data: [][]string{{at, date}}}
}
func cutFake(initial string, row Rows, count string) *FakeExec {
	f := NewFakeExec()
	f.Respond("SELECT commit_hash FROM dolt_log('main')", single("commit_hash", initial))
	f.Respond("SELECT commit_hash, author_date", row)
	f.Respond("SELECT COUNT(*) FROM dolt_log('main') WHERE author_date", single("n", count))
	return f
}
func TestCutPointNamesTheCommitAtTheCut(t *testing.T) {
	t.Parallel()
	initial, at, date := hash(9), hash(0x21), "2026-11-08 19:59:59"
	f := cutFake(initial, cutRow(at, date), "5")
	if got, err := cutPoint(context.Background(), &designStep{ex: f}, cutOf()); err != nil || got.Initial != initial || got.At != at || got.AuthorDate != date || got.Squashed != 5 {
		t.Fatalf("cutPoint = %+v, err = %v, want initial=%s at=%s date=%s squashed=5", got, err, initial, at, date)
	}
	want := []string{sqlInitialCommit, "SELECT commit_hash, author_date FROM dolt_log('main') WHERE author_date <= '2026-11-08 20:00:00' ORDER BY commit_order DESC LIMIT 1", "SELECT COUNT(*) FROM dolt_log('main') WHERE author_date <= '2026-11-08 20:00:00' AND commit_hash <> " + quoteLiteral(initial)}
	if sent := f.Statements(); len(sent) != 3 || sent[0] != want[0] || sent[1] != want[1] || sent[2] != want[2] {
		t.Errorf("statements sent = %q, want %q", sent, want)
	}
}
func TestCutPointRefusalsAndFailedStatements(t *testing.T) {
	t.Parallel()
	initial, at, date := hash(9), hash(0x21), "2026-11-08 19:59:59"
	cases := []struct {
		name string
		f    *FakeExec
	}{
		{"no cut row", cutFake(initial, Rows{Columns: []string{"commit_hash", "author_date"}}, "5")},
		{"cut row is the initial commit", cutFake(initial, cutRow(initial, date), "5")},
		{"zero count", cutFake(initial, cutRow(at, date), "0")},
		{"malformed cut row", cutFake(initial, Rows{Columns: []string{"commit_hash"}, Data: [][]string{{at}}}, "5")},
		{"initial commit not a hash", cutFake("short", cutRow(at, date), "5")},
	}
	for _, tc := range cases {
		if _, err := cutPoint(context.Background(), &designStep{ex: tc.f}, cutOf()); err == nil {
			t.Errorf("cutPoint accepted %s, want an error", tc.name)
		}
	}
	for _, n := range []int{1, 2, 3} {
		f := cutFake(initial, cutRow(at, date), "5")
		f.FailAt(n, context.DeadlineExceeded)
		if _, err := cutPoint(context.Background(), &designStep{ex: f}, cutOf()); !errors.Is(err, context.DeadlineExceeded) || len(f.Statements()) != n {
			t.Errorf("statement %d: err = %v, sent %d statements, want %v and %d", n, err, len(f.Statements()), context.DeadlineExceeded, n)
		}
	}
}
