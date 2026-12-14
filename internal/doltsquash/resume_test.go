package doltsquash

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
)

func logRows(msgs ...string) Rows {
	data := make([][]string, len(msgs))
	for i, m := range msgs {
		data[i] = []string{m}
	}
	return Rows{Columns: []string{"message"}, Data: data}
}

func resumeFake(merging string, log Rows, count string) *FakeExec {
	f := NewFakeExec()
	f.Respond("CALL DOLT_", Rows{})
	f.Respond("SELECT is_merging FROM dolt_merge_status", single("is_merging", merging))
	f.Respond(sqlCompactWorkLog, log)
	f.Respond("SELECT COUNT(*) FROM dolt_log('main') WHERE commit_hash", single("n", count))
	return f
}

func TestSquashMarkAbortsResetsThenReadsLog(t *testing.T) {
	t.Parallel()
	through, cut := hash(0x21), cutOf()
	msg := fmt.Sprintf("squash: history through %s cut %s", through, formatCut(cut))
	f := resumeFake("1", logRows("initial", msg), "1")
	got, ok, err := squashMark(context.Background(), &designStep{ex: f})
	if err != nil || !ok || got.Through != through || !got.Cut.Equal(cut) {
		t.Fatalf("squashMark = %+v, %v, %v", got, ok, err)
	}
	want := []string{
		"CALL DOLT_CHECKOUT('compact-work')", "SELECT is_merging FROM dolt_merge_status",
		"CALL DOLT_CHERRY_PICK('--abort')", "CALL DOLT_RESET('--hard')", sqlCompactWorkLog,
		fmt.Sprintf("SELECT COUNT(*) FROM dolt_log('main') WHERE commit_hash = %s", quoteLiteral(through)),
	}
	if sent := f.Statements(); !slices.Equal(sent, want) {
		t.Errorf("statements sent = %q, want %q", sent, want)
	}
}

func TestSquashMarkRefusalsAndNotResumableRows(t *testing.T) {
	t.Parallel()
	through := hash(0x21)
	good := fmt.Sprintf("squash: history through %s cut %s", through, formatCut(cutOf()))
	cases := []struct {
		name, merging string
		log           Rows
		count         string
		sent          int
		wantErr       bool
	}{
		{"no second row", "0", logRows("initial"), "1", 4, false},
		{"unparsable prefix", "0", logRows("initial", "not a squash message"), "1", 4, false},
		{"unparsable hash", "0", logRows("initial", "squash: history through short cut 2026-11-08 20:00:00"), "1", 4, false},
		{"unparsable cut", "0", logRows("initial", fmt.Sprintf("squash: history through %s cut yesterday", through)), "1", 4, false},
		{"hash absent from main", "0", logRows("initial", good), "0", 5, false},
		{"unknown merge status", "maybe", logRows("initial", good), "1", 2, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := resumeFake(tc.merging, tc.log, tc.count)
			_, ok, err := squashMark(context.Background(), &designStep{ex: f})
			if tc.wantErr && (err == nil || ok) {
				t.Fatalf("squashMark = ok %v, err %v; want an error", ok, err)
			}
			if !tc.wantErr && (err != nil || ok) {
				t.Fatalf("squashMark = ok %v, err %v; want not resumable", ok, err)
			}
			if sent := f.Statements(); len(sent) != tc.sent {
				t.Errorf("sent %d statements %q, want %d", len(sent), sent, tc.sent)
			}
		})
	}
}

func TestSquashMarkFailedStatementReturnsError(t *testing.T) {
	t.Parallel()
	through := hash(0x21)
	msg := fmt.Sprintf("squash: history through %s cut %s", through, formatCut(cutOf()))
	for n := 1; n <= 6; n++ {
		f := resumeFake("1", logRows("initial", msg), "1")
		f.FailAt(n, context.DeadlineExceeded)
		_, ok, err := squashMark(context.Background(), &designStep{ex: f})
		if !errors.Is(err, context.DeadlineExceeded) || ok || len(f.Statements()) != n {
			t.Errorf("statement %d: ok %v, err %v, sent %d; want DeadlineExceeded after %d", n, ok, err, len(f.Statements()), n)
		}
	}
}
