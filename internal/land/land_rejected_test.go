package land

import (
	"context"
	"strings"
	"testing"
)

// TestLanderReportsRejections: the Rejected hook hears each recorded refusal
// once, after its line is logged, with a copy that cannot change the landing;
// a landing reports nothing and a nil hook changes nothing (gt-oz5etx).
func TestLanderReportsRejections(t *testing.T) {
	t.Parallel()
	t.Run("a rejected landing reports its bead and kind", func(t *testing.T) {
		t.Parallel()
		f := newLandFixture(t)
		// main carries the branch's change: the landing is refused as empty.
		f.base = f.pushMain("b.txt", "work\n")
		var log strings.Builder
		var calls int
		var bead string
		var kind RejectionKind
		var logAtCall string
		l := f.lander()
		l.Out = &log
		l.Rejected = func(w Work, rej Rejection) {
			calls++
			bead, kind, logAtCall = w.BeadID, rej.Kind, log.String()
		}
		_, err := l.Land(context.Background(), f.work)
		f.assertRejected(t, err, RejectEmpty, LabelRework)
		if calls != 1 || bead != f.work.BeadID || kind != RejectEmpty {
			t.Errorf("hook called %d times with bead %q kind %q; want once with %q and %q",
				calls, bead, kind, f.work.BeadID, RejectEmpty)
		}
		if !strings.Contains(logAtCall, f.work.BeadID+": rejected (empty):") {
			t.Errorf("hook ran before the rejection line was logged; log at the call: %q", logAtCall)
		}
	})
	t.Run("the hook gets a copy it cannot change", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			kind   RejectionKind
			drive  func(*landFixture)
			want   string
			tamper func(*Rejection)
		}{
			{"findings", RejectReview, func(f *landFixture) {
				f.review.fn = func(string) (Verdict, error) {
					return Verdict{Verdict: VerdictRequestChanges, Score: 0.4, Findings: []Finding{{Path: "b.txt", Title: "keep me"}}}, nil
				}
			}, "keep me", func(rej *Rejection) { rej.Kind, rej.Reason, rej.Findings[0].Title = RejectGate, "tampered", "tampered" }},
			{"conflicting", RejectConflict, func(f *landFixture) { f.base = f.pushMain("b.txt", "main's b\n") }, "\nConflicting: b.txt", func(rej *Rejection) { rej.Conflicting[0] = "tampered" }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newLandFixture(t)
				tc.drive(f)
				l := f.lander()
				l.Rejected = func(_ Work, rej Rejection) { tc.tamper(&rej) }
				_, err := l.Land(context.Background(), f.work)
				f.assertRejected(t, err, tc.kind, LabelRework)
				if !strings.Contains(f.bead().Notes, tc.want) {
					t.Errorf("the hook's edit reached the note (want %q):\n%s", tc.want, f.bead().Notes)
				}
			})
		}
	})
	t.Run("a landing that lands reports nothing", func(t *testing.T) {
		t.Parallel()
		f := newLandFixture(t)
		l := f.lander()
		l.Rejected = func(Work, Rejection) { t.Error("a landing that landed reported a rejection") }
		if _, err := l.Land(context.Background(), f.work); err != nil {
			t.Fatalf("Land: %v", err)
		}
	})
	t.Run("a nil hook rejects as before", func(t *testing.T) {
		t.Parallel()
		f := newLandFixture(t)
		f.base = f.pushMain("b.txt", "work\n")
		_, err := f.lander().Land(context.Background(), f.work)
		f.assertRejected(t, err, RejectEmpty, LabelRework)
	})
}
