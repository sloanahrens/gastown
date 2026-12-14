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
	f.Respond(sqlSquashCommitLog, log)
	f.Respond("SELECT COUNT(*) FROM dolt_log('main') WHERE commit_hash", single("n", count))
	return f
}

var resumeHead = Rows{Columns: []string{"author_date", "message", "commit_order"}, Data: [][]string{{"2026-11-08 19:00:00", "pick one", "3"}}}

func resumePointFake(log, head Rows, count string, match Rows) *FakeExec {
	f := resumeFake("0", log, "1")
	f.Respond(sqlCompactWorkHead, head)
	f.Respond(sqlCompactRangeCount, single("n", count))
	f.Respond("SELECT commit_hash FROM dolt_log(", match)
	return f
}

func TestSquashMarkAbortsResetsThenReadsLog(t *testing.T) {
	t.Parallel()
	through, cut := hash(0x21), cutOf()
	msg := fmt.Sprintf("squash: history through %s cut %s", through, formatCut(cut))
	f := resumeFake("1", logRows(msg), "1")
	got, ok, err := squashMark(context.Background(), &designStep{ex: f})
	if err != nil || !ok || got.Through != through || !got.Cut.Equal(cut) {
		t.Fatalf("squashMark = %+v, %v, %v", got, ok, err)
	}
	want := []string{
		"CALL DOLT_CHECKOUT('compact-work')", "SELECT is_merging FROM dolt_merge_status",
		"CALL DOLT_CHERRY_PICK('--abort')", "CALL DOLT_RESET('--hard')", sqlSquashCommitLog,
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
		{"no row", "0", logRows(), "1", 4, false},
		{"unparsable prefix", "0", logRows("not a squash message"), "1", 4, false},
		{"unparsable hash", "0", logRows("squash: history through short cut 2026-11-08 20:00:00"), "1", 4, false},
		{"unparsable cut", "0", logRows(fmt.Sprintf("squash: history through %s cut yesterday", through)), "1", 4, false},
		{"hash absent from main", "0", logRows(good), "0", 5, false},
		{"unknown merge status", "maybe", logRows(good), "1", 2, true},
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
		f := resumeFake("1", logRows(msg), "1")
		f.FailAt(n, context.DeadlineExceeded)
		_, ok, err := squashMark(context.Background(), &designStep{ex: f})
		if !errors.Is(err, context.DeadlineExceeded) || ok || len(f.Statements()) != n {
			t.Errorf("statement %d: ok %v, err %v, sent %d; want DeadlineExceeded after %d", n, ok, err, len(f.Statements()), n)
		}
	}
}

func TestResumePointRows(t *testing.T) {
	t.Parallel()
	through, cut, picked := hash(0x21), cutOf(), hash(0x31)
	squash := fmt.Sprintf("squash: history through %s cut %s", through, formatCut(cut))
	const when, msg = "2026-11-08 19:00:00", "pick one"
	pickQuery := fmt.Sprintf("SELECT commit_hash FROM dolt_log(%s) WHERE author_date = %s AND message = %s", quoteLiteral(through+"..main"), quoteLiteral(when), quoteLiteral(msg))
	cases := []struct {
		name, last  string
		f           *FakeExec
		want        resume
		ok, wantErr bool
	}{
		{"squash commit alone", "", resumePointFake(logRows(squash), resumeHead, "1", single("commit_hash", picked)), resume{through, cut}, true, false},
		{"picks", pickQuery, resumePointFake(logRows(squash), resumeHead, "2", single("commit_hash", picked)), resume{picked, cut}, true, false},
		{"no main match", "", resumePointFake(logRows(squash), resumeHead, "2", Rows{Columns: []string{"commit_hash"}}), resume{}, false, false},
		{"two main matches", "", resumePointFake(logRows(squash), resumeHead, "2", Rows{Columns: []string{"commit_hash"}, Data: [][]string{{picked}, {hash(0x32)}}}), resume{}, false, false},
		{"bad main hash", "", resumePointFake(logRows(squash), resumeHead, "2", single("commit_hash", "short")), resume{}, false, true},
		{"squashMark not resumable", "", resumePointFake(logRows(), resumeHead, "1", single("commit_hash", picked)), resume{}, false, false},
		{"malformed head row", "", resumePointFake(logRows(squash), logRows("x"), "2", single("commit_hash", picked)), resume{}, false, true},
	}
	for _, tc := range cases {
		got, ok, err := resumePoint(context.Background(), &designStep{ex: tc.f})
		if sent := tc.f.Statements(); (err != nil) != tc.wantErr || ok != tc.ok || got.From != tc.want.From || !got.Cut.Equal(tc.want.Cut) || tc.last != "" && sent[len(sent)-1] != tc.last {
			t.Errorf("%s: resumePoint = %+v, %v, %v; want %+v, %v, err %v, last %q", tc.name, got, ok, err, tc.want, tc.ok, tc.wantErr, tc.last)
		}
	}
}

func TestResumePointFailedStatementReturnsError(t *testing.T) {
	t.Parallel()
	squash := fmt.Sprintf("squash: history through %s cut %s", hash(0x21), formatCut(cutOf()))
	for n := 1; n <= 8; n++ {
		f := resumePointFake(logRows(squash), resumeHead, "2", single("commit_hash", hash(0x31)))
		f.FailAt(n, context.DeadlineExceeded)
		if _, ok, err := resumePoint(context.Background(), &designStep{ex: f}); !errors.Is(err, context.DeadlineExceeded) || ok || len(f.Statements()) != n {
			t.Errorf("statement %d: ok %v, err %v, sent %d; want DeadlineExceeded after %d", n, ok, err, len(f.Statements()), n)
		}
	}
}
