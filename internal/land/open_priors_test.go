package land

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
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

// TestPriorFindingsReadResolved: the resolved ids om writes reach the verdict's
// classification, where settlePriors reads them.
func TestPriorFindingsReadResolved(t *testing.T) {
	t.Parallel()
	var v Verdict
	if err := json.Unmarshal([]byte(`{"score":0.9,"verdict":"approve","prior_findings":{"resolved":["a"]}}`), &v); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if v.PriorFindings == nil || !slices.Equal(v.PriorFindings.Resolved, []string{"a"}) {
		t.Fatalf("PriorFindings = %+v; want Resolved [a]", v.PriorFindings)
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

// TestOpenPriorFormatsOpenSince: a carried finding names the round it is still open from (gt-hz4n3j).
func TestOpenPriorFormatsOpenSince(t *testing.T) {
	t.Parallel()
	note := FormatRejectionNote(RejectionNote{Attempt: 3, Kind: string(RejectReview), Findings: []Finding{
		{ID: "u-major", Severity: "major", Path: "a.go", Line: 4, Title: "unresolved major", OpenSince: 2},
		{ID: "r-critical", Severity: "Critical", Path: "b.go", Line: 9, Title: "regressed critical", OpenSince: 2},
		{ID: "n-major", Severity: "major", Path: "c.go", Line: 1, Title: "new major"},
	}})
	want := []string{
		"- id:u-major sev:major a.go:4 — unresolved major (still open from round 2)",
		"- id:r-critical sev:Critical b.go:9 — regressed critical (still open from round 2)",
		"- id:n-major sev:major c.go:1 — new major",
	}
	if got := strings.Split(note, "\n")[4:]; !slices.Equal(got, want) {
		t.Fatalf("finding lines = %q\nwant %q", got, want)
	}
}

// TestOpenPriorCarriesOpenSinceAcrossRounds: a round-2 major still open in rounds 3 and 4 is named "round 2" once (gt-hz4n3j).
func TestOpenPriorCarriesOpenSinceAcrossRounds(t *testing.T) {
	t.Parallel()
	notes := FormatRejectionNote(RejectionNote{Attempt: 2, Kind: string(RejectReview), Findings: []Finding{{ID: "u-major", Severity: "major", Title: "unresolved major"}}})
	for attempt := 3; attempt <= 4; attempt++ {
		v := openPriors(Verdict{Verdict: VerdictRequestChanges, PriorFindings: &PriorClassification{Unresolved: []string{"u-major"}}}, priorReviewFindings(notes))
		note := FormatRejectionNote(RejectionNote{Attempt: attempt, Kind: string(RejectReview), Findings: v.Findings})
		if n := strings.Count(note, "(still open from round 2)"); n != 1 {
			t.Fatalf("attempt %d names round 2 %d times; want once:\n%s", attempt, n, note)
		}
		notes += "\n" + note
	}
}

// TestOpenPriorVerdictHoldingPriorTakesOpenSince: a stored verdict holding the carried finding takes its OpenSince, with no second finding (gt-hz4n3j).
func TestOpenPriorVerdictHoldingPriorTakesOpenSince(t *testing.T) {
	t.Parallel()
	v := openPriors(Verdict{Verdict: VerdictRequestChanges, Findings: []Finding{{ID: "u-major", Severity: "major"}}, PriorFindings: &PriorClassification{Unresolved: []string{"u-major"}}}, []Finding{{ID: "u-major", Severity: "major", OpenSince: 2}})
	if len(v.Findings) != 1 || v.Findings[0].OpenSince != 2 {
		t.Fatalf("findings = %+v; want the one stored finding at OpenSince 2", v.Findings)
	}
}

// TestOpenPriorParseKeepsOverflowTitle: a round that overflows an int stays in the title, with no OpenSince (gt-hz4n3j).
func TestOpenPriorParseKeepsOverflowTitle(t *testing.T) {
	t.Parallel()
	title := "unresolved major (still open from round 99999999999999999999)"
	rej, ok := ParseRejectionNote(FormatRejectionNote(RejectionNote{Attempt: 2, Kind: string(RejectReview), Findings: []Finding{{ID: "u-major", Severity: "major", Title: title}}}))
	if !ok || len(rej.Findings) != 1 || rej.Findings[0].Title != title || rej.Findings[0].OpenSince != 0 {
		t.Fatalf("parsed = %+v ok = %v; want the title kept and OpenSince 0", rej.Findings, ok)
	}
}
