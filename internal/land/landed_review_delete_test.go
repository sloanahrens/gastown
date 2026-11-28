package land

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestLandedDeletesStoredReview: a landed bead's stored review is spent, so the
// landing deletes it. A refused merge and a failed read-back keep it; a failed
// delete is logged and the landing stays landed (gt-eq5nky).
func TestLandedDeletesStoredReview(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, deferred bool) (*landFixture, *Lander) {
		f := newLandFixture(t)
		l := f.lander()
		l.Ahead = TownAheadStore(f.town, "gastown")
		if err := l.Ahead.Put(aheadTestRecord(f.work.BeadID, f.work.Head)); err != nil {
			t.Fatalf("seeding the stored review: %v", err)
		}
		l.DeferBookkeeping = deferred
		return f, l
	}
	kept := func(t *testing.T, s *AheadStore, bead string) bool {
		_, ok, err := s.Get(bead)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		return ok
	}
	tests := []struct {
		name     string
		deferred bool
		merge    func(MergeRequest) error
		wantKept bool
	}{
		{name: "landed, bookkeeping off"},
		{name: "landed, bookkeeping deferred", deferred: true},
		{name: "a refused merge", wantKept: true, merge: func(MergeRequest) error {
			return &MergeRefusedError{Err: errors.New("405 not ready to be merged")}
		}},
		{name: "a failed read-back", wantKept: true, merge: func(MergeRequest) error { return nil }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, l := setup(t, tc.deferred)
			f.merger.fn = tc.merge
			_, err := l.Land(context.Background(), f.work)
			if tc.wantKept != (errors.As(err, new(*Rejection)) || errors.Is(err, ErrReadBack)) || !tc.wantKept && err != nil {
				t.Fatalf("Land = %v; want the %q outcome", err, tc.name)
			}
			if kept(t, l.Ahead, f.work.BeadID) != tc.wantKept {
				t.Errorf("record kept = %v; want %v", !tc.wantKept, tc.wantKept)
			}
		})
	}

	t.Run("a failed delete is logged and the landing stays landed", func(t *testing.T) {
		f, l := setup(t, false)
		l.Ahead.removeFile = func(string) error { return errors.New("remove denied") }
		var log strings.Builder
		l.Out = &log
		res, err := l.Land(context.Background(), f.work)
		if err != nil {
			t.Fatalf("Land: %v", err)
		}
		if res.LandedCommit == "" || f.originMain() != res.LandedCommit {
			t.Errorf("the pass did not report the landing: result %q, origin/main %q", res.LandedCommit, f.originMain())
		}
		if kept(t, l.Ahead, f.work.BeadID) {
			t.Error("the record is gone when the delete failed")
		}
		if !slices.ContainsFunc(strings.Split(log.String(), "\n"), func(s string) bool {
			return strings.Contains(s, f.work.BeadID) && strings.Contains(s, "remove denied")
		}) {
			t.Errorf("failed-delete log = %q; want one line naming %s and the error", log.String(), f.work.BeadID)
		}
	})
}
