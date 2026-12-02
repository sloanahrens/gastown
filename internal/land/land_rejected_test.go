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
		f := newLandFixture(t)
		f.base = f.pushMain("b.txt", "work\n")
		l := f.lander()
		var reported bool
		l.Rejected = func(_ Work, rej Rejection) {
			reported = true
			rej.Kind, rej.Reason = RejectGate, "tampered"
		}
		_, err := l.Land(context.Background(), f.work)
		rej := f.assertRejected(t, err, RejectEmpty, LabelRework)
		if !reported || !strings.Contains(rej.Reason, "empty merge") {
			t.Errorf("hook reported %v, rejection reason %q; want one call and the copy's changes dropped",
				reported, rej.Reason)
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
