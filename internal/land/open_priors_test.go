package land

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"
)

// openPriorsFixture is the previous round's findings (gt-4r42bd).
var openPriorsFixture = []Finding{
	{ID: "u-major", Severity: "major", Path: "a.go", Line: 4, Title: "unresolved major", Detail: "the detail"},
	{ID: "r-critical", Severity: "Critical", Path: "b.go", Line: 9, Title: "regressed critical"},
	{ID: "resolved-major", Severity: "major", Title: "resolved major"},
	{ID: "u-minor", Severity: "minor", Title: "unresolved minor"},
}

// TestOpenPriorAppendsBlockingPriors: an unresolved major and a regressed
// critical are appended; a resolved major, an unresolved minor, an approve and
// a prior already a finding are not (gt-4r42bd).
func TestOpenPriorAppendsBlockingPriors(t *testing.T) {
	t.Parallel()
	v := Verdict{Verdict: VerdictRequestChanges, Findings: []Finding{{ID: "new", Severity: "info"}},
		PriorFindings: &PriorClassification{Unresolved: []string{"u-major", "u-minor"}, Regressed: []string{"r-critical"}}}
	want := []Finding{
		{ID: "new", Severity: "info"},
		{ID: "u-major", Severity: "major", Path: "a.go", Line: 4, Title: "unresolved major", Detail: "still open from the previous round: the detail"},
		{ID: "r-critical", Severity: "Critical", Path: "b.go", Line: 9, Title: "regressed critical", Detail: "still open from the previous round: "},
	}
	if got := openPriors(v, openPriorsFixture).Findings; !reflect.DeepEqual(got, want) {
		t.Fatalf("findings = %+v\nwant %+v", got, want)
	}
	approve := Verdict{Verdict: VerdictApprove, PriorFindings: &PriorClassification{Unresolved: []string{"u-major"}}}
	if got := openPriors(approve, openPriorsFixture).Findings; len(got) != 0 {
		t.Fatalf("an approve gained findings: %+v", got)
	}
	dup := Verdict{Verdict: VerdictRequestChanges, Findings: []Finding{{ID: "u-major", Severity: "major"}},
		PriorFindings: &PriorClassification{Unresolved: []string{"u-major"}}}
	if got := openPriors(dup, openPriorsFixture).Findings; len(got) != 1 {
		t.Fatalf("findings = %+v; want the one already there", got)
	}
}

// TestOpenPriorOMReviewerCarriesMajor: om exits 1 with only info findings and
// the prior major unresolved; the returned verdict carries the major.
func TestOpenPriorOMReviewerCarriesMajor(t *testing.T) {
	t.Parallel()
	const verdict = `{"score":0.5,"verdict":"request_changes","summary":"open","findings":[{"id":"n1","severity":"info"}],"prior_findings":{"unresolved":["u-major"]}}`
	r := OMReviewer{OutDir: t.TempDir(), run: fakeOM(t, verdict, 1, nil, new([]string))}
	v, err := r.reviewOnce(context.Background(), ReviewInput{Dir: t.TempDir(), Base: "aaa", Head: "bbb",
		PriorFindings: openPriorsFixture, Repo: baseRepo{omJSON: `{"threshold":0.8}`}})
	if err != nil {
		t.Fatalf("reviewOnce: %v", err)
	}
	if !slices.ContainsFunc(v.Findings, isOpenPriorMajor) {
		t.Fatalf("verdict findings = %+v; want the open prior major", v.Findings)
	}
}

// TestOpenPriorRejectionNoteGivesPriorBack: the note reject writes carries the
// open major, so priorReviewFindings hands it to the next round.
func TestOpenPriorRejectionNoteGivesPriorBack(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	v := openPriors(Verdict{Verdict: VerdictRequestChanges, Findings: []Finding{{ID: "n1", Severity: "info"}},
		PriorFindings: &PriorClassification{Unresolved: []string{"u-major"}}}, openPriorsFixture)
	rej := &Rejection{Kind: RejectReview, Rework: true, Reason: "om requested changes"}
	if err := f.lander().reject(context.Background(), f.bead(), f.work, rej, &v); err != rej {
		t.Fatalf("reject = %v; want the rejection", err)
	}
	if !slices.ContainsFunc(priorReviewFindings(f.bead().Notes), isOpenPriorMajor) {
		t.Fatalf("priorReviewFindings lost the open prior major")
	}
}

// TestOpenPriorReusedVerdictCarriesMajor: a stored request for changes with the
// prior major unresolved is reused with the major carried (gt-4r42bd).
func TestOpenPriorReusedVerdictCarriesMajor(t *testing.T) {
	t.Parallel()
	f, l, wt := keyFixture(t)
	store := TownAheadStore(f.town, "gastown")
	store.Now, l.Ahead = l.Now, store
	in := ReviewInput{Dir: f.workRoot, PriorFindings: openPriorsFixture}
	key, _, err := l.reviewKey(context.Background(), wt, wt, f.work, in, f.base, f.work.Head)
	if err != nil {
		t.Fatalf("reviewKey: %v", err)
	}
	rec := AheadRecord{Bead: key.Bead, Head: key.Head, PatchID: key.PatchID,
		OMVersion: key.OMVersion, OMConfigHash: key.OMConfigHash, InputDigest: key.InputDigest,
		Base: f.base, ReviewedAt: l.now().Add(-time.Minute), Outcome: aheadOutcomeVerdict,
		Verdict: Verdict{Verdict: VerdictRequestChanges, Score: 0.5, Findings: []Finding{{ID: "n1", Severity: "info"}},
			PriorFindings: &PriorClassification{Unresolved: []string{"u-major"}}}}
	if err := store.Put(rec); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, _, hit, err := l.reuseAhead(context.Background(), wt, wt, f.work, in, f.base, f.work.Head)
	if err != nil || !hit {
		t.Fatalf("reuseAhead hit = %v, err = %v; want a hit", hit, err)
	}
	if !slices.ContainsFunc(got.Verdict.Findings, isOpenPriorMajor) {
		t.Fatalf("reused findings = %+v; want the open prior major", got.Verdict.Findings)
	}
}

// isOpenPriorMajor matches the prior major by id and severity; a rejection note
// keeps neither Detail nor the path, so the match cannot require them.
func isOpenPriorMajor(f Finding) bool {
	return f.ID == "u-major" && f.Severity == "major"
}
