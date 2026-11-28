package land

import (
	"context"
	"testing"
	"time"
)

// TestVerdictReuseLandWiredLanderReuses pins the landing a daemon-wired Lander
// runs: the wiring gives it the review-ahead store and no reuse window, so a
// stored approve of any age is reused. A verdict is refused when something it
// was judged on moves, never because it is old (gt-jzke8q). A Lander that
// refused the record for its age would run om once, which turns the review
// count red.
func TestVerdictReuseLandWiredLanderReuses(t *testing.T) {
	t.Parallel()
	f, l, store, key := reuseLandSetup(t)
	if err := store.Put(reuseAskRecord(key, f.base, l.now().Add(-30*24*time.Hour))); err != nil {
		t.Fatalf("Put error = %v; want nil", err)
	}
	res, err := l.Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land error = %v; want nil", err)
	}
	if n := len(f.review.calls); n != 0 {
		t.Errorf("om ran %d time(s) with a stored approve reviewed 30 days earlier; want 0", n)
	}
	if res.Verdict.Verdict != VerdictApprove || res.Verdict.Version != stubOMVersion {
		t.Errorf("Land verdict = %+v; want the stored approve stamped with %s", res.Verdict, stubOMVersion)
	}
	if got := f.originMain(); got != res.LandedCommit {
		t.Errorf("origin/main = %s; want the landed commit %s", got, res.LandedCommit)
	}
}
