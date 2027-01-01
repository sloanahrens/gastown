package land

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// reuseAskRecord is the review-ahead record a stored review of key leaves, made
// at reviewedAt on base.
func reuseAskRecord(key ReviewKey, base string, reviewedAt time.Time) AheadRecord {
	return AheadRecord{
		Bead: key.Bead, Head: key.Head, PatchID: key.PatchID,
		OMVersion: key.OMVersion, OMConfigHash: key.OMConfigHash, InputDigest: key.InputDigest,
		Base: base, ReviewedAt: reviewedAt, Outcome: aheadOutcomeVerdict,
		Verdict: Verdict{Verdict: VerdictApprove, Score: 0.9},
	}
}

// reuseAskSetup gives the fixture's lander the review-ahead store its landings
// read, dated by the lander's clock, and returns the store and the key the
// fixture's work has now.
func reuseAskSetup(t *testing.T, f *landFixture, l *Lander, wt Repo) (*AheadStore, ReviewKey) {
	t.Helper()
	store := TownAheadStore(f.town, "gastown")
	store.Now = l.Now
	l.Ahead = store
	key, _, err := l.reviewKey(context.Background(), wt, wt, f.work, ReviewInput{}, f.base, f.work.Head)
	if err != nil {
		t.Fatalf("reviewKey error = %v; want nil", err)
	}
	return store, key
}

// TestVerdictReuseAskHit: a stored approve whose record matches the work's key
// is reused, and the verdict comes back as it was stored.
func TestVerdictReuseAskHit(t *testing.T) {
	t.Parallel()
	f, l, wt := keyFixture(t)
	store, key := reuseAskSetup(t, f, l, wt)
	stored := reuseAskRecord(key, f.base, l.now().Add(-time.Minute))
	if err := store.Put(stored); err != nil {
		t.Fatalf("Put error = %v; want nil", err)
	}
	rec, got, hit, err := l.reuseAhead(context.Background(), wt, wt, f.work, ReviewInput{}, f.base, f.work.Head)
	if err != nil {
		t.Fatalf("reuseAhead error = %v; want nil", err)
	}
	if !hit {
		t.Fatal("reuseAhead hit = false; want true for a stored review matching the work's key")
	}
	if got != key {
		t.Errorf("reuseAhead key = %+v; want the work's key %+v", got, key)
	}
	if rec.Verdict.Verdict != VerdictApprove || rec.Verdict.Score != stored.Verdict.Score {
		t.Errorf("reuseAhead verdict = %+v; want the stored approve at score %.2f", rec.Verdict, stored.Verdict.Score)
	}
}

// reuseTouchedRepo is the repository a miss is read through when main moved:
// every recorded base is an ancestor of the target, and the diff since it names
// the path the fixture's work touches.
type reuseTouchedRepo struct{ Repo }

func (reuseTouchedRepo) IsAncestor(_, _ string) (bool, error) { return true, nil }

func (reuseTouchedRepo) DiffNameOnly(_, _ string) ([]string, error) { return []string{"b.txt"}, nil }

// TestVerdictReuseAskMisses: every answer other than a matching stored verdict
// is a miss. A corrupt record and a key that cannot be computed are errors, so
// the caller knows neither to reuse nor to delete, and each other row is hit
// false with a nil error. Ignoring ReuseMiss makes the another-head
// row a hit.
func TestVerdictReuseAskMisses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// edit changes the lander, the record to store when seed is set, and
		// the repository reuseAhead reads through.
		edit func(l *Lander, rec *AheadRecord, g *Repo)
		seed bool
		// wantErr: the answer is unknown; keyZero: no key could be computed.
		wantErr bool
		keyZero bool
	}{
		{
			name:    "nil Ahead",
			edit:    func(l *Lander, _ *AheadRecord, _ *Repo) { l.Ahead = nil },
			keyZero: true,
		},
		{
			name: "no record",
			edit: func(*Lander, *AheadRecord, *Repo) {},
		},
		{
			name: "another head",
			edit: func(_ *Lander, rec *AheadRecord, _ *Repo) { rec.Head = strings.Repeat("cd", 20) },
			seed: true,
		},
		{
			name: "main changed a touched file",
			edit: func(_ *Lander, rec *AheadRecord, g *Repo) {
				rec.Base = "older-base"
				*g = reuseTouchedRepo{Repo: *g}
			},
			seed: true,
		},
		{
			name: "corrupt record",
			edit: func(l *Lander, _ *AheadRecord, _ *Repo) {
				l.Ahead.readFile = func(string) ([]byte, error) { return []byte("{not a record"), nil }
			},
			wantErr: true,
		},
		{
			name: "key error",
			edit: func(l *Lander, _ *AheadRecord, _ *Repo) {
				l.Reviewer = &fakeReviewer{fn: func(string) (Verdict, error) { return Verdict{}, nil }}
			},
			wantErr: true,
			keyZero: true,
		},
		{
			name: "conflict record",
			edit: func(_ *Lander, rec *AheadRecord, _ *Repo) {
				rec.Outcome, rec.Verdict = aheadOutcomeConflict, Verdict{}
			},
			seed: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, wt := keyFixture(t)
			store, key := reuseAskSetup(t, f, l, wt)
			rec := reuseAskRecord(key, f.base, l.now().Add(-time.Minute))
			g := Repo(wt)
			tc.edit(l, &rec, &g)
			if tc.seed {
				if err := store.Put(rec); err != nil {
					t.Fatalf("Put error = %v; want nil", err)
				}
			}
			_, gotKey, hit, err := l.reuseAhead(context.Background(), g, wt, f.work, ReviewInput{}, f.base, f.work.Head)
			if hit {
				t.Fatalf("reuseAhead hit = true; want false for %s", tc.name)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("reuseAhead error = %v; wantErr %v for %s", err, tc.wantErr, tc.name)
			}
			if tc.keyZero {
				if gotKey != (ReviewKey{}) {
					t.Errorf("reuseAhead key = %+v; want the zero key when none could be computed", gotKey)
				}
			} else if gotKey != key {
				t.Errorf("reuseAhead key = %+v; want the work's key %+v", gotKey, key)
			}
		})
	}
}

// barRepo is the repository the rig's .om.json is read through: every read of
// it returns text, and the read numbered failFrom (1-based; 0 for none) and
// every read after it fail. reviewKey reads the file twice, once for the bar and
// once for the config om is given, so failFrom 3 lets the key compute and fails
// the bar reuseAhead re-reads on a hit.
type barRepo struct {
	Repo
	text     string
	failFrom int
	reads    int
}

func (r *barRepo) ShowFileAtRev(ref, path string) (string, error) {
	if path != omConfigFile {
		return r.Repo.ShowFileAtRev(ref, path)
	}
	r.reads++
	if r.failFrom > 0 && r.reads >= r.failFrom {
		return "", errors.New("the bar is unreadable")
	}
	return r.text, nil
}

// TestVerdictReuseAskAppliesBar: a hit applies today's bar at base to the stored
// verdict, so an approve below a raised bar comes back as request_changes, an
// approve at the bar stays approve, and a bar that cannot be read makes the
// answer unknown: hit false with an error.
func TestVerdictReuseAskAppliesBar(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// text is the .om.json every read returns; failFrom is the read that fails.
		text        string
		failFrom    int
		wantHit     bool
		wantErr     bool
		wantVerdict string
	}{
		{name: "approve below a raised bar", text: `{"threshold":0.95}`, wantHit: true, wantVerdict: VerdictRequestChanges},
		{name: "approve at the bar stays approve", text: `{"threshold":0.9}`, wantHit: true, wantVerdict: VerdictApprove},
		{name: "unreadable bar", text: keyOMConfig, failFrom: 3, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, wt := keyFixture(t)
			store, _ := reuseAskSetup(t, f, l, wt)
			// The record is keyed through the same text the lookup reads, so the
			// key matches and the only thing the row varies is the bar.
			key, _, err := l.reviewKey(context.Background(), &barRepo{Repo: wt, text: tc.text}, wt, f.work, ReviewInput{}, f.base, f.work.Head)
			if err != nil {
				t.Fatalf("reviewKey error = %v; want nil", err)
			}
			if err := store.Put(reuseAskRecord(key, f.base, l.now().Add(-time.Minute))); err != nil {
				t.Fatalf("Put error = %v; want nil", err)
			}
			g := &barRepo{Repo: wt, text: tc.text, failFrom: tc.failFrom}
			rec, _, hit, err := l.reuseAhead(context.Background(), g, wt, f.work, ReviewInput{}, f.base, f.work.Head)
			if (err != nil) != tc.wantErr {
				t.Fatalf("reuseAhead error = %v; wantErr %v", err, tc.wantErr)
			}
			if hit != tc.wantHit {
				t.Fatalf("reuseAhead hit = %v; want %v", hit, tc.wantHit)
			}
			if tc.wantHit && rec.Verdict.Verdict != tc.wantVerdict {
				t.Errorf("reuseAhead verdict = %+v; want %s", rec.Verdict, tc.wantVerdict)
			}
		})
	}
}

// TestVerdictReuseAskLogsTheReason: every miss that had a record and every error
// logs exactly one line through l.Out naming the bead and the reason. A missing
// record and a nil Ahead log nothing.
func TestVerdictReuseAskLogsTheReason(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		edit func(l *Lander, rec *AheadRecord, g *Repo)
		seed bool
		// want is the line's text after the bead id; "" means no line at all.
		want string
	}{
		{
			name: "nil Ahead",
			edit: func(l *Lander, _ *AheadRecord, _ *Repo) { l.Ahead = nil },
		},
		{
			name: "no record",
			edit: func(*Lander, *AheadRecord, *Repo) {},
		},
		{
			name: "another head",
			edit: func(_ *Lander, rec *AheadRecord, _ *Repo) { rec.Head = strings.Repeat("cd", 20) },
			seed: true,
			want: ": the stored review is not reused: key:Head",
		},
		{
			name: "main changed a touched file",
			edit: func(_ *Lander, rec *AheadRecord, g *Repo) {
				rec.Base = "older-base"
				*g = reuseTouchedRepo{Repo: *g}
			},
			seed: true,
			want: ": the stored review is not reused: overlap:b.txt",
		},
		{
			name: "conflict record",
			edit: func(_ *Lander, rec *AheadRecord, _ *Repo) {
				rec.Outcome, rec.Verdict = aheadOutcomeConflict, Verdict{}
			},
			seed: true,
			want: ": the stored review is not reused: the record is a merge conflict, not a verdict",
		},
		{
			name: "corrupt record",
			edit: func(l *Lander, _ *AheadRecord, _ *Repo) {
				l.Ahead.readFile = func(string) ([]byte, error) { return []byte("{not a record"), nil }
			},
			want: ": the stored review is not reused: the record could not be read (",
		},
		{
			name: "key error",
			edit: func(l *Lander, _ *AheadRecord, _ *Repo) {
				l.Reviewer = &fakeReviewer{fn: func(string) (Verdict, error) { return Verdict{}, nil }}
			},
			want: ": the stored review is not reused: the review key could not be computed (",
		},
		{
			name: "unreadable bar",
			edit: func(_ *Lander, _ *AheadRecord, g *Repo) {
				*g = &barRepo{Repo: *g, text: keyOMConfig, failFrom: 3}
			},
			seed: true,
			want: ": the stored review is not reused: the rig's bar at ",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, wt := keyFixture(t)
			store, key := reuseAskSetup(t, f, l, wt)
			var out bytes.Buffer
			l.Out = &out
			rec := reuseAskRecord(key, f.base, l.now().Add(-time.Minute))
			g := Repo(wt)
			tc.edit(l, &rec, &g)
			if tc.seed {
				if err := store.Put(rec); err != nil {
					t.Fatalf("Put error = %v; want nil", err)
				}
			}
			_, _, hit, _ := l.reuseAhead(context.Background(), g, wt, f.work, ReviewInput{}, f.base, f.work.Head)
			if hit {
				t.Fatalf("reuseAhead hit = true; want a miss for %s", tc.name)
			}
			got := out.String()
			if tc.want == "" {
				if got != "" {
					t.Errorf("log = %q; want no line for %s", got, tc.name)
				}
				return
			}
			prefix := "[land] " + f.work.BeadID + tc.want
			if strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, prefix) {
				t.Errorf("log = %q; want one line starting %q", got, prefix)
			}
		})
	}
}

// reuseLandReviewer answers om's version probe and runs the fixture's fake
// review, so a test counts the reviews a landing runs.
type reuseLandReviewer struct {
	*fakeReviewer
	version string
}

func (r reuseLandReviewer) OMVersion(context.Context, ReviewInput) string { return r.version }

// reuseLandSetup is a landing whose om stage can reuse a stored review: the
// keyFixture's base and work, a review-ahead store the landing reads, and a
// reviewer that counts the reviews it runs. It also returns the review key the
// landing computes for its work.
func reuseLandSetup(t *testing.T) (*landFixture, *Lander, *AheadStore, ReviewKey) {
	t.Helper()
	f, l, wt := keyFixture(t)
	l.Reviewer = reuseLandReviewer{fakeReviewer: f.review, version: stubOMVersion}
	store := TownAheadStore(f.town, "gastown")
	store.Now = l.Now
	l.Ahead = store
	return f, l, store, reuseLandKey(t, f, l, wt)
}

// reuseLandKey is the review key the landing's om stage computes for f's work.
// The input is built the way the stage builds it, from the bead as it stands
// before the landing writes anything. The digest covers neither the merge
// commit nor the landing's directory. The fixture's work already sits on base,
// so the head's patch-id and changed paths are the merge's, and the head
// stands in for the merge.
func reuseLandKey(t *testing.T, f *landFixture, l *Lander, wt Repo) ReviewKey {
	t.Helper()
	issue := f.bead()
	op := l.operatorConfig(f.work.BeadID)
	accepted, _ := l.acceptedRisks(f.work.BeadID, op)
	in := BuildReviewInput(issue, l.beadComments(issue), op, accepted, l.roundsText(f.work.BeadID), f.base, f.work.Head, f.work.Branch, "", wt)
	key, _, err := l.reviewKey(context.Background(), wt, wt, f.work, in, f.base, f.work.Head)
	if err != nil {
		t.Fatalf("reviewKey error = %v; want nil", err)
	}
	return key
}

// TestVerdictReuseLandApproveSkipsOM: a landing whose work has a matching stored
// approve runs no om review, does not call UsageSink, and lands on the stored
// verdict stamped with the om its key names. Ignoring the hit runs
// one review, which turns the review count red.
func TestVerdictReuseLandApproveSkipsOM(t *testing.T) {
	t.Parallel()
	f, l, store, key := reuseLandSetup(t)
	if err := store.Put(reuseAskRecord(key, f.base, l.now().Add(-time.Minute))); err != nil {
		t.Fatalf("Put error = %v; want nil", err)
	}
	usages := 0
	l.UsageSink = func(context.Context, ReviewUsage) { usages++ }
	res, err := l.Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land error = %v; want nil", err)
	}
	if n := len(f.review.calls); n != 0 {
		t.Errorf("om ran %d time(s) with a matching stored approve; want 0", n)
	}
	if usages != 0 {
		t.Errorf("UsageSink was called %d time(s) on a reused verdict; want 0", usages)
	}
	if res.Verdict.Verdict != VerdictApprove || res.Verdict.Version != stubOMVersion {
		t.Errorf("Land verdict = %+v; want the stored approve stamped with %s", res.Verdict, stubOMVersion)
	}
	if got := f.originMain(); got != res.LandedCommit {
		t.Errorf("origin/main = %s; want the landed commit %s", got, res.LandedCommit)
	}
}

// TestVerdictReuseLandOldRecordSkipsOM: a stored approve reviewed 30 days
// earlier is reused on what it was judged on, not its age: the landing runs no
// om review, does not call UsageSink, and lands on the stored verdict stamped
// with the om its key names. Refusing the record by its age runs om
// once, which turns the review count red.
func TestVerdictReuseLandOldRecordSkipsOM(t *testing.T) {
	t.Parallel()
	f, l, store, key := reuseLandSetup(t)
	if err := store.Put(reuseAskRecord(key, f.base, l.now().Add(-30*24*time.Hour))); err != nil {
		t.Fatalf("Put error = %v; want nil", err)
	}
	usages := 0
	l.UsageSink = func(context.Context, ReviewUsage) { usages++ }
	res, err := l.Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land error = %v; want nil", err)
	}
	if n := len(f.review.calls); n != 0 {
		t.Errorf("om ran %d time(s) with a matching stored approve reviewed 30 days earlier; want 0", n)
	}
	if usages != 0 {
		t.Errorf("UsageSink was called %d time(s) on a reused verdict; want 0", usages)
	}
	if res.Verdict.Verdict != VerdictApprove || res.Verdict.Version != stubOMVersion {
		t.Errorf("Land verdict = %+v; want the stored approve stamped with %s", res.Verdict, stubOMVersion)
	}
	if got := f.originMain(); got != res.LandedCommit {
		t.Errorf("origin/main = %s; want the landed commit %s", got, res.LandedCommit)
	}
}

// TestVerdictReuseLandMissRunsInline: a stored review that does not answer for
// this landing (another head) and an answer reuseAhead could not give (an
// unreadable record) each leave the om stage to run om once, and the landing
// still lands.
func TestVerdictReuseLandMissRunsInline(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// seed stores a record for the work, edited by edit; without it the
		// store holds nothing and edit changes the landing's own store.
		seed bool
		edit func(l *Lander, rec *AheadRecord)
	}{
		{
			name: "a different head",
			seed: true,
			edit: func(_ *Lander, rec *AheadRecord) { rec.Head = strings.Repeat("cd", 20) },
		},
		{
			name: "a reuseAhead error",
			edit: func(l *Lander, _ *AheadRecord) {
				l.Ahead.readFile = func(string) ([]byte, error) { return []byte("{not a record"), nil }
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, store, key := reuseLandSetup(t)
			rec := reuseAskRecord(key, f.base, l.now().Add(-time.Minute))
			tc.edit(l, &rec)
			if tc.seed {
				if err := store.Put(rec); err != nil {
					t.Fatalf("Put error = %v; want nil", err)
				}
			}
			res, err := l.Land(context.Background(), f.work)
			if err != nil {
				t.Fatalf("Land error = %v; want nil", err)
			}
			if n := len(f.review.calls); n != 1 {
				t.Errorf("om ran %d time(s) for %s; want 1, run inline", n, tc.name)
			}
			if got := f.originMain(); got != res.LandedCommit {
				t.Errorf("origin/main = %s; want the landed commit %s", got, res.LandedCommit)
			}
		})
	}
}

// TestVerdictReuseLandFindingsStillReject: a stored approve whose findings
// refuse the landing is refused as a review rejection with no gate run, exactly
// as an inline approve is. Ignoring findingsRejection on
// the reuse path lands the approve and turns the rejection red.
func TestVerdictReuseLandFindingsStillReject(t *testing.T) {
	t.Parallel()
	minors := make([]Finding, maxMinorFindings+1)
	for i := range minors {
		minors[i] = Finding{Severity: "minor", Path: "b.txt", Line: 1, Title: "a minor"}
	}
	tests := []struct {
		name     string
		findings []Finding
	}{
		{name: "a major finding", findings: []Finding{{ID: "f-1", Severity: "major", Path: "b.txt", Line: 1, Title: "wrong"}}},
		{name: "more than five minors", findings: minors},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, store, key := reuseLandSetup(t)
			rec := reuseAskRecord(key, f.base, l.now().Add(-time.Minute))
			rec.Verdict.Findings = tc.findings
			if err := store.Put(rec); err != nil {
				t.Fatalf("Put error = %v; want nil", err)
			}
			_, err := l.Land(context.Background(), f.work)
			f.assertRejected(t, err, RejectReview, LabelRework)
			if n := len(f.review.calls); n != 0 {
				t.Errorf("om ran %d time(s) on a reused approve; want 0", n)
			}
			if n := len(f.gate.dirs); n != 0 {
				t.Errorf("gate ran %d time(s) on a refused reused approve; want 0", n)
			}
		})
	}
}

// TestVerdictReuseLandRejectingRecordRejects: a stored request_changes is
// refused as a review rejection carrying its score and findings, and its
// findings are written to the MERGE REJECTION note, with no om run and no gate
// run.
func TestVerdictReuseLandRejectingRecordRejects(t *testing.T) {
	t.Parallel()
	f, l, store, key := reuseLandSetup(t)
	rec := reuseAskRecord(key, f.base, l.now().Add(-time.Minute))
	rec.Verdict = Verdict{Verdict: VerdictRequestChanges, Score: 0.3, Summary: "b.txt is wrong.",
		Findings: []Finding{{ID: "abc123", Severity: "major", Path: "b.txt", Line: 1, Title: "wrong"}}}
	if err := store.Put(rec); err != nil {
		t.Fatalf("Put error = %v; want nil", err)
	}
	_, err := l.Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectReview, LabelRework)
	if !rej.Rework || rej.ReviewScore != 0.3 || len(rej.Findings) != 1 {
		t.Errorf("rejection = %+v; want the stored score 0.3 and its one finding", rej)
	}
	if !strings.Contains(f.bead().Notes, "abc123") {
		t.Errorf("MERGE REJECTION note does not carry the stored finding:\n%s", f.bead().Notes)
	}
	if n := len(f.review.calls); n != 0 {
		t.Errorf("om ran %d time(s) on a reused request_changes; want 0", n)
	}
	if n := len(f.gate.dirs); n != 0 {
		t.Errorf("gate ran %d time(s) on a refused reused request_changes; want 0", n)
	}
}

// TestVerdictReuseLandLogsTheReviewOnce: a landing that reuses a stored approve
// or a stored request_changes writes one reviews-log line and one rounds entry
// for it, runs no om review, and numbers the entry as the line's attempt. The
// line names the landing's merged commit as the judged head; the rounds entry
// keeps the submitted head an inline landing writes. A hit that
// skips the log leaves both empty and turns this red.
func TestVerdictReuseLandLogsTheReviewOnce(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		verdict  string
		score    float64
		findings []Finding
	}{
		{name: "a reused approve", verdict: VerdictApprove, score: 0.9},
		{name: "a reused rejection", verdict: VerdictRequestChanges, score: 0.3,
			findings: []Finding{{ID: "abc123", Severity: "major", Path: "b.txt", Line: 1, Title: "wrong"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, store, _ := reuseLandSetup(t)
			reviews := reviewsFileIn(t)
			l.Reviews = reviews
			l.RoundsDir = t.TempDir()
			// The key digests the rounds ledger text, so it is computed once the
			// rounds dir is set, as the landing will compute it.
			key := reuseLandKey(t, f, l, f.git.Open(f.origin))
			rec := reuseAskRecord(key, f.base, l.now().Add(-time.Minute))
			rec.Verdict = Verdict{Verdict: tc.verdict, Score: tc.score, Findings: tc.findings}
			if err := store.Put(rec); err != nil {
				t.Fatalf("Put error = %v; want nil", err)
			}
			res, err := l.Land(context.Background(), f.work)
			if tc.verdict == VerdictRequestChanges {
				f.assertRejected(t, err, RejectReview, LabelRework)
			} else if err != nil {
				t.Fatalf("Land error = %v; want nil", err)
			}
			if n := len(f.review.calls); n != 0 {
				t.Errorf("om ran %d time(s) on a reused verdict; want 0", n)
			}
			recs, err := reviews.Since(time.Time{})
			if err != nil || len(recs) != 1 {
				t.Fatalf("reviews log = %+v, %v; want exactly one line for the reused review", recs, err)
			}
			if recs[0].Verdict != tc.verdict || recs[0].Score != tc.score {
				t.Errorf("reviews line verdict = %s %.2f; want the stored %s %.2f", recs[0].Verdict, recs[0].Score, tc.verdict, tc.score)
			}
			if tc.verdict == VerdictApprove && recs[0].Head != res.LandedCommit {
				t.Errorf("reviews line head = %s; want the landing's merged commit %s", recs[0].Head, res.LandedCommit)
			}
			rounds := renderedOf(t, &RoundsLedger{OutDir: l.RoundsDir, Bead: f.work.BeadID}, 0)
			if len(rounds) != 1 {
				t.Fatalf("rounds ledger holds %d round(s); want exactly one for the reused review", len(rounds))
			}
			if rounds[0].Round != recs[0].Attempt {
				t.Errorf("rounds entry is round %d; want the reviews line's attempt %d", rounds[0].Round, recs[0].Attempt)
			}
			if rounds[0].Head != f.work.Head {
				t.Errorf("rounds entry head = %q; want the submitted head %q as an inline landing writes it", rounds[0].Head, f.work.Head)
			}
		})
	}
}

// TestVerdictReuseLandStageLineSaysReused: a landing that reuses a stored review
// writes its stage line with ", om reused (<cost>, <age> old)" after the om
// stage on each path that writes one: the landed path, the review-rejection path
// and the gate-rejection path. The cost is the record's ReviewSecs and the age is
// the landing's clock less the record's ReviewedAt. om did not run, so the line
// holds no om duration. A path that drops the suffix leaves its row's line
// without "om reused (" and turns that row red.
func TestVerdictReuseLandStageLineSaysReused(t *testing.T) {
	t.Parallel()
	const want = ", om reused (2m31s, 14m0s old)"
	omDuration := regexp.MustCompile(`\bom [0-9]`)
	tests := []struct {
		name       string
		verdict    Verdict
		gateRed    bool
		wantReject RejectionKind
	}{
		{name: "landed", verdict: Verdict{Verdict: VerdictApprove, Score: 0.9}},
		{name: "review rejection", verdict: Verdict{Verdict: VerdictRequestChanges, Score: 0.3, Summary: "b.txt is wrong."}, wantReject: RejectReview},
		{name: "gate rejection", verdict: Verdict{Verdict: VerdictApprove, Score: 0.9}, gateRed: true, wantReject: RejectGate},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, store, key := reuseLandSetup(t)
			rec := reuseAskRecord(key, f.base, l.now().Add(-14*time.Minute))
			rec.ReviewSecs = 151
			rec.Verdict = tc.verdict
			if err := store.Put(rec); err != nil {
				t.Fatalf("Put error = %v; want nil", err)
			}
			if tc.gateRed {
				f.gate.fn = func(string) GateResult {
					return GateResult{Passed: false, Steps: []StepResult{{Name: "test", ExitCode: 1}}}
				}
			}
			var out bytes.Buffer
			l.Out = &out
			_, err := l.Land(context.Background(), f.work)
			if tc.wantReject != "" {
				f.assertRejected(t, err, tc.wantReject, LabelRework)
			} else if err != nil {
				t.Fatalf("Land error = %v; want nil", err)
			}
			var stages []string
			for _, line := range strings.Split(out.String(), "\n") {
				if strings.Contains(line, "stages: ") {
					stages = append(stages, line)
				}
			}
			if len(stages) != 1 {
				t.Fatalf("stage lines = %q; want exactly one for the landing", stages)
			}
			if !strings.Contains(stages[0], want) {
				t.Errorf("stage line = %q; want it to carry %q", stages[0], want)
			}
			if omDuration.MatchString(stages[0]) {
				t.Errorf("stage line = %q; want no om duration on a reused landing", stages[0])
			}
		})
	}
}

// noBaseRepo is the repository a stored record with no reviewed base is read
// through: it reports an empty base as an ancestor of any commit and as touching
// nothing, so such a record reaches the landing's comment routing rather than a
// base-unreadable miss. The reuse predicate's own tests own the miss.
type noBaseRepo struct{ Repo }

func (r noBaseRepo) IsAncestor(ancestor, descendant string) (bool, error) {
	if ancestor == "" {
		return true, nil
	}
	return r.Repo.IsAncestor(ancestor, descendant)
}

func (r noBaseRepo) DiffNameOnly(base, head string) ([]string, error) {
	if base == "" {
		return nil, nil
	}
	return r.Repo.DiffNameOnly(base, head)
}

// TestVerdictReuseLandCommentSaysReused: a landing that reuses a stored review
// writes its one bead comment through commentReused, which names the reused
// review and its base. A landing that runs om, whether no record matched or the
// store could not be read, writes commentVerdict's comment with no "reused
// from"; a reused record commentReused refuses gets that same comment rather
// than none. Taking the reused form out of the routing turns the hit row red,
// and letting a refused record write nothing turns its row red.
func TestVerdictReuseLandCommentSaysReused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// seed stores the record edited by edit; without it the store is empty.
		seed bool
		edit func(l *Lander, rec *AheadRecord)
		// omRuns: the stored review does not answer, so the landing runs om.
		omRuns bool
		// reusedForm: the comment is commentReused's, naming the stored review.
		reusedForm bool
	}{
		{name: "a stored approve is reused", seed: true, reusedForm: true},
		{
			name:   "a different head runs om",
			seed:   true,
			edit:   func(_ *Lander, rec *AheadRecord) { rec.Head = strings.Repeat("cd", 20) },
			omRuns: true,
		},
		{
			name: "an unreadable record runs om",
			edit: func(l *Lander, _ *AheadRecord) {
				l.Ahead.readFile = func(string) ([]byte, error) { return []byte("{not a record"), nil }
			},
			omRuns: true,
		},
		{
			name: "a record with no reviewed base is commented as this landing's own",
			seed: true,
			edit: func(l *Lander, rec *AheadRecord) {
				rec.Base = ""
				open := l.openRepo
				l.openRepo = func(dir string) Repo { return noBaseRepo{Repo: open(dir)} }
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, store, key := reuseLandSetup(t)
			rec := reuseAskRecord(key, f.base, l.now().Add(-time.Minute))
			if tc.edit != nil {
				tc.edit(l, &rec)
			}
			if tc.seed {
				if err := store.Put(rec); err != nil {
					t.Fatalf("Put error = %v; want nil", err)
				}
			}
			res, err := l.Land(context.Background(), f.work)
			if err != nil {
				t.Fatalf("Land error = %v; want nil", err)
			}
			comments := f.beadComments()
			if len(comments) != 1 {
				t.Fatalf("%d comment(s) on the bead; want exactly one verdict comment", len(comments))
			}
			text := comments[0].Text
			head := verdictCommentHead(res.LandedCommit)
			if !strings.Contains(text, head) {
				t.Fatalf("comment = %q; want it to name the merged head %s", text, head)
			}
			wantOM := 0
			if tc.omRuns {
				wantOM = 1
			}
			if n := len(f.review.calls); n != wantOM {
				t.Errorf("om ran %d time(s) for %s; want %d", n, tc.name, wantOM)
			}
			if tc.reusedForm {
				want := "om approve 0.90 " + head + " (reused from " + shortSHA(f.base) + ", 1m0s old)"
				if text != want {
					t.Errorf("comment = %q; want the reused comment %q", text, want)
				}
				return
			}
			if strings.Contains(text, "reused from") {
				t.Errorf("comment = %q; want commentVerdict's comment, not the reused one", text)
			}
			parseVerdictComment(t, text)
		})
	}
}

// reuseLandFetchProbe is the landing's clone with a seam over its first target
// fetch: it records whether the lander's gitMu was held while that fetch ran
// and fails it when err is set. The branch fetch checkHeadPushed makes is
// delegated untouched.
type reuseLandFetchProbe struct {
	Repo
	l      *Lander
	target string
	err    error
	ran    bool // the first target fetch ran
	held   bool // gitMu was held while it ran
}

func (p *reuseLandFetchProbe) FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error {
	if p.ran || !strings.HasPrefix(refspec, "+refs/heads/"+p.target+":") {
		return p.Repo.FetchRefspecWithTimeout(remote, refspec, timeout)
	}
	p.ran = true
	// TryLock succeeding from inside the fetch means the landing holds nothing:
	// the fetch is not serialized against the pool's git calls.
	if p.l.gitMu.TryLock() {
		p.l.gitMu.Unlock()
	} else {
		p.held = true
	}
	if p.err != nil {
		return p.err
	}
	return p.Repo.FetchRefspecWithTimeout(remote, refspec, timeout)
}

// reuseLandFetchProbeAt puts the probe in front of the lander's clone, the
// repository Land opens its target fetch through.
func reuseLandFetchProbeAt(t *testing.T, f *landFixture, l *Lander) *reuseLandFetchProbe {
	t.Helper()
	open := l.openRepo
	probe := &reuseLandFetchProbe{Repo: open(f.repo), l: l, target: f.work.Target}
	l.openRepo = func(dir string) Repo {
		if dir == f.repo {
			return probe
		}
		return open(dir)
	}
	return probe
}

// TestVerdictReuseLandFetchTakesTheLock: the landing's target fetch runs with
// the lander's gitMu held, so a pool review's ref or worktree lock cannot
// collide with it. The probe observes the lock from inside the fetch, so a
// fetch made without the helper leaves the lock free and turns this red.
func TestVerdictReuseLandFetchTakesTheLock(t *testing.T) {
	t.Parallel()
	f, l, _, _ := reuseLandSetup(t)
	probe := reuseLandFetchProbeAt(t, f, l)
	if _, err := l.Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land error = %v; want nil", err)
	}
	if !probe.ran {
		t.Fatal("the landing never fetched its target")
	}
	if !probe.held {
		t.Error("the target fetch ran without gitMu held; a review's git lock could collide with it")
	}
}

// TestVerdictReuseLandLockReleasedOnFetchError: a target fetch that fails
// leaves gitMu takable, so the next landing or review is not blocked forever.
// The probe shows the lock was held while the fetch ran, so the release is the
// helper's and not an untaken lock's. A helper that locks without a deferred
// unlock leaves the lock held and turns this red.
func TestVerdictReuseLandLockReleasedOnFetchError(t *testing.T) {
	t.Parallel()
	f, l, _, _ := reuseLandSetup(t)
	probe := reuseLandFetchProbeAt(t, f, l)
	probe.err = errors.New("the remote is unreachable")
	_, err := l.Land(context.Background(), f.work)
	var infra *InfraError
	if !errors.As(err, &infra) || infra.Stage != "fetch target" {
		t.Fatalf("Land error = %v; want the failed target fetch as an InfraError at stage \"fetch target\"", err)
	}
	if !probe.held {
		t.Fatal("the target fetch did not run with gitMu held, so the release this test pins is untested")
	}
	if !l.gitMu.TryLock() {
		t.Fatal("gitMu is still held after a failed target fetch")
	}
	l.gitMu.Unlock()
}

// reuseLandBranchFetchProbe is the landing's clone with a seam over its branch
// fetch: it records whether the lander's gitMu was held while that fetch ran
// and fails it when err is set. The target fetch is delegated untouched, so the
// probe only sees the fetch checkHeadPushed makes.
type reuseLandBranchFetchProbe struct {
	Repo
	l      *Lander
	branch string
	err    error
	ran    bool // the branch fetch ran
	held   bool // gitMu was held while it ran
}

func (p *reuseLandBranchFetchProbe) FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error {
	if p.ran || !strings.HasPrefix(refspec, "+refs/heads/"+p.branch+":") {
		return p.Repo.FetchRefspecWithTimeout(remote, refspec, timeout)
	}
	p.ran = true
	// TryLock succeeding from inside the fetch means the landing holds nothing:
	// the branch fetch is not serialized against the pool's git calls.
	if p.l.gitMu.TryLock() {
		p.l.gitMu.Unlock()
	} else {
		p.held = true
	}
	if p.err != nil {
		return p.err
	}
	return p.Repo.FetchRefspecWithTimeout(remote, refspec, timeout)
}

// reuseLandBranchFetchProbeAt puts the probe in front of the lander's clone, the
// repository Land opens its branch fetch through.
func reuseLandBranchFetchProbeAt(t *testing.T, f *landFixture, l *Lander) *reuseLandBranchFetchProbe {
	t.Helper()
	open := l.openRepo
	probe := &reuseLandBranchFetchProbe{Repo: open(f.repo), l: l, branch: f.work.Branch}
	l.openRepo = func(dir string) Repo {
		if dir == f.repo {
			return probe
		}
		return open(dir)
	}
	return probe
}

// TestVerdictReuseLandBranchFetchTakesTheLock: checkHeadPushed's branch fetch
// runs with the lander's gitMu held, so a pool review's ref or worktree lock
// cannot collide with it, and a failed branch fetch leaves the lock takable so
// the next landing or review is not blocked forever. The probe observes the
// lock from inside the fetch; a branch fetch made without the helper leaves the
// lock free and turns both rows red, and a helper that locks without a deferred
// unlock leaves the lock held after the error row.
func TestVerdictReuseLandBranchFetchTakesTheLock(t *testing.T) {
	t.Parallel()
	branchErr := errors.New("the branch is unreachable")
	tests := []struct {
		name    string
		err     error // the branch fetch's error; nil lands
		wantErr bool
	}{
		{name: "the branch fetch holds the lock"},
		{name: "a failed branch fetch releases the lock", err: branchErr, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, _, _ := reuseLandSetup(t)
			probe := reuseLandBranchFetchProbeAt(t, f, l)
			probe.err = tc.err
			_, err := l.Land(context.Background(), f.work)
			if tc.wantErr {
				var infra *InfraError
				if !errors.As(err, &infra) || infra.Stage != "fetch branch" {
					t.Fatalf("Land error = %v; want the failed branch fetch as an InfraError at stage \"fetch branch\"", err)
				}
			} else if err != nil {
				t.Fatalf("Land error = %v; want nil", err)
			}
			if !probe.ran {
				t.Fatal("the landing never fetched its branch")
			}
			if !probe.held {
				t.Error("the branch fetch ran without gitMu held; a review's git lock could collide with it")
			}
			if !l.gitMu.TryLock() {
				t.Fatal("gitMu is still held after the branch fetch")
			}
			l.gitMu.Unlock()
		})
	}
}

// TestVerdictReuseLandLockNotHeldAcrossReview: the landing's om run takes no
// part of the shared git lock, so a pool review that locks a ref or a worktree
// while om judges the merge candidate cannot deadlock the landing. The fake
// reviewer takes gitMu from inside its review; a landing that held the lock
// across that call would block the reviewer forever, so the reviewer takes the
// lock with TryLock and reports a lock it could not take on a guard channel,
// and the test fails on the report instead of hanging. A landing that holds
// the lock over the review turns it red, and so does one that never runs the
// review the guard observes.
func TestVerdictReuseLandLockNotHeldAcrossReview(t *testing.T) {
	t.Parallel()
	f, l, _, _ := reuseLandSetup(t)
	guard := make(chan struct{}, 1)
	approve := f.review.fn
	f.review.fn = func(dir string) (Verdict, error) {
		if !l.gitMu.TryLock() {
			guard <- struct{}{}
			return Verdict{}, errors.New("the om run was called with the shared git lock held")
		}
		l.gitMu.Unlock()
		return approve(dir)
	}
	res, err := l.Land(context.Background(), f.work)
	select {
	case <-guard:
		t.Fatal("the om run ran with the shared git lock held; a pool review's ref or worktree lock would deadlock the landing")
	default:
	}
	if err != nil {
		t.Fatalf("Land error = %v; want nil", err)
	}
	if n := len(f.review.calls); n != 1 {
		t.Fatalf("om ran %d time(s); want 1, the review the guard observes", n)
	}
	if res.Verdict.Verdict != VerdictApprove {
		t.Errorf("Land verdict = %q; want %q", res.Verdict.Verdict, VerdictApprove)
	}
}

// TestVerdictReuseLandLockNotHeldAcrossGate: the landing's gate wait takes no
// part of the shared git lock, so a pool review that locks a ref or a worktree
// while the gate runs cannot deadlock the landing. The fake gate takes gitMu
// from inside its run; a landing that held the lock across the wait would block
// it forever, so the gate takes the lock with TryLock and reports a lock it
// could not take on a guard channel, and the test fails on the report instead
// of hanging. A landing that holds the lock over the gate turns it red, and so
// does one that never runs the gate the guard observes.
func TestVerdictReuseLandLockNotHeldAcrossGate(t *testing.T) {
	t.Parallel()
	f, l, _, _ := reuseLandSetup(t)
	guard := make(chan struct{}, 1)
	f.gate.fn = func(string) GateResult {
		if !l.gitMu.TryLock() {
			guard <- struct{}{}
			return GateResult{Passed: false, Err: errors.New("the gate ran with the shared git lock held")}
		}
		l.gitMu.Unlock()
		return GateResult{Passed: true, Steps: []StepResult{{Name: "test"}}}
	}
	res, err := l.Land(context.Background(), f.work)
	select {
	case <-guard:
		t.Fatal("the gate ran with the shared git lock held; a pool review's ref or worktree lock would deadlock the landing")
	default:
	}
	if err != nil {
		t.Fatalf("Land error = %v; want nil", err)
	}
	if n := len(f.gate.dirs); n != 1 {
		t.Fatalf("gate ran %d time(s); want 1, the run the guard observes", n)
	}
	if res.Verdict.Verdict != VerdictApprove {
		t.Errorf("Land verdict = %q; want %q", res.Verdict.Verdict, VerdictApprove)
	}
}

// TestVerdictReuseLandLockNotHeldAcrossMerge: the landing's merge takes no
// part of the shared git lock, so a pool review that locks a ref or a worktree
// while the merge runs cannot deadlock the landing. The fake merger takes gitMu
// from inside its run; a landing that held the lock across the merge would
// block it forever, so the merger takes the lock with TryLock and reports a
// lock it could not take on a guard channel, and the test fails on the report
// instead of hanging. A landing that holds the lock over the merge turns it
// red, and so does one that never runs the merge the guard observes.
func TestVerdictReuseLandLockNotHeldAcrossMerge(t *testing.T) {
	t.Parallel()
	f, l, _, _ := reuseLandSetup(t)
	guard := make(chan struct{}, 1)
	f.merger.fn = func(req MergeRequest) error {
		if !l.gitMu.TryLock() {
			guard <- struct{}{}
			return errors.New("the merge ran with the shared git lock held")
		}
		l.gitMu.Unlock()
		// The merge a green landing makes: the target's tip becomes the
		// candidate, which is what the read-back after it checks.
		f.setMain(req.Head)
		return nil
	}
	res, err := l.Land(context.Background(), f.work)
	select {
	case <-guard:
		t.Fatal("the merge ran with the shared git lock held; a pool review's ref or worktree lock would deadlock the landing")
	default:
	}
	if err != nil {
		t.Fatalf("Land error = %v; want nil", err)
	}
	if n := len(f.merger.calls); n != 1 {
		t.Fatalf("the merger ran %d time(s); want 1, the run the guard observes", n)
	}
	if res.Verdict.Verdict != VerdictApprove {
		t.Errorf("Land verdict = %q; want %q", res.Verdict.Verdict, VerdictApprove)
	}
}

// reuseLandWorktreeProbe is the landing's clone with a seam over its worktree
// add: it records whether the lander's gitMu was held while the add ran and,
// when err is set, fails the add the way git refuses a ref it cannot check out.
// Every other call is delegated untouched.
type reuseLandWorktreeProbe struct {
	Repo
	l    *Lander
	err  error
	ran  bool // the worktree add ran
	held bool // gitMu was held while it ran
}

func (p *reuseLandWorktreeProbe) WorktreeAddDetached(path, ref string) error {
	p.ran = true
	// TryLock succeeding from inside the add means the landing holds nothing:
	// the add is not serialized against the pool's git calls.
	if p.l.gitMu.TryLock() {
		p.l.gitMu.Unlock()
	} else {
		p.held = true
	}
	if p.err != nil {
		return p.err
	}
	return p.Repo.WorktreeAddDetached(path, ref)
}

// reuseLandWorktreeProbeAt puts the probe in front of the lander's clone, the
// repository Land cuts its worktree through.
func reuseLandWorktreeProbeAt(t *testing.T, f *landFixture, l *Lander) *reuseLandWorktreeProbe {
	t.Helper()
	open := l.openRepo
	probe := &reuseLandWorktreeProbe{Repo: open(f.repo), l: l}
	l.openRepo = func(dir string) Repo {
		if dir == f.repo {
			return probe
		}
		return open(dir)
	}
	return probe
}

// TestVerdictReuseLandLockReleasedAfterWorktreeError: a worktree add that fails
// leaves gitMu takable, so the next landing or review is not blocked forever.
// The probe shows the lock was held while the add ran, so the release is the
// helper's and not an untaken lock's. A helper that locks without a deferred
// unlock leaves the lock held after the failure and turns this red.
func TestVerdictReuseLandLockReleasedAfterWorktreeError(t *testing.T) {
	t.Parallel()
	f, l, _, _ := reuseLandSetup(t)
	probe := reuseLandWorktreeProbeAt(t, f, l)
	probe.err = errors.New("fatal: invalid reference")
	_, err := l.Land(context.Background(), f.work)
	var infra *InfraError
	if !errors.As(err, &infra) || infra.Stage != "worktree" {
		t.Fatalf("Land error = %v; want the failed worktree add as an InfraError at stage \"worktree\"", err)
	}
	if !probe.ran || !probe.held {
		t.Fatal("the worktree add did not run with gitMu held, so the release this test pins is untested")
	}
	if !l.gitMu.TryLock() {
		t.Fatal("gitMu is still held after a failed worktree add")
	}
	l.gitMu.Unlock()
}

// TestVerdictReuseLandWorktreeTakesTheLock: the landing's worktree add and the
// cleanup that removes it run with the lander's gitMu held, so a pool review's
// ref or worktree lock cannot collide with them. The probe fails the test on
// any worktree call made without the lock, and the call list shows the cleanup
// ran before Land returned.
func TestVerdictReuseLandWorktreeTakesTheLock(t *testing.T) {
	t.Parallel()
	f, l, _, _ := reuseLandSetup(t)
	probe := &gitMuProbe{Repo: l.open(f.repo), t: t, l: l}
	open := l.openRepo
	l.openRepo = func(dir string) Repo {
		if dir == f.repo {
			return probe
		}
		return open(dir)
	}
	if _, err := l.Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land error = %v; want nil", err)
	}
	if got, want := strings.Join(probe.ops, ","), "WorktreeAddDetached,WorktreeRemove,WorktreePrune"; got != want {
		t.Errorf("git calls = %s; want %s (the add, then the cleanup)", got, want)
	}
	if !l.gitMu.TryLock() {
		t.Fatal("gitMu is still held after the landing")
	}
	l.gitMu.Unlock()
}

// reuseOffReadyNote is the work bead's note before a landing touches it, as the
// fixture seeds it, with the head reuseOffVolatile blanks.
const reuseOffReadyNote = "READY TO LAND\n" +
	"Branch: polecat/opal/gt-abc+x1\n" +
	"Head: <sha>\n" +
	"Target: main\n" +
	"Worker: opal"

// The values two runs of one landing cannot share, blanked by reuseOffVolatile
// so the rest of a landing's log, comment and notes can be pinned to a
// literal: the clock's RFC3339 stamps, the durations real time yields, the
// host's load sample, and the commit and patch ids a repository mints.
var (
	reuseOffTime     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z`)
	reuseOffDuration = regexp.MustCompile(`\d+(?:\.\d+)?(?:h\d+m\d+s|m\d+s|ms|µs|ns|s)\b`)
	reuseOffLoad     = regexp.MustCompile(` \(load1 [0-9.]+\)`)
	reuseOffID       = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
)

func reuseOffVolatile(s string) string {
	s = reuseOffTime.ReplaceAllString(s, "<time>")
	s = reuseOffDuration.ReplaceAllString(s, "<dur>")
	s = reuseOffLoad.ReplaceAllString(s, "")
	return reuseOffID.ReplaceAllString(s, "<sha>")
}

// TestVerdictReuseLandOffIsToday: a review pool that is switched off (Ahead
// nil) and a pool that holds no record for the bead each leave a landing
// exactly as main left it before the pool. The landing's whole log output, its
// bead comment and its bead notes equal each other byte for byte once the
// clock, the durations, the host load and the ids are blanked, and equal the
// literals below, which are the strings main prints for this fixture that the
// approve-landing tests assert the shape of. A reused verdict's log line,
// comment or "om reused" suffix reaching either path turns that path's row red.
func TestVerdictReuseLandOffIsToday(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		verdict Verdict
		// wantLog is the landing's whole log, one literal line per logf call.
		wantLog string
		// wantComment is the one comment the landing leaves on the bead.
		wantComment string
		// wantNotes is the bead's whole notes: the ready note and what the
		// landing appends to it.
		wantNotes string
	}{
		{
			name:    "an approve",
			verdict: Verdict{Verdict: VerdictApprove, Score: 0.9},
			wantLog: "[land] gt-abc: merged <sha> onto origin/main (<sha>) as <sha>; reviewing the merge candidate, then pushing it for its CI verdict\n" +
				"[land] gt-abc: no town root, so no operator.names is read; no operator decision or accepted risk is entitled\n" +
				"[land] gt-abc: stages: ci <dur>, om <dur>\n" +
				"[land] gt-abc: landed <sha> on origin/main (patch-id <sha>)\n",
			wantComment: "om approve 0.90 (om unknown, <time>–<time>) [head <sha>]",
			wantNotes: reuseOffReadyNote + "\nLANDING RECORD\n" +
				"landed_commit: <sha>\n" +
				"patch_id: <sha>\n" +
				"target: main\n" +
				"base: <sha>\n" +
				"branch: polecat/opal/gt-abc+x1\n" +
				"head: <sha>\n" +
				"gate_result: pass (ci exit 0 <dur>)\n" +
				"om_verdict: approve\n" +
				"om_score: 0.9000\n" +
				"route: daemon\n" +
				"landed_at: <time>",
		},
		{
			name: "a request_changes",
			verdict: Verdict{Verdict: VerdictRequestChanges, Score: 0.3, Summary: "b.txt is wrong.",
				Findings: []Finding{{ID: "abc123", Severity: "major", Path: "b.txt", Line: 1, Title: "wrong"}}},
			wantLog: "[land] gt-abc: merged <sha> onto origin/main (<sha>) as <sha>; reviewing the merge candidate, then pushing it for its CI verdict\n" +
				"[land] gt-abc: no town root, so no operator.names is read; no operator decision or accepted risk is entitled\n" +
				"[land] gt-abc: stages: ci skipped (om rejected), om <dur>\n" +
				"[land] gt-abc: rejected (review): om requested changes (score 0.30, 1 finding(s))\n",
			wantComment: "om request_changes 0.30 (om unknown, <time>–<time>) [head <sha>]",
			wantNotes: reuseOffReadyNote + "\nMERGE REJECTION (attempt 1): review - om requested changes (score 0.30, 1 finding(s))\n" +
				"Branch: polecat/opal/gt-abc+x1\n" +
				"Target: main\n" +
				"MR: gt-abc\n" +
				"- id:abc123 sev:major b.txt:1 — wrong\n" +
				"Score: 0.3000\n" +
				"Head: <sha>\nAdded lines: 1",
		},
	}
	// offRun lands the row's verdict on its own fixture and returns the
	// landing's log, the bead's one comment and the bead's notes, blanked.
	// pool false leaves Ahead nil, as a lander built before the pool has it;
	// pool true gives the landing a store that holds no record for the bead.
	offRun := func(t *testing.T, pool bool, verdict Verdict) (log, comment, notes string) {
		t.Helper()
		f, l, _, _ := reuseLandSetup(t)
		f.review.fn = func(string) (Verdict, error) { return verdict, nil }
		if !pool {
			l.Ahead = nil
		}
		var out bytes.Buffer
		l.Out = &out
		_, err := l.Land(context.Background(), f.work)
		if verdict.Verdict == VerdictRequestChanges {
			if err == nil {
				t.Fatalf("Land error = nil; want %s refused", verdict.Verdict)
			}
		} else if err != nil {
			t.Fatalf("Land error = %v; want nil", err)
		}
		comments := f.beadComments()
		if len(comments) != 1 {
			t.Fatalf("%d comment(s) on the bead; want the one verdict comment", len(comments))
		}
		return reuseOffVolatile(out.String()), reuseOffVolatile(comments[0].Text), reuseOffVolatile(f.bead().Notes)
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			offLog, offComment, offNotes := offRun(t, false, tc.verdict)
			poolLog, poolComment, poolNotes := offRun(t, true, tc.verdict)
			if offLog != poolLog {
				t.Errorf("an empty pool changed the landing log:\noff:  %q\npool: %q", offLog, poolLog)
			}
			if offComment != poolComment {
				t.Errorf("an empty pool changed the bead comment:\noff:  %q\npool: %q", offComment, poolComment)
			}
			if offNotes != poolNotes {
				t.Errorf("an empty pool changed the bead notes:\noff:  %q\npool: %q", offNotes, poolNotes)
			}
			if offLog != tc.wantLog {
				t.Errorf("landing log = %q; want main's %q", offLog, tc.wantLog)
			}
			if offComment != tc.wantComment {
				t.Errorf("bead comment = %q; want main's %q", offComment, tc.wantComment)
			}
			if offNotes != tc.wantNotes {
				t.Errorf("bead notes = %q; want main's %q", offNotes, tc.wantNotes)
			}
		})
	}
}

// unreadableReuseRepo is the repository a stored review is read through when the
// base it names cannot be checked: IsAncestor and DiffNameOnly fail for that
// base and every other read goes to the real repository.
type unreadableReuseRepo struct {
	Repo
	base        string
	ancestorErr bool
}

func (r unreadableReuseRepo) IsAncestor(ancestor, descendant string) (bool, error) {
	if ancestor != r.base {
		return r.Repo.IsAncestor(ancestor, descendant)
	}
	if r.ancestorErr {
		return false, errors.New("the base could not be read")
	}
	return true, nil
}

func (r unreadableReuseRepo) DiffNameOnly(base, head string) ([]string, error) {
	if base != r.base {
		return r.Repo.DiffNameOnly(base, head)
	}
	return nil, errors.New("the diff could not be read")
}

// TestVerdictReuseAheadUnreadableReadIsUnknown: a git read ReuseMiss could not
// make — the base's ancestry or the diff since it — is an unknown answer, so
// reuseAhead returns an error with hit false and the record is neither reused
// nor deleted. An ordinary mismatch keeps its nil-error miss. A stored-only
// landing on the unreadable base ends with ErrNoStoredVerdict and keeps the
// record.
func TestVerdictReuseAheadUnreadableReadIsUnknown(t *testing.T) {
	t.Parallel()
	// unreadableBase is a stored review's base that is not the landing's.
	const unreadableBase = "unreadable-base"
	tests := []struct {
		name    string
		readErr string // "ancestry", "diff", or "" for the landing's own base
		edit    func(rec *AheadRecord)
		wantErr []string // fragments the error must carry; nil wants a miss
	}{
		{name: "failed base read", readErr: "ancestry", wantErr: []string{missBaseUnreadable, "ancestry"}},
		{name: "failed diff read", readErr: "diff", wantErr: []string{missDiffUnreadable, "diff"}},
		{name: "another head", edit: func(rec *AheadRecord) { rec.Head = strings.Repeat("cd", 20) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, wt := keyFixture(t)
			store, key := reuseAskSetup(t, f, l, wt)
			base := f.base
			if tc.readErr != "" {
				base = unreadableBase
			}
			rec := reuseAskRecord(key, base, l.now().Add(-time.Minute))
			if tc.edit != nil {
				tc.edit(&rec)
			}
			if err := store.Put(rec); err != nil {
				t.Fatalf("Put error = %v; want nil", err)
			}
			g := Repo(unreadableReuseRepo{Repo: wt, base: unreadableBase, ancestorErr: tc.readErr == "ancestry"})
			_, _, hit, err := l.reuseAhead(context.Background(), g, wt, f.work, ReviewInput{}, f.base, f.work.Head)
			if hit {
				t.Fatalf("reuseAhead hit = true; want false for %s", tc.name)
			}
			if (err != nil) != (tc.wantErr != nil) {
				t.Fatalf("reuseAhead error = %v; wantErr %v for %s", err, tc.wantErr != nil, tc.name)
			}
			for _, frag := range tc.wantErr {
				if !strings.Contains(err.Error(), frag) {
					t.Errorf("reuseAhead error = %v; want it to carry %q", err, frag)
				}
			}
		})
	}
	t.Run("a stored-only landing keeps the record", func(t *testing.T) {
		t.Parallel()
		f, l, store, key := reuseLandSetup(t)
		storedOnlyPut(t, store, reuseAskRecord(key, unreadableBase, l.now().Add(-time.Minute)))
		l.openRepo = func(dir string) Repo {
			r := f.git.Open(dir)
			if dir == l.Repo {
				return unreadableReuseRepo{Repo: r, base: unreadableBase, ancestorErr: true}
			}
			return r
		}
		f.work.StoredOnly = true
		writes := aheadBeadWrites(t, f.bd)
		_, err := l.Land(context.Background(), f.work)
		if !errors.Is(err, ErrNoStoredVerdict) {
			t.Fatalf("Land error = %v; want ErrNoStoredVerdict", err)
		}
		if !storedOnlyHasRecord(t, f) {
			t.Error("the record was deleted on a base read that failed; only a definite miss may delete it")
		}
		storedOnlyUntouched(t, f, func() int { return len(f.review.calls) }, writes)
	})
}

// addedLinesProbe records the base AddedLinesBetween was asked for and how many
// times it was called, and returns err when set.
type addedLinesProbe struct {
	calls int
	base  string
	err   error
}

// probedRepo wraps a Repo so the landing's added-line read is answered by probe.
type probedRepo struct {
	Repo
	probe *addedLinesProbe
}

func (r probedRepo) AddedLinesBetween(base, head string) (int, error) {
	r.probe.calls++
	r.probe.base = base
	if r.probe.err != nil {
		return 0, r.probe.err
	}
	return r.Repo.AddedLinesBetween(base, head)
}

// gateLogLine is a rejection note's gate log line, whose path carries the time
// the gate ran.
var gateLogLine = regexp.MustCompile(`(?m)^Gate log: .*$`)

// normalizeNote replaces the per-run ids and the gate log path with placeholders
// so two notes can be compared.
func normalizeNote(f *landFixture, notes string) string {
	notes = strings.ReplaceAll(notes, f.work.Head, "<head>")
	notes = strings.ReplaceAll(notes, f.base, "<tip>")
	return gateLogLine.ReplaceAllString(notes, "Gate log: <gate log>")
}

// TestRejectionNoteAddedLines: the count round-trips, the queue key ignores it,
// a rejected landing records the clone's count over the refusal's base, and an
// unreadable count or an empty Repo writes no line.
func TestRejectionNoteAddedLines(t *testing.T) {
	t.Parallel()

	roundTrip := []struct {
		name     string
		added    int
		wantLine string
	}{
		{name: "unrecorded", added: 0, wantLine: ""},
		{name: "recorded", added: 7, wantLine: "Added lines: 7"},
	}
	for _, tc := range roundTrip {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := FormatRejectionNote(RejectionNote{Kind: "gate", Reason: "r", Branch: "b", Target: "main", MR: "m", Head: "h", AddedLines: tc.added})
			p, ok := ParseRejectionNote(out)
			if !ok {
				t.Fatalf("ParseRejectionNote(%q) = not a rejection note", out)
			}
			if p.AddedLines != tc.added {
				t.Errorf("parsed AddedLines = %d, want %d;\n%s", p.AddedLines, tc.added, out)
			}
			if tc.wantLine == "" && strings.Contains(out, "Added lines:") {
				t.Errorf("an unrecorded count wrote an Added lines line:\n%s", out)
			}
			if tc.wantLine != "" && !strings.Contains(out, "\n"+tc.wantLine) {
				t.Errorf("note lacks %q:\n%s", tc.wantLine, out)
			}
		})
	}

	t.Run("noteRecordKey ignores the count", func(t *testing.T) {
		t.Parallel()
		base := RejectionNote{Kind: string(RejectGate), Reason: "r", Branch: "b", Target: "main", MR: "m", Head: "h"}
		zero, seven := base, base
		zero.AddedLines, seven.AddedLines = 0, 7
		if k0, k7 := noteRecordKey("h", zero, "r"), noteRecordKey("h", seven, "r"); k0 != k7 {
			t.Errorf("noteRecordKey = %q for AddedLines 0 and %q for 7, want the same key", k0, k7)
		}
	})

	// The rows run in order, not in parallel, so the unreadable-count row can
	// compare its notes with the gate-failure row's.
	rows := []struct {
		name      string
		rejection RejectionKind
		injected  error
		wantBase  func(*landFixture) string
		wantLine  string
	}{
		{
			name:      "gate failure",
			rejection: RejectGate,
			wantBase:  func(f *landFixture) string { return f.base },
			wantLine:  "Added lines: 1",
		},
		{
			name:      "review request_changes",
			rejection: RejectReview,
			wantBase:  func(*landFixture) string { return "origin/main" },
			wantLine:  "Added lines: 1",
		},
		{
			name:      "unreadable count",
			rejection: RejectGate,
			injected:  errors.New("git diff: fatal: bad revision"),
			wantBase:  func(f *landFixture) string { return f.base },
			wantLine:  "",
		},
	}
	notes := map[string]string{}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			f := newLandFixture(t)
			switch tc.rejection {
			case RejectGate:
				f.gate.fn = func(string) GateResult { return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1}}} }
			case RejectReview:
				f.review.fn = func(string) (Verdict, error) { return Verdict{Verdict: VerdictRequestChanges, Score: 0.4}, nil }
			}
			probe := &addedLinesProbe{err: tc.injected}
			l := f.lander()
			l.openRepo = func(dir string) Repo { return probedRepo{Repo: f.git.Open(dir), probe: probe} }
			var out strings.Builder
			l.Out = &out
			_, err := l.Land(context.Background(), f.work)
			f.assertRejected(t, err, tc.rejection, LabelRework)
			if probe.calls != 1 {
				t.Errorf("AddedLinesBetween called %d time(s), want 1", probe.calls)
			}
			if want := tc.wantBase(f); probe.base != want {
				t.Errorf("AddedLinesBetween base = %q, want %q", probe.base, want)
			}
			got := f.bead().Notes
			notes[tc.name] = normalizeNote(f, got)
			if tc.wantLine == "" && strings.Contains(got, "Added lines:") {
				t.Errorf("notes carry an Added lines line, want none:\n%s", got)
			}
			if tc.wantLine != "" && !strings.Contains(got, "\n"+tc.wantLine) {
				t.Errorf("notes lack %q:\n%s", tc.wantLine, got)
			}
			if tc.injected != nil {
				if n := strings.Count(out.String(), "reading the rejected branch's added lines"); n != 1 {
					t.Errorf("the unreadable count was logged %d time(s), want 1:\n%s", n, out.String())
				}
			}
		})
	}
	want := strings.Replace(notes["gate failure"], "\nAdded lines: 1", "", 1)
	if got := notes["unreadable count"]; got != want {
		t.Errorf("notes with an unreadable count:\n%s\nwant the gate-failure notes without the count:\n%s", got, want)
	}

	t.Run("empty Repo logs and writes no count", func(t *testing.T) {
		t.Parallel()
		f := newLandFixture(t)
		l := f.lander()
		l.Repo = ""
		var out strings.Builder
		l.Out = &out
		err := l.reject(context.Background(), f.bead(), f.work,
			&Rejection{Kind: RejectGate, Rework: true, Reason: "gate failed on the merged tree", TargetTip: f.base}, nil)
		f.assertRejected(t, err, RejectGate, LabelRework)
		line := f.work.BeadID + ": reading the rejected branch's added lines: no landing clone"
		if !strings.Contains(out.String(), line) {
			t.Errorf("log = %q, want it to contain %q", out.String(), line)
		}
		if notes := f.bead().Notes; strings.Contains(notes, "Added lines:") {
			t.Errorf("notes carry an Added lines line, want none:\n%s", notes)
		}
	})

	t.Run("a repeat pass reads nothing", func(t *testing.T) {
		t.Parallel()
		f := newLandFixture(t)
		f.bd.Seed(beads.Issue{ID: f.work.BeadID, Title: "add b", Status: "hooked", Type: "task",
			Labels: []string{LabelReadyToLand},
			Notes: FormatRejectionNote(RejectionNote{
				Attempt: 1, Kind: string(RejectGate), Reason: "earlier refusal",
				Branch: f.work.Branch, Target: f.work.Target, MR: f.work.BeadID, Head: f.work.Head,
			}) + "\n"})
		f.gate.fn = func(string) GateResult { return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 2}}} }
		probe := &addedLinesProbe{}
		l := f.lander()
		l.openRepo = func(dir string) Repo { return probedRepo{Repo: f.git.Open(dir), probe: probe} }
		var out strings.Builder
		l.Out = &out
		_, err := l.Land(context.Background(), f.work)
		f.assertRejected(t, err, RejectGate, LabelRework)
		if probe.calls != 0 {
			t.Errorf("AddedLinesBetween called %d time(s) on a repeat pass, want none", probe.calls)
		}
		if strings.Contains(out.String(), "reading the rejected branch's added lines") {
			t.Errorf("a repeat pass logged the added-line read:\n%s", out.String())
		}
	})
}

func rekeyAfterRace(t *testing.T) (*batchWorld, Work, AheadRecord, AheadRecord) {
	t.Helper()
	bw := newBatchWorld(t)
	bw.l.RoundsDir = t.TempDir()
	w := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, false)
	before := reuseAskRecord(bw.key(t, w), bw.f.base, bw.l.now().Add(-time.Minute))
	must(t, bw.store.Put(before))
	bw.f.merger.fn = func(MergeRequest) error { return &RaceError{Target: "main", Rebuild: true} }
	var race *RaceError
	if _, err := bw.l.Land(context.Background(), w); !errors.As(err, &race) {
		t.Fatalf("first Land error = %v; want *RaceError", err)
	}
	bw.f.merger.fn = nil
	after, ok, err := bw.store.Get(w.BeadID)
	if err != nil || !ok {
		t.Fatalf("Get after first Land: %v, ok %v", err, ok)
	}
	return bw, w, before, after
}

// TestVerdictReuseRetriedLandingReusesAgain: a retry after a rebuild race lands with no om run.
func TestVerdictReuseRetriedLandingReusesAgain(t *testing.T) {
	t.Parallel()
	bw, w, before, after := rekeyAfterRace(t)
	if !reflect.DeepEqual(after.Verdict, before.Verdict) || !after.ReviewedAt.Equal(before.ReviewedAt) || after.InputDigest == before.InputDigest {
		t.Errorf("want only InputDigest changed: %+v -> %+v, %v -> %v, digest %q -> %q", before.Verdict, after.Verdict, before.ReviewedAt, after.ReviewedAt, before.InputDigest, after.InputDigest)
	}
	if res, err := bw.l.Land(context.Background(), w); err != nil || res.LandedCommit == "" {
		t.Fatalf("second Land = %+v, %v; want it landed", res, err)
	}
	if n := len(bw.f.review.calls); n != 0 {
		t.Errorf("om ran %d time(s) on the retried landing; want 0", n)
	}
}

// TestVerdictReuseRekeyMissesDecisionComment: a decision comment added since the review still misses.
func TestVerdictReuseRekeyMissesDecisionComment(t *testing.T) {
	t.Parallel()
	bw, w, before, after := rekeyAfterRace(t)
	if after.InputDigest == before.InputDigest {
		t.Fatal("the stored record was not re-keyed on the new rounds text; the comment below would be tested against an un-rekeyed record")
	}
	must(t, bw.f.bd.AddCommentAs(w.BeadID, "gastown/polecats/opa", "REBUTTAL: the finding is resolved"))
	if _, err := bw.l.Land(context.Background(), w); err != nil {
		t.Fatalf("second Land: %v", err)
	}
	if n := len(bw.f.review.calls); n != 1 {
		t.Errorf("om ran %d time(s) after a decision comment; want 1", n)
	}
}

// rekeyArmer arms a row's re-key failure when the second landing writes its
// verdict comment, which comes after the reuse lookup and before the re-key.
type rekeyArmer struct {
	*beadsfake.Fake
	armed bool
	arm   func() error
	err   error
}

func (a *rekeyArmer) AddComment(id, text string) error {
	if !a.armed && strings.HasPrefix(text, "om ") {
		a.armed = true
		a.err = a.arm()
	}
	return a.Fake.AddComment(id, text)
}

// TestVerdictReuseRekeyFailureLogsAndLands: a record that cannot be read,
// written or re-keyed, or is deleted before the re-key, logs and lands.
func TestVerdictReuseRekeyFailureLogsAndLands(t *testing.T) {
	t.Parallel()
	tests := map[string]func(*testing.T, *batchWorld, Work) func() error{
		"read fails": func(_ *testing.T, bw *batchWorld, _ Work) func() error {
			return func() error {
				bw.store.readFile = func(string) ([]byte, error) { return nil, errors.New("store unreadable") }
				return nil
			}
		},
		"write fails": func(_ *testing.T, bw *batchWorld, _ Work) func() error {
			return func() error {
				bw.store.writeFile = func(string, []byte, os.FileMode) error { return errors.New("store unwritable") }
				return nil
			}
		},
		"key fails": func(t *testing.T, bw *batchWorld, _ Work) func() error {
			dir := t.TempDir()
			return func() error { bw.l.OMConfigPath = dir; return nil }
		},
		"record missing": func(_ *testing.T, bw *batchWorld, w Work) func() error {
			return func() error { return bw.store.Delete(w.BeadID) }
		},
	}
	for name, stub := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bw, w, _, _ := rekeyAfterRace(t)
			armer := &rekeyArmer{Fake: bw.f.bd, arm: stub(t, bw, w)}
			bw.l.Beads = armer
			var out bytes.Buffer
			bw.l.Out = &out
			if res, err := bw.l.Land(context.Background(), w); err != nil || res.LandedCommit == "" {
				t.Fatalf("Land = %+v, %v; want it landed", res, err)
			}
			if armer.err != nil {
				t.Fatalf("arming the %s stub: %v", name, armer.err)
			}
			if !strings.Contains(out.String(), "could not be re-keyed") {
				t.Errorf("log = %q; want the re-key failure named", out.String())
			}
		})
	}
}
