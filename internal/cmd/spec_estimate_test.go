package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/landings"
	"github.com/steveyegge/gastown/internal/storypoints"
	"github.com/steveyegge/gastown/internal/storypoints/estimate"
	"github.com/steveyegge/gastown/internal/storypoints/estlog"
)

// specEstimateBody is a bead description with the sections the hash covers.
const specEstimateBody = "## Goal\nMake the thing.\n\n## Constraints\n- one file\n\n## Acceptance\n- [ ] it works\n\n## Size\nOne worker.\n"

// specEstimateStub is the estimate a run is given: it counts its calls and
// answers with the result it holds, with the hash of the bead it was asked
// about, as estimate.Estimate does.
type specEstimateStub struct {
	calls  int
	result estimate.Result
	err    error
	// declaredFromText makes the stub read the declared Change lines from the
	// bead's text, as estimate.Estimate does, instead of using result's.
	declaredFromText bool
}

func (s *specEstimateStub) run(_ context.Context, _ estimate.Deps, issue *beads.Issue) (estimate.Result, error) {
	s.calls++
	r := s.result
	if s.declaredFromText {
		r.DeclaredLines = 0
		if n, ok := storypoints.DeclaredLines(issue.Description); ok {
			r.DeclaredLines = float64(n)
		}
	}
	r.Hash = estimate.SectionHash(issue)
	return r, s.err
}

func specEstimateRunnerFor(s *specEstimateStub) specEstimateRunner {
	return specEstimateRunner{
		Estimate: s.run,
		Deps:     func() (estimate.Deps, error) { return estimate.Deps{}, nil },
	}
}

// specEstimateOK is a result the blend could make: five points from shape and Jev.
func specEstimateOK() *specEstimateStub {
	return &specEstimateStub{result: estimate.Result{
		Points:  5,
		Minutes: 6.33,
		Inputs:  []string{"shape", "jev"},
		Rung:    "shape-jev",
	}}
}

// specEstimateSeed is a store holding one bead with the given labels.
func specEstimateSeed(labels ...string) *beadsfake.Fake {
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-est", Title: "estimate me", Status: "open", Description: specEstimateBody, Labels: labels})
	return db
}

func specEstimateLabelsOn(t *testing.T, db beads.Client) []string {
	t.Helper()
	issue, err := db.Show("gt-est")
	if err != nil {
		t.Fatal(err)
	}
	return issue.Labels
}

func specEstimateCommentsOn(t *testing.T, db beads.Client) []string {
	t.Helper()
	cs, err := db.Comments("gt-est")
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, c := range cs {
		texts = append(texts, c.Text)
	}
	return texts
}

// specEstimateHashOf is the hash of the seeded bead, read the way the command reads it.
func specEstimateHashOf(t *testing.T, db beads.Client) string {
	t.Helper()
	issue, err := db.Show("gt-est")
	if err != nil {
		t.Fatal(err)
	}
	return estimate.SectionHash(issue)
}

// specEstimateFailUpdate is a store whose label write is refused.
type specEstimateFailUpdate struct{ *beadsfake.Fake }

func (specEstimateFailUpdate) Update(string, beads.UpdateOptions) error {
	return errors.New("bd update refused")
}

// specEstimateFailComments is a store whose comment read is refused.
type specEstimateFailComments struct{ *beadsfake.Fake }

func (specEstimateFailComments) Comments(string) ([]beads.Comment, error) {
	return nil, errors.New("bd comments refused")
}

// specEstimateFailComment is a store whose comment write is refused.
type specEstimateFailComment struct{ *beadsfake.Fake }

func (specEstimateFailComment) AddComment(string, string) error {
	return errors.New("bd comment refused")
}

func TestSpecEstimateWritesLabelsAndNote(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed()
	stub := specEstimateOK()
	var out bytes.Buffer
	if err := runSpecEstimateOn(&out, "gt-est", db, specEstimateOpts{}, specEstimateRunnerFor(stub)); err != nil {
		t.Fatalf("runSpecEstimateOn: %v", err)
	}
	if stub.calls != 1 {
		t.Fatalf("estimate ran %d times, want 1", stub.calls)
	}
	labels := specEstimateLabelsOn(t, db)
	for _, want := range []string{"sp:5", "sp-rung:shape-jev", "sp-minutes:6.3"} {
		if !slices.Contains(labels, want) {
			t.Errorf("labels = %v, want %s", labels, want)
		}
	}
	comments := specEstimateCommentsOn(t, db)
	if len(comments) != 1 {
		t.Fatalf("comments = %d, want the one estimate note", len(comments))
	}
	wantFirst := "SP ESTIMATE v1 sp:5 rung:shape-jev hash:" + specEstimateHashOf(t, db)
	if first, _, _ := strings.Cut(comments[0], "\n"); first != wantFirst {
		t.Errorf("note first line = %q, want %q", first, wantFirst)
	}
	if !strings.Contains(out.String(), "gt-est: sp:5 rung:shape-jev minutes:6.3") {
		t.Errorf("output = %q, want the estimate on one line", out.String())
	}
}

// A bead whose latest estimate note carries its current hash is left alone,
// and so is a bead whose older note matches but whose latest one does not
// (only the latest note counts). A note that names a different hash is
// estimated again.
func TestSpecEstimateSkipsUnchangedBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		notes     func(hash string) []string
		wantCalls int
	}{
		{"latest note matches", func(h string) []string {
			return []string{"SP ESTIMATE v1 sp:5 rung:shape-jev hash:" + h + "\nminutes: 6.3"}
		}, 0},
		{"a non-estimate comment after the note is ignored", func(h string) []string {
			return []string{"SP ESTIMATE v1 sp:5 rung:shape-jev hash:" + h, "operator: looking at this"}
		}, 0},
		{"latest note names another hash", func(h string) []string {
			return []string{"SP ESTIMATE v1 sp:5 rung:shape-jev hash:" + h, "SP ESTIMATE v1 sp:3 rung:all hash:deadbeef"}
		}, 1},
		{"older note matches but latest does not", func(h string) []string {
			return []string{"SP ESTIMATE v1 sp:5 rung:shape-jev hash:" + h, "SP ESTIMATE v1 sp:3 rung:all hash:deadbeef"}
		}, 1},
		{"note has no hash", func(h string) []string {
			return []string{"SP ESTIMATE v1 sp:5 rung:shape-jev"}
		}, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := specEstimateSeed("sp:5", "sp-rung:shape-jev", "sp-minutes:6.3")
			hash := specEstimateHashOf(t, db)
			for _, note := range tc.notes(hash) {
				if err := db.AddComment("gt-est", note); err != nil {
					t.Fatal(err)
				}
			}
			before := specEstimateCommentsOn(t, db)
			stub := specEstimateOK()
			var out bytes.Buffer
			if err := runSpecEstimateOn(&out, "gt-est", db, specEstimateOpts{}, specEstimateRunnerFor(stub)); err != nil {
				t.Fatalf("runSpecEstimateOn: %v", err)
			}
			if stub.calls != tc.wantCalls {
				t.Fatalf("estimate ran %d times, want %d", stub.calls, tc.wantCalls)
			}
			if tc.wantCalls == 0 {
				if !strings.Contains(out.String(), "unchanged") {
					t.Errorf("output = %q, want it to say the bead is unchanged", out.String())
				}
				if got := specEstimateCommentsOn(t, db); len(got) != len(before) {
					t.Errorf("a skipped bead gained comments: %d -> %d", len(before), len(got))
				}
			}
		})
	}
}

// --force estimates an unchanged bead and replaces its labels, including the
// sp-minutes: label the old estimate left.
func TestSpecEstimateForceReplacesOldLabels(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed("sp:3", "sp-rung:shape", "sp-minutes:2.5", "gt:task")
	if err := db.AddComment("gt-est", "SP ESTIMATE v1 sp:3 rung:shape hash:"+specEstimateHashOf(t, db)); err != nil {
		t.Fatal(err)
	}
	stub := specEstimateOK()
	if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", db, specEstimateOpts{Force: true}, specEstimateRunnerFor(stub)); err != nil {
		t.Fatalf("runSpecEstimateOn: %v", err)
	}
	if stub.calls != 1 {
		t.Fatalf("--force estimated %d times, want 1", stub.calls)
	}
	labels := specEstimateLabelsOn(t, db)
	for _, want := range []string{"sp:5", "sp-rung:shape-jev", "sp-minutes:6.3", "gt:task"} {
		if !slices.Contains(labels, want) {
			t.Errorf("labels = %v, want %s", labels, want)
		}
	}
	for _, gone := range []string{"sp:3", "sp-rung:shape", "sp-minutes:2.5"} {
		if slices.Contains(labels, gone) {
			t.Errorf("labels = %v, the old %s survived --force", labels, gone)
		}
	}
	if got := specEstimateCommentsOn(t, db); len(got) != 2 {
		t.Errorf("comments = %d, want the old note and the new one", len(got))
	}
}

// specEstimateRereadStore is a store whose reads after the first are the run's
// pre-write read (the second) and its post-write re-read. The pre-write read
// returns newText as the description, or fails with preErr. The post-write read
// adds racing to the labels, or fails with rereadErr. Update records removals
// from the third read on and fails with removeErr when it names one.
type specEstimateRereadStore struct {
	*beadsfake.Fake
	newText   string
	preErr    error
	racing    []string
	rereadErr error
	removeErr error
	shows     int
	removed   []string
}

func (s *specEstimateRereadStore) Show(id string) (*beads.Issue, error) {
	s.shows++
	issue, err := s.Fake.Show(id)
	if err != nil || s.shows == 1 {
		return issue, err
	}
	if s.shows == 2 {
		if s.newText != "" {
			issue.Description = s.newText
		}
		return issue, s.preErr
	}
	if s.rereadErr != nil {
		return nil, s.rereadErr
	}
	issue.Labels = append(slices.Clone(issue.Labels), s.racing...)
	return issue, nil
}

// Update records only the removals made after the post-write read: the label
// write names removals of labels the run read before it wrote.
func (s *specEstimateRereadStore) Update(id string, opts beads.UpdateOptions) error {
	if len(opts.RemoveLabels) > 0 && s.shows >= 3 {
		if s.removeErr != nil {
			return s.removeErr
		}
		s.removed = append(s.removed, opts.RemoveLabels...)
	}
	return s.Fake.Update(id, opts)
}

// TestStaleAfterWrite runs an estimate whose re-read after its label write sees
// labels a racing estimate of the same bead wrote. The run removes every sp:,
// sp-rung:, sp-minutes: and sp-large label that is not the survivor of the
// visible labels, and never names sp-actual: or another label for removal. The
// run's own labels are sp:8, sp-rung:shape-jev and sp-minutes:9.8. A failed
// re-read or removal fails the run before any note is written, so the next run
// estimates the bead again.
func TestStaleAfterWrite(t *testing.T) {
	t.Parallel()
	rereadRefused := errors.New("bd show refused")
	removeRefused := errors.New("bd update refused")
	ownEstimate := func() *specEstimateStub { return specEstimateSizeStub(8, 9.8, "shape-jev") }
	noneEstimate := func() *specEstimateStub { return &specEstimateStub{err: errors.New("no inputs")} }
	tests := []struct {
		name       string
		stub       func() *specEstimateStub
		racing     []string
		rereadErr  error
		removeErr  error
		wantRemove []string
		wantErr    error
	}{
		{name: "a racing higher sp-minutes and sp replace the run's own", stub: ownEstimate, racing: []string{"sp-minutes:11.9", "sp:13"}, wantRemove: []string{"sp-minutes:9.8", "sp:8"}},
		{name: "two sp-rung labels leave the one that sorts last", stub: ownEstimate, racing: []string{"sp-rung:shape-embed", "sp-rung:all"}, wantRemove: []string{"sp-rung:all", "sp-rung:shape-embed"}},
		{name: "a none outcome's sp-rung:none beside a racing sp-rung:all is kept", stub: noneEstimate, racing: []string{"sp-rung:all"}, wantRemove: []string{"sp-rung:all"}},
		{name: "sp-large is removed when the surviving minutes do not flag it", stub: ownEstimate, racing: []string{"sp-large"}, wantRemove: []string{"sp-large"}},
		{name: "sp-large is kept when the surviving minutes flag it", stub: ownEstimate, racing: []string{"sp-minutes:12", "sp-large"}, wantRemove: []string{"sp-minutes:9.8"}},
		{name: "sp-actual and an unrelated label are never removed", stub: ownEstimate, racing: []string{"sp-actual:8", "gt:task", "sp-minutes:11.9"}, wantRemove: []string{"sp-minutes:9.8"}},
		{name: "a re-read with only the run's own labels removes nothing", stub: ownEstimate},
		{name: "a re-read that errors fails the run", stub: ownEstimate, rereadErr: rereadRefused, wantErr: rereadRefused},
		{name: "a refused removal fails the run", stub: ownEstimate, racing: []string{"sp-minutes:11.9"}, removeErr: removeRefused, wantErr: removeRefused},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := specEstimateSeed()
			store := &specEstimateRereadStore{Fake: db, racing: tc.racing, rereadErr: tc.rereadErr, removeErr: tc.removeErr}
			err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", store, specEstimateOpts{}, specEstimateRunnerFor(tc.stub()))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("runSpecEstimateOn error = %v, want %v", err, tc.wantErr)
				}
				if got := specEstimateCommentsOn(t, db); len(got) != 0 {
					t.Errorf("a run that failed after its label write wrote %d notes, want none", len(got))
				}
				return
			}
			if err != nil {
				t.Fatalf("runSpecEstimateOn: %v", err)
			}
			got := slices.Clone(store.removed)
			slices.Sort(got)
			want := slices.Clone(tc.wantRemove)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("removed labels = %v, want %v", got, want)
			}
		})
	}
}

// A bead whose text changed, or whose pre-write read failed, gets no labels,
// note or log line: the run returns an error and the next run estimates again.
func TestSpecEstimatePreWriteRereadWritesNothing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		changed string
		preErr  error
		wantErr string
	}{
		{name: "the text changed while it was estimated", changed: strings.Replace(specEstimateBody, "Make the thing.", "Make a smaller thing.", 1), wantErr: "estimating gt-est: the bead's text changed while it was estimated; estimate it again"},
		{name: "the pre-write re-read fails", preErr: errors.New("bd show refused"), wantErr: "re-reading gt-est before labeling: bd show refused"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := specEstimateSeed()
			store := &specEstimateRereadStore{Fake: db, newText: tc.changed, preErr: tc.preErr}
			run := specEstimateRunnerFor(specEstimateOK())
			logged := 0
			run.Log = func(string, string, estimate.Result) error {
				logged++
				return nil
			}
			err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", store, specEstimateOpts{}, run)
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("runSpecEstimateOn error = %v, want %q", err, tc.wantErr)
			}
			if got := specEstimateLabelsOn(t, db); len(got) != 0 {
				t.Errorf("labels = %v, want none written", got)
			}
			if got := specEstimateCommentsOn(t, db); len(got) != 0 {
				t.Errorf("the run wrote %d notes, want none", len(got))
			}
			if logged != 0 {
				t.Errorf("the run appended %d log lines, want none", logged)
			}
		})
	}
}

// specEstimateRecordUpdate records the label write the command makes.
type specEstimateRecordUpdate struct {
	*beadsfake.Fake
	removed []string
}

func (s *specEstimateRecordUpdate) Update(id string, opts beads.UpdateOptions) error {
	s.removed = append(s.removed, opts.RemoveLabels...)
	return s.Fake.Update(id, opts)
}

// A label the rewrite sets again is not in the remove list: the bead keeps it,
// and the write never names it for removal.
func TestSpecEstimateForceDoesNotRemoveLabelsItSetsAgain(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed("sp:5", "sp-rung:shape-jev", "sp-minutes:6.3", "gt:task")
	store := &specEstimateRecordUpdate{Fake: db}
	if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", store, specEstimateOpts{Force: true}, specEstimateRunnerFor(specEstimateOK())); err != nil {
		t.Fatalf("runSpecEstimateOn: %v", err)
	}
	for _, l := range []string{"sp:5", "sp-rung:shape-jev", "sp-minutes:6.3"} {
		if slices.Contains(store.removed, l) {
			t.Errorf("remove list = %v names %s, which the rewrite sets again", store.removed, l)
		}
	}
	if got := specEstimateLabelsOn(t, db); !slices.Contains(got, "sp-minutes:6.3") || !slices.Contains(got, "gt:task") {
		t.Errorf("labels = %v, want the new estimate and the bead's own label", got)
	}
}

// specEstimateSizeStub is a result the size flag can judge: the minutes and the
// rung SizeFlag reads, and an estimate whose labels parse.
func specEstimateSizeStub(points int, minutes float64, rung string) *specEstimateStub {
	return &specEstimateStub{result: estimate.Result{
		Points:  points,
		Minutes: minutes,
		Inputs:  []string{"shape", "jev"},
		Rung:    rung,
	}}
}

// A bead the estimate predicts will land over 300 added lines gets sp-large and
// the note's warning line. An estimate under that line gets neither, and an old
// sp-large is removed; a shape-only estimate never flags, whatever its minutes.
func TestSpecEstimateSizeFlagLabel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		stub      *specEstimateStub
		seed      []string
		wantLabel bool
	}{
		{"over the line", specEstimateSizeStub(8, 10.4, "all"), []string{"sp:3", "sp-rung:shape", "sp-minutes:2.5"}, true},
		{"under the line", specEstimateSizeStub(8, 9.4, "all"), []string{"sp-large"}, false},
		{"the shape rung never flags", specEstimateSizeStub(13, 10.8, "shape"), []string{"sp-large"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := specEstimateSeed(tc.seed...)
			if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", db, specEstimateOpts{}, specEstimateRunnerFor(tc.stub)); err != nil {
				t.Fatalf("runSpecEstimateOn: %v", err)
			}
			labels := specEstimateLabelsOn(t, db)
			if got := slices.Contains(labels, "sp-large"); got != tc.wantLabel {
				t.Errorf("labels = %v, sp-large present = %v, want %v", labels, got, tc.wantLabel)
			}
			comments := specEstimateCommentsOn(t, db)
			if len(comments) != 1 {
				t.Fatalf("comments = %d, want the one estimate note", len(comments))
			}
			line := "predicted to land over 300 added lines"
			if got := strings.Contains(comments[0], line); got != tc.wantLabel {
				t.Errorf("note carries the size line = %v, want %v:\n%s", got, tc.wantLabel, comments[0])
			}
		})
	}
}

// The size flag changes no other label and no other line of the note: the
// flagged run's note is the estimate's own note with the size line added.
func TestSpecEstimateSizeFlagUnchanged(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed("sp:3", "sp-rung:shape", "sp-minutes:2.5", "gt:task")
	stub := specEstimateSizeStub(8, 10.4, "all")
	if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", db, specEstimateOpts{}, specEstimateRunnerFor(stub)); err != nil {
		t.Fatalf("runSpecEstimateOn: %v", err)
	}
	labels := specEstimateLabelsOn(t, db)
	for _, want := range []string{"sp:8", "sp-rung:all", "sp-minutes:10.4", "sp-large", "gt:task"} {
		if !slices.Contains(labels, want) {
			t.Errorf("labels = %v, want %s", labels, want)
		}
	}
	comments := specEstimateCommentsOn(t, db)
	if len(comments) != 1 {
		t.Fatalf("comments = %d, want the one estimate note", len(comments))
	}
	note := comments[0]
	if !strings.Contains(note, specEstimateSizeNoteLine()) {
		t.Fatalf("note = %q, want the size line", note)
	}
	first, _, _ := strings.Cut(note, "\n")
	wantFirst := "SP ESTIMATE v1 sp:8 rung:all hash:" + specEstimateHashOf(t, db)
	if first != wantFirst {
		t.Errorf("note first line = %q, want %q", first, wantFirst)
	}
	r := stub.result
	r.Hash = specEstimateHashOf(t, db)
	plain := estimate.Note(r)
	if got := strings.Replace(note, specEstimateSizeNoteLine()+"\n", "", 1); got != plain {
		t.Errorf("note without the size line = %q, want the estimate's note %q", got, plain)
	}
}

// The size line sits above the nearest-beads line, which the note always ends
// with; a note without one gains the line at the end.
func TestSpecEstimateWithSizeNote(t *testing.T) {
	t.Parallel()
	line := specEstimateSizeNoteLine()
	tests := []struct {
		name string
		note string
		want string
	}{
		{"above the nearest beads", "header\nminutes: 1.0\nnearest beads: none", "header\nminutes: 1.0\n" + line + "\nnearest beads: none"},
		{"at the end when there are none", "header\nminutes: 1.0", "header\nminutes: 1.0\n" + line},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := specEstimateWithSizeNote(tc.note); got != tc.want {
				t.Errorf("note = %q, want %q", got, tc.want)
			}
		})
	}
}

// An estimate that cannot be made removes a stale sp-large with the rest of the
// sp: family, and its note carries no size line.
func TestSpecEstimateNoneRemovesSizeFlag(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed("sp:8", "sp-rung:all", "sp-minutes:10.4", "sp-large")
	stub := &specEstimateStub{err: errors.New("storypoints/estimate: bead has no text to estimate")}
	if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", db, specEstimateOpts{}, specEstimateRunnerFor(stub)); err != nil {
		t.Fatalf("an estimate error must exit 0, got %v", err)
	}
	if labels := specEstimateLabelsOn(t, db); slices.Contains(labels, "sp-large") {
		t.Errorf("labels = %v, want no sp-large after no estimate", labels)
	}
	for _, c := range specEstimateCommentsOn(t, db) {
		if strings.Contains(c, "predicted to land over") {
			t.Errorf("note = %q, want no size line", c)
		}
	}
}

func TestSpecEstimateDryRunWritesNothing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		stub     *specEstimateStub
		wantText string
	}{
		{"an estimate", specEstimateOK(), "dry run: nothing written"},
		{"an estimate that fails", &specEstimateStub{err: errors.New("no text")}, "sp-rung:none"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := specEstimateSeed("gt:task")
			var out bytes.Buffer
			if err := runSpecEstimateOn(&out, "gt-est", db, specEstimateOpts{DryRun: true}, specEstimateRunnerFor(tc.stub)); err != nil {
				t.Fatalf("runSpecEstimateOn: %v", err)
			}
			if got := specEstimateLabelsOn(t, db); !slices.Equal(got, []string{"gt:task"}) {
				t.Errorf("labels changed on a dry run: %v", got)
			}
			if got := specEstimateCommentsOn(t, db); len(got) != 0 {
				t.Errorf("a dry run wrote %d comments", len(got))
			}
			if !strings.Contains(out.String(), tc.wantText) {
				t.Errorf("output = %q, want it to contain %q", out.String(), tc.wantText)
			}
		})
	}
}

// An estimate error writes sp-rung:none and no sp: or sp-minutes: label, drops
// the old ones, and says why in a note that carries the hash, so the bead is
// not estimated again until its sections change.
func TestSpecEstimateErrorWritesNoneRung(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed("sp:3", "sp-rung:shape", "sp-minutes:2.5")
	stub := &specEstimateStub{err: errors.New("storypoints/estimate: bead has no text to estimate")}
	var out bytes.Buffer
	if err := runSpecEstimateOn(&out, "gt-est", db, specEstimateOpts{}, specEstimateRunnerFor(stub)); err != nil {
		t.Fatalf("an estimate error must exit 0, got %v", err)
	}
	labels := specEstimateLabelsOn(t, db)
	if !slices.Contains(labels, "sp-rung:none") {
		t.Errorf("labels = %v, want sp-rung:none", labels)
	}
	for _, l := range labels {
		if strings.HasPrefix(l, "sp:") || strings.HasPrefix(l, "sp-minutes:") || (strings.HasPrefix(l, "sp-rung:") && l != "sp-rung:none") {
			t.Errorf("labels = %v, %s should not be there after an error", labels, l)
		}
	}
	comments := specEstimateCommentsOn(t, db)
	if len(comments) != 1 {
		t.Fatalf("comments = %d, want the reason note", len(comments))
	}
	first, _, _ := strings.Cut(comments[0], "\n")
	if want := "SP ESTIMATE v1 sp:none rung:none hash:" + specEstimateHashOf(t, db); first != want {
		t.Errorf("note first line = %q, want %q", first, want)
	}
	if !strings.Contains(comments[0], "no estimate: storypoints/estimate: bead has no text to estimate") {
		t.Errorf("note = %q, want the reason", comments[0])
	}

	// The second run sees the hash in the none note and does not estimate again.
	if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", db, specEstimateOpts{}, specEstimateRunnerFor(stub)); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if stub.calls != 1 {
		t.Errorf("the none note did not stop a rerun: estimate ran %d times", stub.calls)
	}
}

// A result no label can carry is the none outcome: points off the scale, and
// minutes that round to zero, to infinity or to NaN. Each would write a label
// ParseLabel refuses.
func TestSpecEstimateUnlabelableResultIsNone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		points  int
		minutes float64
	}{
		{"points off the scale", 4, 6.3},
		{"minutes round to zero", 1, 0.01},
		{"minutes zero", 1, 0},
		{"minutes NaN", 3, math.NaN()},
		{"minutes infinite", 89, math.Inf(1)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := specEstimateSeed()
			stub := &specEstimateStub{result: estimate.Result{Points: tc.points, Minutes: tc.minutes, Rung: "shape"}}
			if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", db, specEstimateOpts{}, specEstimateRunnerFor(stub)); err != nil {
				t.Fatalf("runSpecEstimateOn: %v", err)
			}
			labels := specEstimateLabelsOn(t, db)
			if !slices.Contains(labels, "sp-rung:none") {
				t.Errorf("labels = %v, want sp-rung:none", labels)
			}
			for _, l := range labels {
				if strings.HasPrefix(l, "sp:") || strings.HasPrefix(l, "sp-minutes:") {
					t.Errorf("labels = %v, %s written for an unlabelable result", labels, l)
				}
			}
		})
	}
}

// A store failure is an error, and the write after it does not happen. A label
// write that fails writes no note; a note that fails leaves the labels set, and
// a rerun writes the same labels and the note again.
func TestSpecEstimateStoreFailuresAreErrors(t *testing.T) {
	t.Parallel()
	t.Run("the bead does not read", func(t *testing.T) {
		db := specEstimateSeed()
		db.FailWith("show", errors.New("bd show refused"))
		stub := specEstimateOK()
		if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", db, specEstimateOpts{}, specEstimateRunnerFor(stub)); err == nil {
			t.Fatal("a bead that does not read returned nil")
		}
		if stub.calls != 0 {
			t.Errorf("estimate ran %d times for a bead it could not read", stub.calls)
		}
	})
	t.Run("the label write fails", func(t *testing.T) {
		db := specEstimateSeed()
		store := specEstimateFailUpdate{db}
		if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", store, specEstimateOpts{}, specEstimateRunnerFor(specEstimateOK())); err == nil {
			t.Fatal("a refused label write returned nil")
		}
		if got := specEstimateCommentsOn(t, db); len(got) != 0 {
			t.Errorf("a refused label write still wrote %d comments", len(got))
		}
	})
	t.Run("the note write fails", func(t *testing.T) {
		db := specEstimateSeed()
		store := specEstimateFailComment{db}
		if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", store, specEstimateOpts{}, specEstimateRunnerFor(specEstimateOK())); err == nil {
			t.Fatal("a refused note write returned nil")
		}
		if got := specEstimateLabelsOn(t, db); !slices.Contains(got, "sp:5") {
			t.Errorf("labels = %v, want the labels that did land", got)
		}
	})
	t.Run("the comments do not read", func(t *testing.T) {
		db := specEstimateSeed()
		stub := specEstimateOK()
		if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", specEstimateFailComments{db}, specEstimateOpts{}, specEstimateRunnerFor(stub)); err == nil {
			t.Fatal("a bead whose comments do not read returned nil")
		}
		if stub.calls != 0 {
			t.Errorf("estimate ran %d times without reading the last hash", stub.calls)
		}
		if got := specEstimateLabelsOn(t, db); len(got) != 0 {
			t.Errorf("labels = %v written after a failed read", got)
		}
	})
}

// A patrol config that will not load refuses the run before any estimate or
// write. The estimate is not asked to run on inputs it could not read.
func TestSpecEstimateDepsFailureRefusesTheRun(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed()
	stub := specEstimateOK()
	run := specEstimateRunner{
		Estimate: stub.run,
		Deps:     func() (estimate.Deps, error) { return estimate.Deps{}, errors.New("settings do not parse") },
	}
	if err := runSpecEstimateOn(&bytes.Buffer{}, "gt-est", db, specEstimateOpts{}, run); err == nil {
		t.Fatal("a settings read failure returned nil")
	}
	if stub.calls != 0 {
		t.Errorf("estimate ran %d times with settings it could not read", stub.calls)
	}
	if got := specEstimateCommentsOn(t, db); len(got) != 0 {
		t.Errorf("a refused run wrote %d comments", len(got))
	}
}

func TestSpecEstimateJSONReportsTheOutcome(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed()
	var out bytes.Buffer
	if err := runSpecEstimateOn(&out, "gt-est", db, specEstimateOpts{JSON: true}, specEstimateRunnerFor(specEstimateOK())); err != nil {
		t.Fatalf("runSpecEstimateOn: %v", err)
	}
	var got specEstimateOutcome
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("--json output is not JSON: %v\n%s", err, out.String())
	}
	if got.Action != "estimated" || got.Points != 5 || got.Rung != "shape-jev" || got.Minutes != 6.3 {
		t.Errorf("outcome = %+v", got)
	}
	if !slices.Contains(got.AddLabels, "sp:5") || !slices.Contains(got.AddLabels, "sp-minutes:6.3") {
		t.Errorf("add_labels = %v", got.AddLabels)
	}
}

// TestSpecEstimateComponentsJSON: --json names each input's minutes under
// components, and the note's inputs line names them beside the input, while the
// sp, rung and minutes labels and the note's sp, rung and minutes lines are the
// ones the estimate made.
func TestSpecEstimateComponentsJSON(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed()
	shape, embed, jev := 11.04, 7.46, 5.54
	stub := &specEstimateStub{result: estimate.Result{
		Points:           8,
		Minutes:          10.8,
		ComponentMinutes: estimate.ComponentMinutes{Shape: &shape, Embed: &embed, Jev: &jev},
		Inputs:           []string{"shape", "embed", "jev"},
		Rung:             "all",
	}}
	var out bytes.Buffer
	if err := runSpecEstimateOn(&out, "gt-est", db, specEstimateOpts{JSON: true}, specEstimateRunnerFor(stub)); err != nil {
		t.Fatalf("runSpecEstimateOn: %v", err)
	}
	var got specEstimateOutcome
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("--json output is not JSON: %v\n%s", err, out.String())
	}
	if got.Components == nil {
		t.Fatalf("--json outcome has no components:\n%s", out.String())
	}
	for _, c := range []struct {
		name string
		got  *float64
		want float64
	}{
		{"shape", got.Components.Shape, shape},
		{"embed", got.Components.Embed, embed},
		{"jev", got.Components.Jev, jev},
	} {
		if c.got == nil || *c.got != c.want {
			t.Errorf("components.%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	if got.Points != 8 || got.Rung != "all" || got.Minutes != 10.8 {
		t.Errorf("outcome = sp:%d rung:%s minutes:%v, want sp:8 rung:all minutes:10.8", got.Points, got.Rung, got.Minutes)
	}
	for _, label := range []string{"sp:8", "sp-rung:all", "sp-minutes:10.8"} {
		if !slices.Contains(got.AddLabels, label) {
			t.Errorf("add_labels = %v, want %s", got.AddLabels, label)
		}
	}
	for _, line := range []string{
		"SP ESTIMATE v1 sp:8 rung:all hash:" + specEstimateHashOf(t, db),
		"minutes: 10.8",
		"inputs: shape 11.0, embed 7.5, jev 5.5",
	} {
		if !strings.Contains(got.Comment, line) {
			t.Errorf("comment %q does not contain %q", got.Comment, line)
		}
	}
}

// The command refuses to run outside a town, before it reads any bead.
func TestSpecEstimateRefusesOutsideATown(t *testing.T) {
	t.Parallel()
	err := runSpecEstimateFrom(&cobra.Command{}, []string{"gt-est"}, func() (string, error) {
		return "", errors.New("no workspace")
	})
	if err == nil {
		t.Fatal("a run with no town returned nil")
	}
}

// The command's production wiring, not only its refusal: the town is found, the
// estimator is handed the rig the bead's ID prefix routes to (specBeadRig), and
// the labels and the note land in the store the wiring was given.
func TestSpecEstimateWiringCarriesTheBeadsRigAndWritesTheStore(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	routes := `{"prefix":"gt-","path":"gastown/mayor/rig"}` + "\n"
	if err := os.WriteFile(filepath.Join(town, ".beads", "routes.jsonl"), []byte(routes), 0o644); err != nil {
		t.Fatal(err)
	}
	db := specEstimateSeed()
	stub := specEstimateOK()
	var gotRig, gotTownRoot string
	var storeFor []string
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)

	err := runSpecEstimateWired(cmd, []string{"gt-est"},
		func() (string, error) { return town, nil },
		func(townRoot, beadID string) specEstimateStore {
			storeFor = []string{townRoot, beadID}
			return db
		},
		func(ctx context.Context, deps estimate.Deps, issue *beads.Issue) (estimate.Result, error) {
			gotRig, gotTownRoot = deps.Rig, deps.TownRoot
			return stub.run(ctx, deps, issue)
		})
	if err != nil {
		t.Fatalf("runSpecEstimateWired: %v", err)
	}
	if gotRig != "gastown" {
		t.Errorf("the estimator got rig %q, want gastown (the rig the gt- prefix routes to)", gotRig)
	}
	// The prior reader reads where the run appends: the same town root.
	if gotTownRoot != town {
		t.Errorf("the estimator got town root %q, want %q", gotTownRoot, town)
	}
	if !slices.Equal(storeFor, []string{town, "gt-est"}) {
		t.Errorf("the store was built for %v, want the town and the bead", storeFor)
	}
	labels := specEstimateLabelsOn(t, db)
	for _, want := range []string{"sp:5", "sp-rung:shape-jev", "sp-minutes:6.3"} {
		if !slices.Contains(labels, want) {
			t.Errorf("labels = %v, want %s", labels, want)
		}
	}
	if comments := specEstimateCommentsOn(t, db); len(comments) != 1 || !strings.HasPrefix(comments[0], "SP ESTIMATE v1 sp:5 rung:shape-jev") {
		t.Errorf("comments = %v, want the one estimate note", comments)
	}
}

// writeSpecEstimateDaemon makes a temp town whose patrol config is body:
// mayor/daemon.json, the file daemon.ReadPatrolConfig loads.
func writeSpecEstimateDaemon(t *testing.T, body string) string {
	t.Helper()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, "mayor", "daemon.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return town
}

// The estimate's inputs come from the town's settings. Settings that do not
// parse refuse the run, and so does an embedder URL with no model. A town with
// no settings gets no embedder.
func TestSpecEstimateDepsReadTheTownSettings(t *testing.T) {
	t.Parallel()
	refused := []struct {
		name string
		body string
	}{
		{"settings do not parse", `{not json`},
		{"embedder URL with no model", `{"patrols":{"spec_dispatch":{"story_points":{"embedder_url":"http://host:11434"}}}}`},
	}
	for _, tc := range refused {
		town := writeSpecEstimateDaemon(t, tc.body)
		if _, err := specEstimateDeps(town, "gastown", io.Discard); err == nil {
			t.Errorf("%s: specEstimateDeps returned nil for settings it cannot use", tc.name)
		}
	}

	deps, err := specEstimateDeps(t.TempDir(), "gastown", io.Discard)
	if err != nil {
		t.Fatalf("specEstimateDeps with no settings: %v", err)
	}
	if deps.Embedder != nil {
		t.Errorf("embedder = %T, want none without an embedder URL", deps.Embedder)
	}
	if deps.Weights == nil || deps.Weights.Version() != "embedded v1" {
		t.Errorf("deps.Weights = %v, want the embedded weights a town with no runtime file gets", deps.Weights)
	}
	if deps.HMRunner == nil || deps.Rig != "gastown" {
		t.Errorf("deps = %+v, want hm and the rig", deps)
	}
}

// TestSpecEstimateDepsPairTheEmbedderWithTheRuntimeWeights checks the deps the
// estimate runs with pair one model: the embedder's reply dimension and the
// weights the estimate reads come from the town's runtime file, not the
// embedded one.
func TestSpecEstimateDepsPairTheEmbedderWithTheRuntimeWeights(t *testing.T) {
	t.Parallel()
	town := writeSpecEstimateDaemon(t, `{"patrols":{"spec_dispatch":{"story_points":{"embedder_url":"http://host:11434","embedder_model":"qwen3-embedding:4b-q8_0"}}}}`)
	f := specWeightsFile(t)
	setEmbeddingDim(t, f, 3)
	writeSpecEstimateRuntimeWeights(t, town, f)

	deps, err := specEstimateDeps(town, "gastown", io.Discard)
	if err != nil {
		t.Fatalf("specEstimateDeps: %v", err)
	}
	if deps.Weights == nil || deps.Weights.Version() != "runtime v1" {
		t.Fatalf("deps.Weights = %v, want the town's runtime weights", deps.Weights)
	}
	o, ok := deps.Embedder.(storypoints.OllamaEmbedder)
	if !ok {
		t.Fatalf("embedder is %T, want storypoints.OllamaEmbedder", deps.Embedder)
	}
	if o.Dim != 3 {
		t.Errorf("embedder dimension = %d, want the runtime ridge's 3", o.Dim)
	}
}

// TestSpecEstimateDepsRefuseARuntimeModelTheEmbedderCannotPair checks a town
// whose runtime file was fitted on another embedding model refuses the run
// rather than estimating with mixed models.
func TestSpecEstimateDepsRefuseARuntimeModelTheEmbedderCannotPair(t *testing.T) {
	t.Parallel()
	town := writeSpecEstimateDaemon(t, `{"patrols":{"spec_dispatch":{"story_points":{"embedder_url":"http://host:11434","embedder_model":"qwen3-embedding:4b-q8_0"}}}}`)
	f := specWeightsFile(t)
	f["embedding"].(map[string]any)["model"] = "other-embedding:1b"
	writeSpecEstimateRuntimeWeights(t, town, f)

	if _, err := specEstimateDeps(town, "gastown", io.Discard); err == nil {
		t.Fatal("specEstimateDeps accepted a runtime file fitted on another embedding model")
	}
}

// TestSpecEstimateEmbedderFromConfig checks the embedder is built from
// story_points: a URL with a model, nothing with no URL, and a refusal for a
// URL with no model or weights it cannot pair with. The reply dimension is the
// weights' own, so a town's runtime ridge is what the embedder's replies are
// checked against.
func TestSpecEstimateEmbedderFromConfig(t *testing.T) {
	t.Parallel()
	embedded := storypoints.Default()
	small := specWeights(t, specWeightsFile(t), func(f map[string]any) {
		setEmbeddingDim(t, f, 3)
	})
	tests := []struct {
		name    string
		sd      *config.SpecDispatchConfig
		w       storypoints.Weights
		wantNil bool
		wantErr bool
		wantDim int
	}{
		{"no spec_dispatch block", nil, embedded, true, false, 0},
		{"no story_points block", &config.SpecDispatchConfig{}, embedded, true, false, 0},
		{"story_points without a URL", &config.SpecDispatchConfig{StoryPoints: &config.StoryPointsConfig{EmbedderModel: "qwen3-embedding:4b-q8_0"}}, embedded, true, false, 0},
		{"URL with no model", &config.SpecDispatchConfig{StoryPoints: &config.StoryPointsConfig{EmbedderURL: "http://host:11434"}}, embedded, false, true, 0},
		{"URL and model", &config.SpecDispatchConfig{StoryPoints: &config.StoryPointsConfig{EmbedderURL: "http://host:11434", EmbedderModel: "qwen3-embedding:4b-q8_0"}}, embedded, false, false, embedded.EmbeddingDimension()},
		{"URL and model with a runtime ridge of another dimension", &config.SpecDispatchConfig{StoryPoints: &config.StoryPointsConfig{EmbedderURL: "http://host:11434", EmbedderModel: "qwen3-embedding:4b-q8_0"}}, small, false, false, 3},
		{"URL and model with weights that have no ridge", &config.SpecDispatchConfig{StoryPoints: &config.StoryPointsConfig{EmbedderURL: "http://host:11434", EmbedderModel: "qwen3-embedding:4b-q8_0"}}, storypoints.Weights{}, false, true, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			emb, err := specEstimateEmbedder(tc.sd, tc.w)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if (emb == nil) != tc.wantNil {
				t.Fatalf("embedder nil = %v, want %v", emb == nil, tc.wantNil)
			}
			if emb == nil {
				return
			}
			o, ok := emb.(storypoints.OllamaEmbedder)
			if !ok {
				t.Fatalf("embedder is %T, want storypoints.OllamaEmbedder", emb)
			}
			if o.URL != "http://host:11434" || o.Model != "qwen3-embedding:4b-q8_0" {
				t.Errorf("embedder = %+v, want the configured URL and model", o)
			}
			if o.Dim != tc.wantDim || o.Dim == 0 {
				t.Errorf("embedder dimension = %d, want %d", o.Dim, tc.wantDim)
			}
			if o.Timeout <= 0 || o.HTTP == nil {
				t.Errorf("embedder has no timeout or client: %+v", o)
			}
		})
	}
}

// TestSpecEstimateEmbedderRefusesAnotherModel checks a runtime file fitted on
// an embedding model other than the configured one is refused, naming both: the
// embedder that would send the vectors is not the one the ridge was fitted on.
func TestSpecEstimateEmbedderRefusesAnotherModel(t *testing.T) {
	t.Parallel()
	w := specWeights(t, specWeightsFile(t), func(f map[string]any) {
		f["embedding"].(map[string]any)["model"] = "other-embedding:1b"
	})
	sd := &config.SpecDispatchConfig{StoryPoints: &config.StoryPointsConfig{
		EmbedderURL:   "http://host:11434",
		EmbedderModel: "qwen3-embedding:4b-q8_0",
	}}
	_, err := specEstimateEmbedder(sd, w)
	if err == nil {
		t.Fatal("specEstimateEmbedder accepted weights fitted on another embedding model")
	}
	if !strings.Contains(err.Error(), "other-embedding:1b") || !strings.Contains(err.Error(), "qwen3-embedding:4b-q8_0") {
		t.Errorf("error %q does not name both embedding models", err)
	}
}

// specWeightsFile decodes the checked-in weights file, so a test can change one
// field and load the result back as a Weights value.
func specWeightsFile(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("../storypoints/weights.json")
	if err != nil {
		t.Fatalf("read the weights file: %v", err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("parse the weights file: %v", err)
	}
	return f
}

// specWeights loads f back into a Weights value after mutate has changed it.
func specWeights(t *testing.T, f map[string]any, mutate func(map[string]any)) storypoints.Weights {
	t.Helper()
	mutate(f)
	out, err := json.Marshal(f)
	if err != nil {
		t.Fatalf("encode the weights: %v", err)
	}
	w, err := storypoints.LoadWeights(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("load the weights: %v", err)
	}
	return w
}

// setEmbeddingDim gives f an embedding ridge of dim coefficients, so the loaded
// weights answer EmbeddingDimension dim.
func setEmbeddingDim(t *testing.T, f map[string]any, dim int) {
	t.Helper()
	embedding, ok := f["embedding"].(map[string]any)
	if !ok {
		t.Fatal("the weights file has no embedding block")
	}
	coef := make([]any, dim)
	for i := range coef {
		coef[i] = 0.1
	}
	embedding["dim"] = dim
	embedding["coef"] = coef
}

// specEstimateLogTime is the fixed instant the estimate-log appender stamps its
// records with in a test.
func specEstimateLogTime() time.Time {
	return time.Date(2026, 11, 14, 12, 30, 0, 0, time.UTC)
}

// specEstimateWithFeatures is an estimate whose log line can be checked in every
// field: a distinct shape, embedding and component minutes.
func specEstimateWithFeatures() *specEstimateStub {
	stub := specEstimateOK()
	stub.result.Shape = storypoints.Shape{
		Boxes: 3, Paths: 4, Pkgs: 2, DLen: 7.6, NCons: 2, NLab: 5,
		PodEng: 1, Tests: 3, NBt: 13, RigGT: 1, RigDV: 0, IsHaiku: 0.5,
	}
	stub.result.Embedding = []float32{0.25, -1.5, 3}
	shape, embed, jev := 5.5, 7.25, 6.0
	stub.result.ComponentMinutes = estimate.ComponentMinutes{Shape: &shape, Embed: &embed, Jev: &jev}
	stub.result.WeightsVersion = "embedded v1"
	return stub
}

// specEstimateLogRunner is the runner a log test drives: the stub estimate and
// the production appender under town, stamped with the fixed time.
func specEstimateLogRunner(stub *specEstimateStub, town string) specEstimateRunner {
	run := specEstimateRunnerFor(stub)
	run.Log = specEstimateAppendLog(town, specEstimateLogTime)
	return run
}

// TestSpecEstimateAppendsOneLogLine: an estimate appends one estimate-log line
// carrying the hash of the text it read, the features and the blended minutes.
func TestSpecEstimateAppendsOneLogLine(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	db := specEstimateSeed()
	stub := specEstimateWithFeatures()

	var out bytes.Buffer
	if err := runSpecEstimateOn(&out, "gt-est", db, specEstimateOpts{}, specEstimateLogRunner(stub, town)); err != nil {
		t.Fatalf("runSpecEstimateOn: %v", err)
	}

	records, malformed, err := estlog.Read(town)
	if err != nil {
		t.Fatalf("read the estimate log: %v", err)
	}
	if malformed != 0 {
		t.Fatalf("malformed lines = %d, want none", malformed)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want the one estimate", len(records))
	}
	got := records[0]
	if got.BeadID != "gt-est" {
		t.Errorf("BeadID = %q, want gt-est", got.BeadID)
	}
	if want := specEstimateHashOf(t, db); got.DescriptionHash != want {
		t.Errorf("DescriptionHash = %q, want %q", got.DescriptionHash, want)
	}
	wantShape := estlog.Shape{
		Boxes: 3, Paths: 4, Pkgs: 2, DLen: 7.6, NCons: 2, NLab: 5,
		PodEng: 1, Tests: 3, NBt: 13, RigGT: 1, RigDV: 0, IsHaiku: 0.5,
	}
	if got.Shape != wantShape {
		t.Errorf("Shape = %+v, want %+v", got.Shape, wantShape)
	}
	if !slices.Equal(got.Embedding, stub.result.Embedding) {
		t.Errorf("Embedding = %v, want %v", got.Embedding, stub.result.Embedding)
	}
	for name, pair := range map[string]struct{ got, want *float64 }{
		"shape": {got.Minutes.Shape, stub.result.ComponentMinutes.Shape},
		"embed": {got.Minutes.Embed, stub.result.ComponentMinutes.Embed},
		"jev":   {got.Minutes.Jev, stub.result.ComponentMinutes.Jev},
	} {
		if pair.got == nil || pair.want == nil || *pair.got != *pair.want {
			t.Errorf("%s minutes = %v, want %v", name, pair.got, pair.want)
		}
	}
	if got.BlendedMinutes != stub.result.Minutes {
		t.Errorf("BlendedMinutes = %v, want %v", got.BlendedMinutes, stub.result.Minutes)
	}
	if got.WeightsVersion != "embedded v1" {
		t.Errorf("WeightsVersion = %q, want embedded v1", got.WeightsVersion)
	}
	if !got.Time.Equal(specEstimateLogTime()) {
		t.Errorf("Time = %v, want %v", got.Time, specEstimateLogTime())
	}
}

// TestSpecEstimateLogCarriesDeclaredLines: the estimate-log row carries the
// added-line count the bead's Size section declares, so an eval can join the
// declared size to the landed time. A Size section with no Change line, or two
// that state different numbers, writes no declared count.
func TestSpecEstimateLogCarriesDeclaredLines(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		size string
		want float64
	}{
		{"one Change line", "One worker.\nChange: at most 40 added lines in 2 files.", 40},
		{"no Change line", "One worker.", 0},
		{"two different Change numbers", "Change: at most 40 added lines.\nChange: at most 90 added lines.", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			db := specEstimateSeed()
			body := strings.Replace(specEstimateBody, "One worker.", tc.size, 1)
			if err := db.Update("gt-est", beads.UpdateOptions{Description: &body}); err != nil {
				t.Fatalf("set the bead's Size section: %v", err)
			}
			stub := specEstimateWithFeatures()
			stub.declaredFromText = true

			if err := runSpecEstimateOn(io.Discard, "gt-est", db, specEstimateOpts{}, specEstimateLogRunner(stub, town)); err != nil {
				t.Fatalf("runSpecEstimateOn: %v", err)
			}

			records, malformed, err := estlog.Read(town)
			if err != nil {
				t.Fatalf("read the estimate log: %v", err)
			}
			if malformed != 0 {
				t.Fatalf("malformed lines = %d, want none", malformed)
			}
			if len(records) != 1 {
				t.Fatalf("records = %d, want the one estimate", len(records))
			}
			if got := records[0].DeclaredLines; got != tc.want {
				t.Errorf("DeclaredLines = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSpecEstimateLogsOneLineForEachBeadAndHash: a forced second estimate of
// the same text appends nothing, so the log keeps one line per bead and hash
// however often the bead is re-estimated.
func TestSpecEstimateLogsOneLineForEachBeadAndHash(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	db := specEstimateSeed()
	stub := specEstimateOK()
	run := specEstimateLogRunner(stub, town)
	for i := 0; i < 2; i++ {
		if err := runSpecEstimateOn(io.Discard, "gt-est", db, specEstimateOpts{Force: true}, run); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}
	if stub.calls != 2 {
		t.Fatalf("the estimate ran %d time(s), want 2: a forced rerun must reach the log", stub.calls)
	}
	records, _, err := estlog.Read(town)
	if err != nil {
		t.Fatalf("read the estimate log: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want the one line for the bead and hash", len(records))
	}
}

// TestSpecEstimateLogFailureIsOneLineAndKeepsTheEstimate: a log that cannot be
// written is one reported line; the estimate's labels are on the bead, its
// note is left for the retry, and the run succeeds.
func TestSpecEstimateLogFailureIsOneLineAndKeepsTheEstimate(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// A regular file where the log's directory goes makes every append fail.
	if err := os.WriteFile(filepath.Join(town, ".runtime"), []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("write %s: %v", filepath.Join(town, ".runtime"), err)
	}
	db := specEstimateSeed()
	stub := specEstimateOK()

	var out bytes.Buffer
	if err := runSpecEstimateOn(&out, "gt-est", db, specEstimateOpts{}, specEstimateLogRunner(stub, town)); err != nil {
		t.Fatalf("runSpecEstimateOn: %v", err)
	}
	labels := specEstimateLabelsOn(t, db)
	for _, want := range []string{"sp:5", "sp-rung:shape-jev", "sp-minutes:6.3"} {
		if !slices.Contains(labels, want) {
			t.Errorf("labels = %v, want %s", labels, want)
		}
	}
	// A note naming the hash would record the missed line as appended, so the
	// bead keeps no note until the retry writes one with the line (gt-l5buel).
	if comments := specEstimateCommentsOn(t, db); len(comments) != 0 {
		t.Fatalf("comments = %d, want none: the note waits for the log line", len(comments))
	}
	var logLines []string
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "story points estimate log") {
			logLines = append(logLines, line)
		}
	}
	if len(logLines) != 1 {
		t.Fatalf("estimate-log lines = %v, want exactly one", logLines)
	}
}

// TestSpecEstimateLogFailureIsRetriedOnTheNextRun: a failed append leaves the
// bead without its note, so the next estimate appends the line it missed and
// then records the hash. A note written on the failed run would read as
// unchanged forever (gt-l5buel).
func TestSpecEstimateLogFailureIsRetriedOnTheNextRun(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	blocked := filepath.Join(town, ".runtime")
	// A regular file where the log's directory goes makes every append fail.
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("write %s: %v", blocked, err)
	}
	db := specEstimateSeed()
	stub := specEstimateOK()
	run := specEstimateLogRunner(stub, town)

	if err := runSpecEstimateOn(io.Discard, "gt-est", db, specEstimateOpts{}, run); err != nil {
		t.Fatalf("run with the log blocked: %v", err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatalf("unblock the log: %v", err)
	}
	if err := runSpecEstimateOn(io.Discard, "gt-est", db, specEstimateOpts{}, run); err != nil {
		t.Fatalf("retry run: %v", err)
	}
	if stub.calls != 2 {
		t.Fatalf("the estimate ran %d time(s), want 2: the retry estimates the bead again", stub.calls)
	}
	records, _, err := estlog.Read(town)
	if err != nil {
		t.Fatalf("read the estimate log: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want the one line the retry appended", len(records))
	}
	if comments := specEstimateCommentsOn(t, db); len(comments) != 1 {
		t.Fatalf("comments after the retry = %d, want the one estimate note", len(comments))
	}
}

// TestSpecEstimateChangedTextAppendsASecondLine: a bead whose sections changed
// since its note is estimated again and appends a second line, so the log keeps
// the features of the text the second estimate read.
func TestSpecEstimateChangedTextAppendsASecondLine(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	db := specEstimateSeed()
	stub := specEstimateWithFeatures()
	run := specEstimateLogRunner(stub, town)
	if err := runSpecEstimateOn(io.Discard, "gt-est", db, specEstimateOpts{}, run); err != nil {
		t.Fatalf("first run: %v", err)
	}
	changed := strings.Replace(specEstimateBody, "One worker.", "Two workers.", 1)
	if err := db.Update("gt-est", beads.UpdateOptions{Description: &changed}); err != nil {
		t.Fatalf("change the bead's size section: %v", err)
	}
	if err := runSpecEstimateOn(io.Discard, "gt-est", db, specEstimateOpts{}, run); err != nil {
		t.Fatalf("run after the change: %v", err)
	}
	records, _, err := estlog.Read(town)
	if err != nil {
		t.Fatalf("read the estimate log: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want one line per hash", len(records))
	}
	if records[0].DescriptionHash == records[1].DescriptionHash {
		t.Fatalf("both lines hash %q, want the changed text's own hash", records[0].DescriptionHash)
	}
	if want := specEstimateHashOf(t, db); records[1].DescriptionHash != want {
		t.Errorf("the second line's hash = %q, want the changed text's %q", records[1].DescriptionHash, want)
	}
}

// specEstimatePriorStub answers from deps.Prior when the run wired one, as
// estimate.Estimate does, summing the logged component minutes, the seed's 6.3.
type specEstimatePriorStub struct {
	calls      int
	priorWired bool
}

func (s *specEstimatePriorStub) run(_ context.Context, deps estimate.Deps, issue *beads.Issue) (estimate.Result, error) {
	s.calls++
	s.priorWired = deps.Prior != nil
	r := estimate.Result{Points: 8, Minutes: 20, Inputs: []string{"shape"}, Rung: "shape"}
	if s.priorWired {
		if prior, ok := deps.Prior(issue.ID, estimate.SectionHash(issue)); ok {
			r = estimate.Result{Points: 5, Minutes: prior.Embed + prior.Jev, Inputs: []string{"shape", "embed", "jev"}, Rung: "all"}
		}
	}
	r.Hash = estimate.SectionHash(issue)
	return r, nil
}

// specEstimateCountingEmbedder counts the embedder calls a run makes. It
// answers every call with an error, so a run that asks it again records a
// skipped embed input and no number from the embedder.
type specEstimateCountingEmbedder struct {
	calls int
}

func (e *specEstimateCountingEmbedder) Embed(context.Context, string) ([]float32, error) {
	e.calls++
	return nil, errors.New("the embedder was asked for text the log already has")
}

// TestSpecEstimateForceReusesLoggedMinutes: a forced re-estimate of text whose
// latest note already names its hash runs the real estimator, which reuses the
// embed minutes the log recorded for that hash: the embedder is not asked, and
// the estimate's embed minutes are the logged ones.
func TestSpecEstimateForceReusesLoggedMinutes(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	db := specEstimateSeed()
	hash := specEstimateHashOf(t, db)
	if err := db.AddComment("gt-est", "SP ESTIMATE v1 sp:5 rung:all hash:"+hash); err != nil {
		t.Fatal(err)
	}
	w := storypoints.Default()
	embed, jev := 4.0, 2.3
	if err := estlog.Append(town, estlog.Record{BeadID: "gt-est", DescriptionHash: hash, WeightsVersion: w.Version(), Minutes: estlog.Minutes{Embed: &embed, Jev: &jev}, BlendedMinutes: 6.3}); err != nil {
		t.Fatalf("append the logged estimate: %v", err)
	}
	emb := &specEstimateCountingEmbedder{}
	var got estimate.Result
	calls := 0
	run := specEstimateRunner{
		Estimate: func(ctx context.Context, deps estimate.Deps, issue *beads.Issue) (estimate.Result, error) {
			calls++
			r, err := estimate.Estimate(ctx, deps, issue)
			got = r
			return r, err
		},
		Deps: func() (estimate.Deps, error) {
			return estimate.Deps{TownRoot: town, Weights: &w, Embedder: emb, Prior: specEstimatePrior(town, io.Discard)}, nil
		},
	}
	var out bytes.Buffer
	if err := runSpecEstimateOn(&out, "gt-est", db, specEstimateOpts{Force: true}, run); err != nil {
		t.Fatalf("runSpecEstimateOn: %v", err)
	}
	if calls != 1 || emb.calls != 0 {
		t.Fatalf("estimate calls = %d, embedder calls = %d: a forced re-estimate must reuse the logged embed minutes", calls, emb.calls)
	}
	if got.ComponentMinutes.Embed == nil || *got.ComponentMinutes.Embed != embed {
		t.Fatalf("embed minutes = %v, want the logged %v", got.ComponentMinutes.Embed, embed)
	}
	minutes := strconv.FormatFloat(specEstimateMinutes(got.Minutes), 'f', -1, 64)
	wantLine := "gt-est: sp:" + strconv.Itoa(got.Points) + " rung:" + got.Rung + " minutes:" + minutes
	if labels := specEstimateLabelsOn(t, db); !strings.Contains(out.String(), wantLine) || !slices.Contains(labels, "sp-minutes:"+minutes) {
		t.Errorf("output = %q, labels = %v, want the estimate the run returned, %q", out.String(), labels, wantLine)
	}
}

// TestSpecEstimateNewTextReadsNoLog: a bead whose latest note names another
// hash, or that has no note, is estimated afresh and its deps carry no Prior.
func TestSpecEstimateNewTextReadsNoLog(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	embed, jev := 4.0, 2.3
	if err := estlog.Append(town, estlog.Record{BeadID: "gt-est", DescriptionHash: "deadbeef", Minutes: estlog.Minutes{Embed: &embed, Jev: &jev}}); err != nil {
		t.Fatalf("append the logged estimate: %v", err)
	}
	for name, note := range map[string]string{"no note": "", "another hash": "SP ESTIMATE v1 sp:5 rung:all hash:deadbeef"} {
		t.Run(name, func(t *testing.T) {
			db := specEstimateSeed()
			if note != "" {
				if err := db.AddComment("gt-est", note); err != nil {
					t.Fatal(err)
				}
			}
			stub := &specEstimatePriorStub{}
			run := specEstimateRunner{Estimate: stub.run, Deps: func() (estimate.Deps, error) { return estimate.Deps{TownRoot: town}, nil }}
			var out bytes.Buffer
			if err := runSpecEstimateOn(&out, "gt-est", db, specEstimateOpts{}, run); err != nil {
				t.Fatalf("runSpecEstimateOn: %v", err)
			}
			if stub.calls != 1 || stub.priorWired {
				t.Fatalf("estimate calls = %d, prior wired = %v: new text is estimated afresh with no Prior", stub.calls, stub.priorWired)
			}
			if !strings.Contains(out.String(), "gt-est: sp:8 rung:shape minutes:20") {
				t.Errorf("output = %q, want the fresh estimate", out.String())
			}
		})
	}
}

// TestSpecEstimateNeighborMinutesLedger: a neighbor's landed time reaches the
// note through the deps the estimate command builds, read from the rig's
// landing ledger. The neighbor landed twice, so the newer record's 870s (14.5
// min) is the one the note prints, and a record naming another rig is not its
// time.
func TestSpecEstimateNeighborMinutesLedger(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path, err := landings.Path(town, "gastown")
	if err != nil {
		t.Fatalf("landings.Path: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("making the landings directory: %v", err)
	}
	ledger := `{"bead":"gt-neighbor","rig":"gastown","landed_at":"2026-11-01T10:00:00Z","polecat_secs":1800}
{"bead":"gt-neighbor","rig":"gastown","landed_at":"2026-11-02T10:00:00Z","polecat_secs":870}
{"bead":"gt-foreign","rig":"devops","landed_at":"2026-11-02T10:00:00Z","polecat_secs":600}
`
	if err := os.WriteFile(path, []byte(ledger), 0o644); err != nil {
		t.Fatalf("writing the ledger: %v", err)
	}

	deps, err := specEstimateDeps(town, "gastown", io.Discard)
	if err != nil {
		t.Fatalf("specEstimateDeps: %v", err)
	}
	deps.HMRunner = func(context.Context, []string) ([]byte, error) {
		return []byte(`[{"rank":1,"score":0.9,"kind":"bead","rig":"gastown","id":"gt-neighbor","title":"the neighbor"},` +
			`{"rank":2,"score":0.8,"kind":"bead","rig":"gastown","id":"gt-foreign","title":"the foreign bead"}]`), nil
	}
	issue := &beads.Issue{ID: "gt-est", Title: "estimate me", Status: "open", Description: specEstimateBody}
	got, err := estimate.Estimate(context.Background(), deps, issue)
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	for _, want := range []string{
		"gt-neighbor (gastown) the neighbor (took 14.5 min)",
		"gt-foreign (gastown) the foreign bead (no time recorded)",
	} {
		if !strings.Contains(estimate.Note(got), want) {
			t.Fatalf("note %q does not carry %q", estimate.Note(got), want)
		}
	}
}

// TestSpecEstimateNeighborMinutesUnreadable: a ledger that cannot be read, or a
// rig name that names none, leaves the estimate as it is and logs one line per rig.
func TestSpecEstimateNeighborMinutesUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	reads := 0
	read := func(townRoot, rig string) ([]landings.Record, error) {
		reads++
		if rig == "devops" {
			return nil, errors.New("landings file is locked")
		}
		return readSpecLedger(townRoot, rig)
	}
	deps, err := specEstimateDeps(town, "gastown", io.Discard)
	if err != nil {
		t.Fatalf("specEstimateDeps: %v", err)
	}
	deps.HMRunner = func(context.Context, []string) ([]byte, error) {
		return []byte(`[{"rank":1,"score":0.9,"kind":"bead","rig":"devops","id":"dv-1","title":"first"},{"rank":2,"score":0.8,"kind":"bead","rig":"devops","id":"dv-2","title":"second"},{"rank":3,"score":0.7,"kind":"bead","rig":"a/b","id":"x-1","title":"third"}]`), nil
	}
	base, err := estimate.Estimate(context.Background(), deps, &beads.Issue{ID: "gt-est", Title: "estimate me", Status: "open", Description: specEstimateBody})
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	var logged bytes.Buffer
	deps.NeighborMinutes = specEstimateNeighborMinutes(read, town, &logged)
	got, err := estimate.Estimate(context.Background(), deps, &beads.Issue{ID: "gt-est", Title: "estimate me", Status: "open", Description: specEstimateBody})
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	if reads == 0 || estimate.Note(got) != estimate.Note(base) {
		t.Errorf("reads = %d, note %q, want the reader called and the note %q", reads, estimate.Note(got), estimate.Note(base))
	}
	if lines := strings.Count(logged.String(), "\n"); lines != 2 || !strings.Contains(logged.String(), "rig devops") || !strings.Contains(logged.String(), "rig a/b") {
		t.Errorf("log = %q, want one line each for rig devops and rig a/b", logged.String())
	}
}

// TestSpecEstimateNeighborMinutesReadOnce: each rig's ledger is read once for all
// of its neighbors, and an unreadable one is logged once.
func TestSpecEstimateNeighborMinutesReadOnce(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path, err := landings.Path(town, "gastown")
	if err != nil {
		t.Fatalf("landings.Path: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("making the landings directory: %v", err)
	}
	ledger := `{"bead":"gt-neighbor","rig":"gastown","landed_at":"2026-11-02T10:00:00Z","polecat_secs":870}` + "\n"
	if err := os.WriteFile(path, []byte(ledger), 0o644); err != nil {
		t.Fatalf("writing the ledger: %v", err)
	}
	reads := map[string]int{}
	read := func(townRoot, rig string) ([]landings.Record, error) {
		reads[rig]++
		if rig == "devops" {
			return nil, errors.New("landings file is locked")
		}
		return readSpecLedger(townRoot, rig)
	}
	var logged bytes.Buffer
	minutes := specEstimateNeighborMinutes(read, town, &logged)
	for _, id := range []string{"gt-neighbor", "gt-other", "gt-third"} {
		minutes("gastown", id)
	}
	minutes("devops", "dv-1")
	minutes("devops", "dv-2")
	if reads["gastown"] != 1 || reads["devops"] != 1 {
		t.Errorf("reads = %v, want one read of each rig", reads)
	}
	if got, ok := minutes("gastown", "gt-neighbor"); !ok || got != 14.5 {
		t.Errorf("gt-neighbor = %v, %v, want 14.5 minutes from the cached ledger", got, ok)
	}
	if n := strings.Count(logged.String(), "\n"); n != 1 || !strings.Contains(logged.String(), "rig devops") {
		t.Errorf("log = %q, want one line for the unreadable rig devops", logged.String())
	}
}

// TestSpecEstimateNeighborMinutesNoTime: a neighbor whose newest landing record
// has a bound flag, no polecat_secs, or no record in the rig's ledger shows "no
// time recorded" in the note, never a time. An older timed record does not stand
// in for a newer bound one.
func TestSpecEstimateNeighborMinutesNoTime(t *testing.T) {
	t.Parallel()
	const neighbor = `{"bead":"gt-neighbor","rig":"gastown","landed_at":"2026-11-02T10:00:00Z"`
	tests := []struct {
		name   string
		ledger string
	}{
		{
			name:   "lower bound on the newest record",
			ledger: neighbor + `,"polecat_secs":870,"polecat_lower_bound":true}`,
		},
		{
			name:   "upper bound on the newest record",
			ledger: neighbor + `,"polecat_secs":870,"polecat_upper_bound":true}`,
		},
		{
			name: "newest bound, an older record timed",
			ledger: `{"bead":"gt-neighbor","rig":"gastown","landed_at":"2026-11-01T10:00:00Z","polecat_secs":1800}` + "\n" +
				neighbor + `,"polecat_secs":870,"polecat_upper_bound":true}`,
		},
		{
			name:   "newest record with no polecat_secs",
			ledger: neighbor + `}`,
		},
		{
			name:   "no record for the neighbor",
			ledger: `{"bead":"gt-other","rig":"gastown","landed_at":"2026-11-02T10:00:00Z","polecat_secs":600}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			path, err := landings.Path(town, "gastown")
			if err != nil {
				t.Fatalf("landings.Path: %v", err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatalf("making the landings directory: %v", err)
			}
			if err := os.WriteFile(path, []byte(tc.ledger+"\n"), 0o644); err != nil {
				t.Fatalf("writing the ledger: %v", err)
			}

			deps, err := specEstimateDeps(town, "gastown", io.Discard)
			if err != nil {
				t.Fatalf("specEstimateDeps: %v", err)
			}
			deps.HMRunner = func(context.Context, []string) ([]byte, error) {
				return []byte(`[{"rank":1,"score":0.9,"kind":"bead","rig":"gastown","id":"gt-neighbor","title":"the neighbor"}]`), nil
			}
			got, err := estimate.Estimate(context.Background(), deps, &beads.Issue{ID: "gt-est", Title: "estimate me", Status: "open", Description: specEstimateBody})
			if err != nil {
				t.Fatalf("Estimate: %v", err)
			}
			want := "gt-neighbor (gastown) the neighbor (no time recorded)"
			if !strings.Contains(estimate.Note(got), want) {
				t.Fatalf("note %q does not carry %q", estimate.Note(got), want)
			}
		})
	}
}

// TestSpecEstimateLogCarriesDeclaredMinutes: the estimate-log row carries the
// declared-lines curve's minutes when the estimate averaged them, and the row
// omits the field when the estimate had no declared term.
func TestSpecEstimateLogCarriesDeclaredMinutes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		minutes *float64
	}{
		{"declared term", ptr(12.14)},
		{"no declared term", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			stub := specEstimateWithFeatures()
			stub.result.ComponentMinutes.Declared = tc.minutes

			if err := runSpecEstimateOn(io.Discard, "gt-est", specEstimateSeed(), specEstimateOpts{}, specEstimateLogRunner(stub, town)); err != nil {
				t.Fatalf("runSpecEstimateOn: %v", err)
			}

			records, malformed, err := estlog.Read(town)
			if err != nil {
				t.Fatalf("read the estimate log: %v", err)
			}
			if malformed != 0 {
				t.Fatalf("malformed lines = %d, want none", malformed)
			}
			if len(records) != 1 {
				t.Fatalf("records = %d, want the one estimate", len(records))
			}
			got := records[0].Minutes.Declared
			switch {
			case tc.minutes == nil && got != nil:
				t.Errorf("Minutes.Declared = %v, want it omitted", *got)
			case tc.minutes != nil && (got == nil || *got != *tc.minutes):
				t.Errorf("Minutes.Declared = %v, want %v", got, *tc.minutes)
			}

			line, err := os.ReadFile(estlog.Path(town))
			if err != nil {
				t.Fatalf("read %s: %v", estlog.Path(town), err)
			}
			if hasKey := strings.Contains(string(line), `"declared":`); hasKey != (tc.minutes != nil) {
				t.Errorf("log line %q carries a declared key = %v, want %v", line, hasKey, tc.minutes != nil)
			}
		})
	}
}

// writeSpecEstimateRuntimeWeights writes f as town's runtime weights file.
func writeSpecEstimateRuntimeWeights(t *testing.T, town string, f map[string]any) {
	t.Helper()
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatalf("encode the runtime weights: %v", err)
	}
	dir := filepath.Join(town, ".runtime", "storypoints")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "weights.json"), data, 0o644); err != nil {
		t.Fatalf("write the runtime weights: %v", err)
	}
}
