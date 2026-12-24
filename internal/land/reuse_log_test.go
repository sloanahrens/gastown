package land

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestVerdictReuseSuffixForm(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cost time.Duration
		age  time.Duration
		want string
	}{
		{"minutes and seconds", 2*time.Minute + 31*time.Second, 14 * time.Minute, ", om reused (2m31s, 14m0s old)"},
		{"zero durations", 0, 0, ", om reused (0s, 0s old)"},
		{"negative age keeps its sign", time.Second, -5 * time.Minute, ", om reused (1s, -5m0s old)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := omReusedSuffix(tc.cost, tc.age); got != tc.want {
				t.Fatalf("omReusedSuffix = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestVerdictReuseSuffixFormStageLine(t *testing.T) {
	t.Parallel()
	noLoad := func() (float64, bool) { return 0, false }
	got := stageLine([]string{"gate 3s"}, 0, false, noLoad) + omReusedSuffix(2*time.Minute+31*time.Second, 14*time.Minute)
	want := "stages: gate 3s, om reused (2m31s, 14m0s old)"
	if got != want {
		t.Fatalf("stage line = %q, want %q", got, want)
	}
}

func TestVerdictReuseApplyBar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		in      Verdict
		bar     float64
		want    string
		wantSum string
	}{
		{"approve above the bar stays", Verdict{Verdict: VerdictApprove, Score: 0.9, Summary: "fine"}, 0.8, VerdictApprove, "fine"},
		{"approve at the bar stays", Verdict{Verdict: VerdictApprove, Score: 0.8, Summary: "fine"}, 0.8, VerdictApprove, "fine"},
		{"approve below the bar is request_changes", Verdict{Verdict: VerdictApprove, Score: 0.5, Summary: "fine"}, 0.8, VerdictRequestChanges, "score 0.50 is below the rig's .om.json threshold 0.80. fine"},
		{"request_changes is unchanged", Verdict{Verdict: VerdictRequestChanges, Score: 0.2, Summary: "no"}, 0.8, VerdictRequestChanges, "no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := applyBar(tc.in, tc.bar, false)
			if got.Verdict != tc.want || got.Summary != tc.wantSum {
				t.Fatalf("applyBar = %q %q, want %q %q", got.Verdict, got.Summary, tc.want, tc.wantSum)
			}
		})
	}
}

// TestVerdictReuseApplyBarMatchesReviewOnce is the drift pin: the same approve
// below the bar gives the same verdict and summary through reviewOnce, which
// applies the bar to a fresh om run, and through applyBar, which a reused
// verdict takes.
func TestVerdictReuseApplyBarMatchesReviewOnce(t *testing.T) {
	t.Parallel()
	var argv []string
	r := OMReviewer{OutDir: t.TempDir()}
	r.run = fakeOM(t, `{"score":0.5,"verdict":"approve","summary":"looks fine"}`, 0, nil, &argv)
	inline, err := reviewAt(context.Background(), r, `{"threshold": 0.8}`, "/wt", "a", "b")
	if err != nil {
		t.Fatal(err)
	}
	if inline.Verdict != VerdictRequestChanges {
		t.Fatalf("reviewOnce verdict = %q, want %q: the scenario is not below the bar", inline.Verdict, VerdictRequestChanges)
	}
	reused := applyBar(Verdict{Verdict: VerdictApprove, Score: 0.5, Summary: "looks fine"}, 0.8, false)
	if reused.Verdict != inline.Verdict || reused.Summary != inline.Summary {
		t.Fatalf("applyBar = %q %q, reviewOnce = %q %q", reused.Verdict, reused.Summary, inline.Verdict, inline.Summary)
	}
}

// TestApplyBarRework: a rework round keeps an approve below the bar when every
// finding is minor or info; a major, critical or unknown severity refuses it
// (gt-fez0de).
func TestApplyBarRework(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		rework   bool
		findings []Finding
		want     string
	}{
		{"rework, minors and info stay approve", true, []Finding{{Severity: "minor"}, {Severity: "info"}}, VerdictApprove},
		{"rework, a major is request_changes", true, []Finding{{Severity: "minor"}, {Severity: "major"}}, VerdictRequestChanges},
		{"rework, a critical is request_changes", true, []Finding{{Severity: "critical"}}, VerdictRequestChanges},
		{"rework, an unknown severity is request_changes", true, []Finding{{Severity: "blocker"}}, VerdictRequestChanges},
		{"first round, minors only is request_changes", false, []Finding{{Severity: "minor"}}, VerdictRequestChanges},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := applyBar(Verdict{Verdict: VerdictApprove, Score: 0.5, Findings: tc.findings, Rework: tc.rework}, 0.8, false).Verdict; got != tc.want {
				t.Fatalf("applyBar verdict = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestVerdictReuseReworkBar: a rework round is judged the same fresh
// (reviewOnce) and reused (reuseAhead); a stored verdict without Rework is
// judged by the ordinary bar even with prior findings in the input, and one
// with Rework stays an approval through the store (gt-fez0de).
func TestVerdictReuseReworkBar(t *testing.T) {
	t.Parallel()
	prior := []Finding{{ID: "f-3c4d", Severity: "major", Title: "the retry runs on a canceled context"}}
	for _, tc := range []struct {
		name         string
		storedRework bool
		fresh        bool
		findings     []Finding
		want         string
	}{
		{"rework, minors and info stay approve", true, true, []Finding{{Severity: "minor"}, {Severity: "info"}}, VerdictApprove},
		{"rework, a major is request_changes", true, true, []Finding{{Severity: "major"}}, VerdictRequestChanges},
		{"stored without Rework, prior findings in the input, ordinary bar", false, false, []Finding{{Severity: "minor"}}, VerdictRequestChanges},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.fresh {
				body, err := json.Marshal(tc.findings)
				if err != nil {
					t.Fatal(err)
				}
				r := OMReviewer{OutDir: t.TempDir(), run: fakeOM(t, `{"score":0.5,"verdict":"approve","summary":"looks fine","findings":`+string(body)+`}`, 0, nil, new([]string))}
				fresh, err := r.reviewOnce(context.Background(), ReviewInput{Dir: t.TempDir(), Base: "aaa", Head: "bbb",
					PriorFindings: prior, Repo: baseRepo{omJSON: `{"threshold":0.8}`}})
				if err != nil || fresh.Verdict != tc.want || !fresh.Rework {
					t.Fatalf("fresh verdict = %q (Rework %v), %v; want %q, Rework true", fresh.Verdict, fresh.Rework, err, tc.want)
				}
			}
			f, l, wt := keyFixture(t)
			store := TownAheadStore(f.town, "gastown")
			store.Now, l.Ahead = l.Now, store
			in := ReviewInput{Dir: f.workRoot, PriorFindings: prior}
			key, _, err := l.reviewKey(context.Background(), wt, wt, f.work, in, f.base, f.work.Head)
			if err != nil {
				t.Fatalf("reviewKey: %v", err)
			}
			rec := AheadRecord{Bead: key.Bead, Head: key.Head, PatchID: key.PatchID, OMVersion: key.OMVersion,
				OMConfigHash: key.OMConfigHash, InputDigest: key.InputDigest, Base: f.base, Outcome: aheadOutcomeVerdict,
				ReviewedAt: l.now().Add(-time.Minute),
				Verdict:    Verdict{Verdict: VerdictApprove, Score: 0.5, Findings: tc.findings, Rework: tc.storedRework}}
			if err := store.Put(rec); err != nil {
				t.Fatalf("Put: %v", err)
			}
			stored, ok, err := store.Get(key.Bead)
			if err != nil || !ok || stored.Verdict.Rework != tc.storedRework {
				t.Fatalf("stored Rework = %v (ok %v, err %v); want %v", stored.Verdict.Rework, ok, err, tc.storedRework)
			}
			reused, _, hit, err := l.reuseAhead(context.Background(), wt, wt, f.work, in, f.base, f.work.Head)
			if err != nil || !hit || reused.Verdict.Verdict != tc.want {
				t.Fatalf("reused verdict = %q (hit %v, err %v); want %q", reused.Verdict.Verdict, hit, err, tc.want)
			}
		})
	}
}

// TestReviewOnceColdWhenPriorFindingsWriteFails: a round whose prior findings
// file cannot be written is reviewed cold: no --prior-findings, Rework false,
// and the ordinary bar refuses a below-bar minors-only approval (gt-fez0de).
func TestReviewOnceColdWhenPriorFindingsWriteFails(t *testing.T) {
	t.Parallel()
	var argv []string
	r := OMReviewer{OutDir: t.TempDir(), run: fakeOM(t, `{"score":0.5,"verdict":"approve","summary":"looks fine","findings":[{"severity":"minor"}],"rework":true}`, 0, nil, &argv)}
	r.priorFindingsWriter = func(ReviewInput) (string, error) { return "", errors.New("no space left on device") }
	v, err := r.reviewOnce(context.Background(), ReviewInput{Dir: t.TempDir(), Base: "aaa", Head: "bbb",
		PriorFindings: []Finding{{ID: "f-3c4d", Severity: "major", Title: "the retry runs on a canceled context"}},
		Repo:          baseRepo{omJSON: `{"threshold":0.8}`}})
	if err != nil {
		t.Fatalf("reviewOnce: %v", err)
	}
	if v.Verdict != VerdictRequestChanges || v.Rework {
		t.Fatalf("verdict = %q, Rework = %v; want %q, false", v.Verdict, v.Rework, VerdictRequestChanges)
	}
	for _, a := range argv {
		if a == "--prior-findings" {
			t.Fatalf("argv = %v carries --prior-findings though the findings file was not written", argv)
		}
	}
}

// Reused-verdict fixture: the merged head the landing records differs from the
// head the stored review ran at, so a comment that names the wrong head fails.
const (
	reusedMergedHead   = "feedface12345678"
	reusedReviewedHead = "1111222233334444"
	reusedBase         = "abcdef0123456789"
)

// reusedRecord is a stored review of reusedReviewedHead on reusedBase, made 14
// minutes before now.
func reusedRecord(now time.Time) AheadRecord {
	return AheadRecord{Bead: "gt-eyzgl6", Head: reusedReviewedHead, Base: reusedBase, ReviewedAt: now.Add(-14 * time.Minute)}
}

// TestVerdictReuseCommentKeepsHeadMarker: the comment a reused verdict leaves is
// recognized by the verdict-comment check, so a second call writes nothing
// (gt-eyzgl6).
func TestVerdictReuseCommentKeepsHeadMarker(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l, w := f.lander(), f.work
	beads := &commentBeads{Fake: f.bd}
	l.Beads = beads
	w.CandidateHead = reusedMergedHead
	v := Verdict{Verdict: VerdictApprove, Score: 0.92}
	rec := reusedRecord(l.now())
	l.commentReused(w, v, rec)
	l.commentReused(w, v, rec)
	comments := f.beadComments()
	if len(comments) != 1 {
		t.Fatalf("%d comments after two reuses of one verdict; want one", len(comments))
	}
	if !verdictCommented(comments, verdictCommentHead(w.CandidateHead), "om approve ") {
		t.Errorf("comment %q is not recognized by the verdict-comment check", comments[0].Text)
	}
	if beads.calls != 1 {
		t.Errorf("AddComment calls = %d; want one write", beads.calls)
	}
}

// TestVerdictReuseCommentNamesBaseAndAge: the comment names the verdict and its
// score, the landing's merged head, the reviewed base and how long ago the
// verdict was stored, in the stage line's duration form. A stored verdict dated
// after the landing's clock keeps its sign (gt-eyzgl6).
func TestVerdictReuseCommentNamesBaseAndAge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		v              Verdict
		reviewedOffset time.Duration // ReviewedAt, from the landing's clock
		want           string
	}{
		{"an approve, 14 minutes old", Verdict{Verdict: VerdictApprove, Score: 0.92}, -14 * time.Minute,
			"om approve 0.92 [head feedface] (reused from abcdef01, 14m0s old)"},
		{"a request for changes names its own word", Verdict{Verdict: VerdictRequestChanges, Score: 0.4}, -14 * time.Minute,
			"om request_changes 0.40 [head feedface] (reused from abcdef01, 14m0s old)"},
		{"a review stored after the landing's clock keeps its sign", Verdict{Verdict: VerdictApprove, Score: 0.92}, 5 * time.Minute,
			"om approve 0.92 [head feedface] (reused from abcdef01, -5m0s old)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			l, w := f.lander(), f.work
			l.Beads = &commentBeads{Fake: f.bd}
			w.CandidateHead = reusedMergedHead
			rec := reusedRecord(l.now())
			rec.ReviewedAt = l.now().Add(tc.reviewedOffset)
			l.commentReused(w, tc.v, rec)
			comments := f.beadComments()
			if len(comments) != 1 || comments[0].Text != tc.want {
				t.Fatalf("comments = %+v; want the one comment %q", comments, tc.want)
			}
		})
	}
}

// TestVerdictReuseCommentRefusesIncompleteInput: a reused verdict with no merged
// head, no reviewed base or no review time would name something that is not
// there, so it writes nothing and logs the refusal (gt-eyzgl6).
func TestVerdictReuseCommentRefusesIncompleteInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		head   string
		mutate func(*AheadRecord)
	}{
		{"no merged head", "", func(*AheadRecord) {}},
		{"no reviewed base", reusedMergedHead, func(r *AheadRecord) { r.Base = "" }},
		{"no review time", reusedMergedHead, func(r *AheadRecord) { r.ReviewedAt = time.Time{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			l, w := f.lander(), f.work
			beads := &commentBeads{Fake: f.bd}
			l.Beads = beads
			var log strings.Builder
			l.Out = &log
			w.CandidateHead = tc.head
			rec := reusedRecord(l.now())
			tc.mutate(&rec)
			l.commentReused(w, Verdict{Verdict: VerdictApprove, Score: 0.92}, rec)
			if beads.calls != 0 || len(f.beadComments()) != 0 {
				t.Errorf("AddComment calls = %d, comments = %d; want the refusal to write nothing", beads.calls, len(f.beadComments()))
			}
			if !strings.Contains(log.String(), "is not commented") {
				t.Errorf("log = %q; want the refusal logged", log.String())
			}
		})
	}
}

// TestVerdictReuseCommentQueuesAFailedWrite: a reused verdict's comment is tried
// once; one whose write fails is logged and queued under the merged head's
// marker, holding the reused text, for a later pass (gt-eyzgl6).
func TestVerdictReuseCommentQueuesAFailedWrite(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l, w := f.lander(), f.work
	beads := &commentBeads{Fake: f.bd, flaky: 1}
	l.Beads = beads
	q := queueAt(t, false)
	l.Records = &q
	var log strings.Builder
	l.Out = &log
	w.CandidateHead = reusedMergedHead
	l.commentReused(w, Verdict{Verdict: VerdictApprove, Score: 0.92}, reusedRecord(l.now()))
	if beads.calls != 1 {
		t.Errorf("AddComment calls = %d; want one try", beads.calls)
	}
	if !strings.Contains(log.String(), "could not comment the reused om verdict") {
		t.Errorf("log = %q; want the failed write named", log.String())
	}
	got, err := q.Pending()
	key := verdictCommentHead(w.CandidateHead)
	if err != nil || len(got) != 1 || got[0].Kind != RecordKindComment || got[0].Key != key {
		t.Fatalf("Pending = %+v, %v; want one comment keyed by %q", got, err, key)
	}
	if want := "om approve 0.92 [head feedface] (reused from abcdef01, 14m0s old)"; got[0].Text != want {
		t.Errorf("queued text = %q; want %q", got[0].Text, want)
	}
}
