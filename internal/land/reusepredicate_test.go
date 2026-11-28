package land

import (
	"errors"
	"testing"
	"time"
)

const (
	reuseTestHead = "ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12"
)

// reuseTestNow is the instant the predicate is asked at; the record was reviewed a minute before.
func reuseTestNow() time.Time {
	return time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
}

// reuseTestRecord is a record whose six key fields all hold a value.
func reuseTestRecord() AheadRecord {
	return AheadRecord{
		Bead: "gt-abc", Head: reuseTestHead, PatchID: "patch-1", OMVersion: "om 1.2.3",
		OMConfigHash: "cfg-hash", InputDigest: "digest", ReviewedAt: reuseTestNow().Add(-time.Minute),
	}
}

// reuseTestKey is the key a record from reuseTestRecord matches.
func reuseTestKey() ReviewKey {
	return ReviewKey{
		Bead: "gt-abc", Head: reuseTestHead, PatchID: "patch-1", OMVersion: "om 1.2.3",
		OMConfigHash: "cfg-hash", InputDigest: "digest",
	}
}

// TestVerdictReusePredicate: one row per key field where the current key differs
// and where both sides are empty, and an all-equal row that is reusable.
func TestVerdictReusePredicate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		edit func(rec *AheadRecord, cur *ReviewKey)
		want string
	}{
		{"Bead differs", func(_ *AheadRecord, c *ReviewKey) { c.Bead = "gt-other" }, missKeyPrefix + "Bead"},
		{"Head differs", func(_ *AheadRecord, c *ReviewKey) { c.Head = "cd34cd34cd34cd34cd34cd34cd34cd34cd34cd34" }, missKeyPrefix + "Head"},
		{"PatchID differs", func(_ *AheadRecord, c *ReviewKey) { c.PatchID = "patch-2" }, missKeyPrefix + "PatchID"},
		{"OMVersion differs", func(_ *AheadRecord, c *ReviewKey) { c.OMVersion = "om 1.2.4" }, missKeyPrefix + "OMVersion"},
		{"OMConfigHash differs", func(_ *AheadRecord, c *ReviewKey) { c.OMConfigHash = "cfg-other" }, missKeyPrefix + "OMConfigHash"},
		{"InputDigest differs", func(_ *AheadRecord, c *ReviewKey) { c.InputDigest = "digest-2" }, missKeyPrefix + "InputDigest"},
		{"Bead empty", func(r *AheadRecord, c *ReviewKey) { r.Bead, c.Bead = "", "" }, missKeyPrefix + "Bead"},
		{"Head empty", func(r *AheadRecord, c *ReviewKey) { r.Head, c.Head = "", "" }, missKeyPrefix + "Head"},
		{"PatchID empty", func(r *AheadRecord, c *ReviewKey) { r.PatchID, c.PatchID = "", "" }, missKeyPrefix + "PatchID"},
		{"OMVersion empty", func(r *AheadRecord, c *ReviewKey) { r.OMVersion, c.OMVersion = "", "" }, missKeyPrefix + "OMVersion"},
		{"OMConfigHash empty", func(r *AheadRecord, c *ReviewKey) { r.OMConfigHash, c.OMConfigHash = "", "" }, missKeyPrefix + "OMConfigHash"},
		{"InputDigest empty", func(r *AheadRecord, c *ReviewKey) { r.InputDigest, c.InputDigest = "", "" }, missKeyPrefix + "InputDigest"},
		{"all equal", func(_ *AheadRecord, _ *ReviewKey) {}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, cur := reuseTestRecord(), reuseTestKey()
			tc.edit(&rec, &cur)
			if got := ReuseMiss(nil, rec, cur, "", nil, reuseTestNow()); got != tc.want {
				t.Errorf("ReuseMiss = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestVerdictReusePredicateUnusableVersion: an om version that is unknown or dev is a miss,
// and a real version is reusable. An empty version is caught by the key check first.
func TestVerdictReusePredicateUnusableVersion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		version string
		want    string
	}{
		{"empty version", "", missKeyPrefix + "OMVersion"},
		{"unknown version", "unknown", missVersion},
		{"dev version", "dev", missVersion},
		{"real version", "om 1.2.3", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, cur := reuseTestRecord(), reuseTestKey()
			rec.OMVersion, cur.OMVersion = tc.version, tc.version
			if got := ReuseMiss(nil, rec, cur, "", nil, reuseTestNow()); got != tc.want {
				t.Errorf("ReuseMiss = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestVerdictReusePredicateAge: a record's age is no reason to refuse it. One
// reviewed 30 days earlier that matches the key, on an ancestor base with no
// overlap, is reused (gt-81wlri). An age check that refuses it turns this red.
func TestVerdictReusePredicateAge(t *testing.T) {
	t.Parallel()
	rec, cur := reuseTestRecord(), reuseTestKey()
	rec.ReviewedAt = reuseTestNow().Add(-30 * 24 * time.Hour)
	rec.Base = "old-base"
	g := &diffRepo{}
	if got := ReuseMiss(g, rec, cur, "new-base", nil, reuseTestNow()); got != "" {
		t.Errorf("ReuseMiss = %q, want a record reviewed 30 days earlier to be reused", got)
	}
}

// TestVerdictReusePredicateUndated: a record with no review time is refused as
// "undated" by its own check, before the future check: a zero date is neither
// old nor future, so without that check it would be reused (gt-81wlri). Removing
// the zero check turns this red with a reuse.
func TestVerdictReusePredicateUndated(t *testing.T) {
	t.Parallel()
	rec, cur := reuseTestRecord(), reuseTestKey()
	rec.ReviewedAt = time.Time{}
	if got := ReuseMiss(nil, rec, cur, "", nil, reuseTestNow()); got != missUndated {
		t.Errorf("ReuseMiss = %q, want %q for a record with no ReviewedAt", got, missUndated)
	}
}

// TestVerdictReusePredicateFutureDated: a record dated after now is a miss, and one
// dated exactly now is reusable.
func TestVerdictReusePredicateFutureDated(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		reviewedAt time.Time
		want       string
	}{
		{"reviewed exactly now", reuseTestNow(), ""},
		{"reviewed one nanosecond in the future", reuseTestNow().Add(time.Nanosecond), missFuture},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, cur := reuseTestRecord(), reuseTestKey()
			rec.ReviewedAt = tc.reviewedAt
			if got := ReuseMiss(nil, rec, cur, "", nil, reuseTestNow()); got != tc.want {
				t.Errorf("ReuseMiss = %q, want %q", got, tc.want)
			}
		})
	}
}

// ancestorRepo is a Repo that answers IsAncestor and records its arguments. The
// other methods come from the nil embedded Repo, so a predicate that calls one panics.
type ancestorRepo struct {
	Repo
	ancestor   bool
	err        error
	calls      int
	from, into string
}

func (r *ancestorRepo) IsAncestor(ancestor, descendant string) (bool, error) {
	r.calls++
	r.from, r.into = ancestor, descendant
	return r.ancestor, r.err
}

// DiffNameOnly names no path: the ancestor rows pass no touched paths, so the
// overlap check has nothing to find.
func (r *ancestorRepo) DiffNameOnly(_, _ string) ([]string, error) { return nil, nil }

// TestVerdictReusePredicateVetoNotAncestor: a record on another base is reusable only when
// that base is an ancestor of the target, and it is asked as IsAncestor(recorded base, target).
// A record on the same base is reusable with no git call.
func TestVerdictReusePredicateVetoNotAncestor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		recBase  string
		base     string
		ancestor bool
		want     string
		calls    int
	}{
		{"not an ancestor", "old-base", "new-base", false, missBaseNotAncestor, 1},
		{"an ancestor", "old-base", "new-base", true, "", 1},
		{"same base", "same-base", "same-base", false, "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, cur := reuseTestRecord(), reuseTestKey()
			rec.Base = tc.recBase
			g := &ancestorRepo{ancestor: tc.ancestor}
			if got := ReuseMiss(g, rec, cur, tc.base, nil, reuseTestNow()); got != tc.want {
				t.Errorf("ReuseMiss = %q, want %q", got, tc.want)
			}
			if g.calls != tc.calls {
				t.Fatalf("IsAncestor calls = %d, want %d", g.calls, tc.calls)
			}
			if tc.calls == 1 && (g.from != tc.recBase || g.into != tc.base) {
				t.Errorf("IsAncestor(%q, %q), want IsAncestor(%q, %q)", g.from, g.into, tc.recBase, tc.base)
			}
		})
	}
}

// TestVerdictReusePredicateAncestorReadFails: an IsAncestor error is a miss, even when the
// call also returns true, so a failed read never reads as an ancestor.
func TestVerdictReusePredicateAncestorReadFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		ancestor bool
	}{
		{"error with ancestor reported true", true},
		{"error with ancestor reported false", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, cur := reuseTestRecord(), reuseTestKey()
			rec.Base = "old-base"
			g := &ancestorRepo{ancestor: tc.ancestor, err: errors.New("ancestry unreadable")}
			if got := ReuseMiss(g, rec, cur, "new-base", nil, reuseTestNow()); got != missBaseUnreadable {
				t.Errorf("ReuseMiss = %q, want %q", got, missBaseUnreadable)
			}
		})
	}
}

// diffRepo is a Repo that reports every base as an ancestor, answers DiffNameOnly
// with the paths and error it was built with, and records the range it was asked about.
type diffRepo struct {
	Repo
	paths      []string
	err        error
	from, into string
}

func (r *diffRepo) IsAncestor(_, _ string) (bool, error) { return true, nil }

func (r *diffRepo) DiffNameOnly(base, head string) ([]string, error) {
	r.from, r.into = base, head
	return r.paths, r.err
}

// TestVerdictReusePredicateVetoOverlap: a review on another base is a miss when main has
// changed a touched path since that base, and the reason names that path. It is reusable
// when main changed only other paths, or when nothing is touched. The diff is asked as
// DiffNameOnly(recorded base, target).
func TestVerdictReusePredicateVetoOverlap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		touched []string
		changed []string
		want    string
	}{
		{"main changed a touched file", []string{"a.go", "b.go"}, []string{"c.go", "b.go"}, missOverlapPrefix + "b.go"},
		{"two touched files changed name the first in git order", []string{"b.go", "a.go"}, []string{"a.go", "b.go"}, missOverlapPrefix + "a.go"},
		{"main changed only other files", []string{"a.go"}, []string{"c.go"}, ""},
		{"empty touched", nil, []string{"c.go"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, cur := reuseTestRecord(), reuseTestKey()
			rec.Base = "old-base"
			g := &diffRepo{paths: tc.changed}
			if got := ReuseMiss(g, rec, cur, "new-base", tc.touched, reuseTestNow()); got != tc.want {
				t.Errorf("ReuseMiss = %q, want %q", got, tc.want)
			}
			if g.from != "old-base" || g.into != "new-base" {
				t.Errorf("DiffNameOnly(%q, %q), want DiffNameOnly(%q, %q)", g.from, g.into, "old-base", "new-base")
			}
		})
	}
}

// TestVerdictReusePredicateVetoReadFails: a DiffNameOnly error is a miss, even when the paths
// it returns do not touch the change, so a failed read never reads as no overlap.
func TestVerdictReusePredicateVetoReadFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		paths []string
	}{
		{"error with no paths", nil},
		{"error with a path that does not overlap", []string{"c.go"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, cur := reuseTestRecord(), reuseTestKey()
			rec.Base = "old-base"
			g := &diffRepo{paths: tc.paths, err: errors.New("diff unreadable")}
			if got := ReuseMiss(g, rec, cur, "new-base", []string{"a.go"}, reuseTestNow()); got != missDiffUnreadable {
				t.Errorf("ReuseMiss = %q, want %q", got, missDiffUnreadable)
			}
		})
	}
}
