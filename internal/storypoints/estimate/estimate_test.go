package estimate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/hmhints"
	"github.com/steveyegge/gastown/internal/storypoints"
	"github.com/steveyegge/gastown/internal/storypoints/nearest"
)

// fakeEmbedder answers with vec, or err.
type fakeEmbedder struct {
	vec []float32
	err error
}

func (f fakeEmbedder) Embed(context.Context, string) ([]float32, error) {
	return f.vec, f.err
}

// cancelEmbedder cancels the estimate's context while the embed input is built,
// then reports the cancellation as its error.
type cancelEmbedder context.CancelFunc

func (c cancelEmbedder) Embed(ctx context.Context, _ string) ([]float32, error) {
	c()
	return nil, ctx.Err()
}

// fakeHM runs hm: out is its stdout, err its failure.
type fakeHM struct {
	out []byte
	err error
}

func (f fakeHM) runner() hmhints.Runner {
	return func(context.Context, []string) ([]byte, error) {
		return f.out, f.err
	}
}

// beadHits is hm's reply for two beads: one gastown, one devops.
const beadHits = `[
  {"rank":1,"score":0.9,"kind":"bead","rig":"gastown","id":"gt-a","title":"first neighbor"},
  {"rank":2,"score":0.8,"kind":"bead","rig":"devops","id":"dv-b","title":"second neighbor"}
]`

// sampleBead is a bead with every section the estimate reads.
func sampleBead() *beads.Issue {
	return &beads.Issue{
		ID:       "gt-sample",
		Title:    "story points: the Estimate function",
		Status:   "open",
		Type:     "task",
		Priority: 2,
		Description: "## Goal\nCombine the inputs into one estimate.\n\n" +
			"## Constraints\n- Create internal/storypoints/estimate.\n\n" +
			"## Size\nOne worker.\n\n" +
			"## Acceptance\n- [ ] A test exists.\n",
		AcceptanceCriteria: "- [ ] The gate passes.",
	}
}

// workingDeps returns every dependency wired to a fake that succeeds. The
// embedding vector is the weights' dimension of zeros, which the ridge accepts.
func workingDeps() Deps {
	w := storypoints.Default()
	return Deps{
		Embedder: fakeEmbedder{vec: make([]float32, w.EmbeddingDimension())},
		HMRunner: fakeHM{out: []byte(beadHits)}.runner(),
		Rig:      "gastown",
	}
}

// TestEstimateShapeAndEmbedInputs: with every dependency wired, the estimate is
// the shape-embed rung, built from shape and embed alone, and its minutes are
// the shape-embed blend of those two inputs.
func TestEstimateShapeAndEmbedInputs(t *testing.T) {
	t.Parallel()
	issue := sampleBead()
	got, err := Estimate(context.Background(), workingDeps(), issue)
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}

	if got.Rung != "shape-embed" {
		t.Fatalf("rung = %q, want shape-embed", got.Rung)
	}
	if want := []string{"shape", "embed"}; !slices.Equal(got.Inputs, want) {
		t.Fatalf("inputs = %v, want %v", got.Inputs, want)
	}
	if len(got.Skipped) != 0 {
		t.Fatalf("skipped = %+v, want none", got.Skipped)
	}
	if got.NeighborsSkipped != "" {
		t.Fatalf("neighborsSkipped = %q, want empty", got.NeighborsSkipped)
	}
	if len(got.Neighbors) != 2 || got.Neighbors[0].ID != "gt-a" || got.Neighbors[1].ID != "dv-b" {
		t.Fatalf("neighbors = %+v, want gt-a then dv-b", got.Neighbors)
	}

	// The minutes are the shape-embed blend of the two inputs the estimate
	// builds itself, so a wiring error that feeds the wrong value fails here.
	w := storypoints.Default()
	shape, err := w.ShapeMinutes(storypoints.Features(storypoints.EstimateText(issue), "gastown", storypoints.SeatUnknown, w))
	if err != nil {
		t.Fatalf("shape minutes: %v", err)
	}
	embed, err := w.EmbeddingMinutes(make([]float32, w.EmbeddingDimension()))
	if err != nil {
		t.Fatalf("embedding minutes: %v", err)
	}
	wantBlend, err := storypoints.Blend(storypoints.Inputs{ShapeMinutes: &shape, EmbedMinutes: &embed, Weights: w})
	if err != nil {
		t.Fatalf("blend: %v", err)
	}
	if math.Abs(got.Minutes-wantBlend.Minutes) > 1e-9 {
		t.Fatalf("minutes = %v, want %v", got.Minutes, wantBlend.Minutes)
	}
	if want, err := storypoints.FromMinutes(got.Minutes); err != nil || got.Points != want {
		t.Fatalf("points = %d, want %d (%v)", got.Points, want, err)
	}
	if got.Hash != SectionHash(issue) {
		t.Fatalf("hash = %q, want %q", got.Hash, SectionHash(issue))
	}

	note := Note(got)
	first, _, _ := strings.Cut(note, "\n")
	wantFirst := fmt.Sprintf("SP ESTIMATE v1 sp:%d rung:shape-embed hash:%s", got.Points, got.Hash)
	if first != wantFirst {
		t.Fatalf("first line = %q, want %q", first, wantFirst)
	}
	if !regexp.MustCompile(`^SP ESTIMATE v1 sp:\d+ rung:[a-z-]+ hash:[0-9a-f]{64}$`).MatchString(first) {
		t.Fatalf("first line %q is not the note's format", first)
	}
	wantInputs := fmt.Sprintf("inputs: shape %.1f, embed %.1f", shape, embed)
	for _, line := range []string{
		wantInputs,
		"nearest beads: gt-a (gastown) first neighbor (no time recorded); dv-b (devops) second neighbor (no time recorded)",
	} {
		if !strings.Contains(note, line) {
			t.Fatalf("note %q does not contain %q", note, line)
		}
	}
	if !strings.Contains(note, "minutes: ") {
		t.Fatalf("note %q has no minutes line", note)
	}
	for _, skip := range got.Skipped {
		if !strings.Contains(note, "skipped "+skip.Input+": ") {
			t.Fatalf("note %q has no line for skipped %s", note, skip.Input)
		}
	}
}

// TestEstimateDoesNotAskJev: the estimate is the shape-embed rung, built from
// shape and embed alone, with no Jev minutes, and its minutes are the
// shape-embed blend of those two inputs.
func TestEstimateDoesNotAskJev(t *testing.T) {
	t.Parallel()
	issue := sampleBead()
	deps := workingDeps()

	got, err := Estimate(context.Background(), deps, issue)
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	if got.Rung != "shape-embed" {
		t.Fatalf("rung = %q, want shape-embed", got.Rung)
	}
	if want := []string{"shape", "embed"}; !slices.Equal(got.Inputs, want) {
		t.Fatalf("inputs = %v, want %v", got.Inputs, want)
	}
	if got.ComponentMinutes.Jev != nil {
		t.Fatalf("component jev minutes = %v, want none", *got.ComponentMinutes.Jev)
	}

	w := storypoints.Default()
	shape, err := w.ShapeMinutes(storypoints.Features(storypoints.EstimateText(issue), "gastown", storypoints.SeatUnknown, w))
	if err != nil {
		t.Fatalf("shape minutes: %v", err)
	}
	embed, err := w.EmbeddingMinutes(make([]float32, w.EmbeddingDimension()))
	if err != nil {
		t.Fatalf("embedding minutes: %v", err)
	}
	want, err := storypoints.Blend(storypoints.Inputs{ShapeMinutes: &shape, EmbedMinutes: &embed, Weights: w})
	if err != nil {
		t.Fatalf("blend: %v", err)
	}
	if math.Abs(got.Minutes-want.Minutes) > 1e-9 {
		t.Fatalf("minutes = %v, want the shape-embed blend %v", got.Minutes, want.Minutes)
	}
}

// TestEstimateResultCarriesTheFeaturesTheEstimatorRead: the result holds the
// shape features, the embedding vector and each component's minutes, so the
// estimate log records what the model saw rather than what the bead says later.
func TestEstimateResultCarriesTheFeaturesTheEstimatorRead(t *testing.T) {
	t.Parallel()
	issue := sampleBead()
	w := storypoints.Default()
	vec := make([]float32, w.EmbeddingDimension())
	vec[0], vec[1] = 0.25, -1.5
	deps := workingDeps()
	deps.Embedder = fakeEmbedder{vec: vec}

	got, err := Estimate(context.Background(), deps, issue)
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	wantShape := storypoints.Features(storypoints.EstimateText(issue), "gastown", storypoints.SeatUnknown, w)
	if got.Shape != wantShape {
		t.Fatalf("Shape = %+v, want %+v", got.Shape, wantShape)
	}
	if !slices.Equal(got.Embedding, vec) {
		t.Fatalf("Embedding = %v, want %v", got.Embedding, vec)
	}
	wantShapeMinutes, err := w.ShapeMinutes(wantShape)
	if err != nil {
		t.Fatalf("shape minutes: %v", err)
	}
	wantEmbedMinutes, err := w.EmbeddingMinutes(vec)
	if err != nil {
		t.Fatalf("embedding minutes: %v", err)
	}
	if got.ComponentMinutes.Shape == nil || *got.ComponentMinutes.Shape != wantShapeMinutes {
		t.Fatalf("component shape minutes = %v, want %v", got.ComponentMinutes.Shape, wantShapeMinutes)
	}
	if got.ComponentMinutes.Embed == nil || *got.ComponentMinutes.Embed != wantEmbedMinutes {
		t.Fatalf("component embed minutes = %v, want %v", got.ComponentMinutes.Embed, wantEmbedMinutes)
	}
	if got.ComponentMinutes.Jev != nil {
		t.Fatalf("component jev minutes = %v, want none: the estimate asks no Jev", *got.ComponentMinutes.Jev)
	}
}

// TestEstimateComponentsResult: a result carries the shape and embed minutes the
// inputs contributed, and a component the estimate did not have leaves its
// minutes nil and its embedding absent, so the log cannot record a number the
// estimate never made.
func TestEstimateComponentsResult(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		deps          func() Deps
		wantEmbedding bool
		wantEmbed     bool
	}{
		{"every input", workingDeps, true, true},
		{"no embedder", func() Deps {
			d := workingDeps()
			d.Embedder = nil
			return d
		}, false, false},
		{"the ridge refuses the vector", func() Deps {
			d := workingDeps()
			d.Embedder = fakeEmbedder{vec: []float32{1, 2, 3}}
			return d
		}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Estimate(context.Background(), tt.deps(), sampleBead())
			if err != nil {
				t.Fatalf("Estimate: %v", err)
			}
			if got.ComponentMinutes.Shape == nil {
				t.Fatal("component shape minutes are nil; every result has one")
			}
			if (got.Embedding != nil) != tt.wantEmbedding {
				t.Fatalf("Embedding = %v, want present = %v", got.Embedding, tt.wantEmbedding)
			}
			if (got.ComponentMinutes.Embed != nil) != tt.wantEmbed {
				t.Fatalf("component embed minutes = %v, want present = %v", got.ComponentMinutes.Embed, tt.wantEmbed)
			}
			if got.ComponentMinutes.Jev != nil {
				t.Fatalf("component jev minutes = %v, want none", *got.ComponentMinutes.Jev)
			}
		})
	}
}

// TestEstimateComponentJevIsTheBlendMapping: the minutes the log records for
// the Jev input are the ones the blend mapped, not a second mapping of the
// probability. The blend answers a number the weights do not map 0.5 to, so a
// separate mapping in the estimate fails here.
func TestEstimateComponentJevIsTheBlendMapping(t *testing.T) {
	t.Parallel()
	blendJev := 42.0
	blend := func(storypoints.Inputs) (storypoints.Blended, error) {
		return storypoints.Blended{
			Minutes:    6,
			Points:     3,
			Inputs:     []string{"shape", "jev"},
			Rung:       "shape-jev",
			JevMinutes: &blendJev,
		}, nil
	}
	got, err := estimateWith(context.Background(), workingDeps(), sampleBead(), blend)
	if err != nil {
		t.Fatalf("estimateWith: %v", err)
	}
	if got.ComponentMinutes.Jev == nil {
		t.Fatal("component jev minutes are nil; the estimate had a Jev input")
	}
	if *got.ComponentMinutes.Jev != blendJev {
		t.Fatalf("component jev minutes = %v, want the blend's %v", *got.ComponentMinutes.Jev, blendJev)
	}
}

// embedCounter is an embedder that answers vec and counts its calls.
type embedCounter struct {
	vec   []float32
	calls int
}

func (e *embedCounter) Embed(context.Context, string) ([]float32, error) {
	e.calls++
	return e.vec, nil
}

// TestEstimateReusesPriorMinutes: a bead whose text an earlier estimate priced
// with the same weights re-estimates to the same minutes, and the embedder is
// not called again. The prior's Jev minutes are not read: a Jev minutes value in
// the prior does not bring a Jev input into the blend.
func TestEstimateReusesPriorMinutes(t *testing.T) {
	t.Parallel()
	issue := sampleBead()
	emb := &embedCounter{vec: make([]float32, storypoints.Default().EmbeddingDimension())}
	deps := workingDeps()
	deps.Embedder = emb
	deps.Prior = func(id, hash string) (PriorMinutes, bool) {
		if id != issue.ID || hash != SectionHash(issue) {
			return PriorMinutes{}, false
		}
		return PriorMinutes{Embed: 12, Jev: 8, WeightsVersion: storypoints.Default().Version()}, true
	}
	first, err := Estimate(context.Background(), deps, issue)
	if err != nil {
		t.Fatalf("first Estimate: %v", err)
	}
	second, err := Estimate(context.Background(), deps, issue)
	if err != nil {
		t.Fatalf("second Estimate: %v", err)
	}
	if first.Minutes != second.Minutes {
		t.Fatalf("minutes = %v then %v, want the same for unchanged text", first.Minutes, second.Minutes)
	}
	if emb.calls != 0 {
		t.Fatalf("embedder calls = %d, want none for reused minutes", emb.calls)
	}
	if second.Embedding != nil {
		t.Fatalf("reused Embedding = %v, want nil", second.Embedding)
	}
	if second.ComponentMinutes.Embed == nil || *second.ComponentMinutes.Embed != 12 {
		t.Fatalf("component embed minutes = %v, want the prior 12", second.ComponentMinutes.Embed)
	}
	if second.ComponentMinutes.Jev != nil {
		t.Fatalf("component jev minutes = %v, want none: the prior's Jev is not read", *second.ComponentMinutes.Jev)
	}
	if second.Rung != "shape-embed" || !slices.Equal(second.Inputs, []string{"shape", "embed"}) {
		t.Fatalf("rung = %q inputs = %v, want shape-embed with shape, embed", second.Rung, second.Inputs)
	}
}

// TestEstimateIgnoresAbsentPrior: without a usable prior, the estimate builds the
// embed input as before, and the prior values it was not given are not read. A
// prior whose embed value is not valid is no prior, whatever its Jev value.
func TestEstimateIgnoresAbsentPrior(t *testing.T) {
	t.Parallel()
	base := estimateCounted(t, nil)
	cases := []struct {
		name  string
		prior func(string, string) (PriorMinutes, bool)
	}{
		{"nil prior", nil},
		{"not ok", func(string, string) (PriorMinutes, bool) { return PriorMinutes{Embed: 1e6, Jev: 1e6}, false }},
		{"embed not valid", func(string, string) (PriorMinutes, bool) { return PriorMinutes{Embed: 0, Jev: 8}, true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := estimateCounted(t, tc.prior)
			if got.res.Minutes != base.res.Minutes {
				t.Fatalf("minutes = %v, want %v as with no prior", got.res.Minutes, base.res.Minutes)
			}
			if got.embedCalls != 1 {
				t.Fatalf("embedder calls = %d, want one embed", got.embedCalls)
			}
			if got.res.Embedding == nil {
				t.Fatal("Embedding is nil; the estimate built its embed input")
			}
		})
	}
}

// TestEstimateIgnoresPriorOfOtherWeights: a prior made with other weights, or
// with no recorded weights version, is no prior. The embedder is asked as with
// no prior and the minutes match an estimate without one, so a reweighted model
// never reuses minutes it did not make.
func TestEstimateIgnoresPriorOfOtherWeights(t *testing.T) {
	t.Parallel()
	base := estimateCounted(t, nil)
	cases := []struct {
		name    string
		version string
	}{
		{"other version", "runtime v1"},
		{"empty version", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prior := func(string, string) (PriorMinutes, bool) {
				return PriorMinutes{Embed: 12, Jev: 8, WeightsVersion: tc.version}, true
			}
			got := estimateCounted(t, prior)
			if got.res.Minutes != base.res.Minutes {
				t.Fatalf("minutes = %v, want %v as with no prior", got.res.Minutes, base.res.Minutes)
			}
			if got.embedCalls != 1 {
				t.Fatalf("embedder calls = %d, want one embed as with no prior", got.embedCalls)
			}
		})
	}
}

// countedRun is one estimate of sampleBead with the embedder counted.
type countedRun struct {
	res        Result
	embedCalls int
}

// estimateCounted estimates sampleBead with prior as its Prior and a counting
// embedder.
func estimateCounted(t *testing.T, prior func(string, string) (PriorMinutes, bool)) countedRun {
	t.Helper()
	emb := &embedCounter{vec: make([]float32, storypoints.Default().EmbeddingDimension())}
	deps := workingDeps()
	deps.Embedder = emb
	deps.Prior = prior
	res, err := Estimate(context.Background(), deps, sampleBead())
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	return countedRun{res: res, embedCalls: emb.calls}
}

// TestEstimateSkippedInputs drives each way an optional input can fail: the rung
// falls, and the note names the input and the reason.
func TestEstimateSkippedInputs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		deps        func() Deps
		wantRung    string
		wantSkipped []string
		wantReason  map[string]string
	}{
		{
			name: "embedder fails",
			deps: func() Deps {
				d := workingDeps()
				d.Embedder = fakeEmbedder{err: errors.New("ollama is down")}
				return d
			},
			wantRung:    "shape",
			wantSkipped: []string{"embed"},
			wantReason:  map[string]string{"embed": "ollama is down"},
		},
		{
			name: "embedder answers the wrong dimension",
			deps: func() Deps {
				d := workingDeps()
				d.Embedder = fakeEmbedder{vec: []float32{1, 2, 3}}
				return d
			},
			wantRung:    "shape",
			wantSkipped: []string{"embed"},
			wantReason:  map[string]string{"embed": "embedding has 3 numbers"},
		},
		{
			name: "no embedder",
			deps: func() Deps {
				d := workingDeps()
				d.Embedder = nil
				return d
			},
			wantRung:    "shape",
			wantSkipped: []string{"embed"},
			wantReason:  map[string]string{"embed": "no embedder"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Estimate(context.Background(), tt.deps(), sampleBead())
			if err != nil {
				t.Fatalf("Estimate: %v", err)
			}
			if got.Rung != tt.wantRung {
				t.Fatalf("rung = %q, want %q", got.Rung, tt.wantRung)
			}
			var names []string
			for _, s := range got.Skipped {
				names = append(names, s.Input)
			}
			if !slices.Equal(names, tt.wantSkipped) {
				t.Fatalf("skipped = %v, want %v", names, tt.wantSkipped)
			}
			note := Note(got)
			first, _, _ := strings.Cut(note, "\n")
			wantFirst := fmt.Sprintf("SP ESTIMATE v1 sp:%d rung:%s hash:%s", got.Points, got.Rung, got.Hash)
			if first != wantFirst {
				t.Fatalf("first line = %q, want %q", first, wantFirst)
			}
			for _, s := range got.Skipped {
				line, ok := skippedLine(note, s.Input)
				if !ok {
					t.Fatalf("note %q has no skipped %s line", note, s.Input)
				}
				if !strings.Contains(line, tt.wantReason[s.Input]) {
					t.Fatalf("skipped %s line %q does not name the reason %q", s.Input, line, tt.wantReason[s.Input])
				}
			}
		})
	}
}

// TestEstimateNoteNamesNoJev: the note names no Jev input and no median, for a
// new text and for a Prior-served one.
func TestEstimateNoteNamesNoJev(t *testing.T) {
	t.Parallel()
	prior, fresh := workingDeps(), workingDeps()
	prior.Prior = func(string, string) (PriorMinutes, bool) {
		return PriorMinutes{Embed: 12, Jev: 8, WeightsVersion: storypoints.Default().Version()}, true
	}
	for _, deps := range []Deps{prior, fresh} {
		got, err := Estimate(context.Background(), deps, sampleBead())
		if err != nil {
			t.Fatalf("Estimate: %v", err)
		}
		if note := Note(got); strings.Contains(note, "jev") || strings.Contains(note, "median of") {
			t.Fatalf("note %q names a Jev input or median", note)
		}
	}
}

// TestEstimateNeighborsSkipped drives the one input whose loss is recorded
// separately: hm names past beads, so a missing hm leaves an estimate without
// neighbors and the note says why.
func TestEstimateNeighborsSkipped(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		runner     hmhints.Runner
		wantReason string
	}{
		{name: "no hm runner", runner: nil, wantReason: "no hm runner"},
		{
			name:       "hm fails",
			runner:     fakeHM{err: errors.New("hm: no such command")}.runner(),
			wantReason: "hm: no such command",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deps := workingDeps()
			deps.HMRunner = tt.runner
			got, err := Estimate(context.Background(), deps, sampleBead())
			if err != nil {
				t.Fatalf("Estimate: %v", err)
			}
			if got.Rung != "shape-embed" {
				t.Fatalf("rung = %q, want shape-embed; hm must not change the number", got.Rung)
			}
			if len(got.Neighbors) != 0 {
				t.Fatalf("neighbors = %+v, want none", got.Neighbors)
			}
			if !strings.Contains(got.NeighborsSkipped, tt.wantReason) {
				t.Fatalf("neighborsSkipped = %q, want it to name %q", got.NeighborsSkipped, tt.wantReason)
			}
			if want := "nearest beads unavailable: " + got.NeighborsSkipped; !strings.Contains(Note(got), want) {
				t.Fatalf("note %q has no line %q", Note(got), want)
			}
		})
	}
}

// TestEstimateNeighborDeadline: a context that ends during the neighbor step
// keeps the finished estimate and records why it names no neighbors, because
// that step only names past beads and never changes the number. A context that
// ends while an input is built still refuses the whole run (gt-zzbd92).
func TestEstimateNeighborDeadline(t *testing.T) {
	t.Parallel()
	t.Run("context ends while hm names neighbors", func(t *testing.T) {
		t.Parallel()
		baseline, err := Estimate(context.Background(), workingDeps(), sampleBead())
		if err != nil {
			t.Fatalf("Estimate(baseline): %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		deps := workingDeps()
		deps.HMRunner = func(context.Context, []string) ([]byte, error) {
			cancel()
			return nil, context.Canceled
		}
		got, err := Estimate(ctx, deps, sampleBead())
		if err != nil {
			t.Fatalf("Estimate: %v, want the finished estimate", err)
		}
		if got.Minutes != baseline.Minutes || got.Points != baseline.Points {
			t.Fatalf("minutes/points = %v/%d, want %v/%d from the uncancelled run",
				got.Minutes, got.Points, baseline.Minutes, baseline.Points)
		}
		if len(got.Neighbors) != 0 {
			t.Fatalf("neighbors = %+v, want none", got.Neighbors)
		}
		if !strings.Contains(got.NeighborsSkipped, context.Canceled.Error()) {
			t.Fatalf("neighborsSkipped = %q, want it to name %v", got.NeighborsSkipped, context.Canceled)
		}
	})

	t.Run("context ends while the embed input is built", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		deps := workingDeps()
		deps.Embedder = cancelEmbedder(cancel)
		got, err := Estimate(ctx, deps, sampleBead())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Estimate error = %v, want %v", err, context.Canceled)
		}
		if want := "embed input: " + context.Canceled.Error(); !strings.Contains(err.Error(), want) {
			t.Fatalf("Estimate error = %q, want it to name the input that did not answer (%q)", err, want)
		}
		if got.Points != 0 || got.Rung != "" || got.Hash != "" || len(got.Inputs) != 0 {
			t.Fatalf("Estimate = %+v, want no result", got)
		}
	})
}

// TestEstimateEndedContextKeepsUnnamedInput: when the context ended on a run
// where the embed input answered, or where an earlier estimate's embed value
// was reused, the refusal keeps today's text and names no input: no input
// failed to answer.
func TestEstimateEndedContextKeepsUnnamedInput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		deps func(cancel context.CancelFunc) Deps
	}{
		{"the embed input answered", func(cancel context.CancelFunc) Deps {
			cancel()
			return workingDeps()
		}},
		{"an earlier estimate's embed value was reused", func(cancel context.CancelFunc) Deps {
			cancel()
			deps := workingDeps()
			deps.Prior = func(string, string) (PriorMinutes, bool) {
				return PriorMinutes{Embed: 7, WeightsVersion: storypoints.Default().Version()}, true
			}
			return deps
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := Estimate(ctx, tt.deps(cancel), sampleBead())
			if want := "storypoints/estimate: context canceled"; err == nil || err.Error() != want {
				t.Fatalf("Estimate error = %v, want today's text %q", err, want)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Estimate error = %v, want %v", err, context.Canceled)
			}
		})
	}
}

// blockingEmbedder waits for the estimate's context to end, or for the test's
// own context stop to end, and reports that end as its error.
type blockingEmbedder struct{ stop context.Context }

func (b blockingEmbedder) Embed(ctx context.Context, _ string) ([]float32, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.stop.Done():
		return nil, b.stop.Err()
	}
}

// TestEstimateEmbedderBusy: a deadline that passes while the embedder has not
// answered refuses the estimate with ErrEmbedderBusy and the deadline error, so
// a caller can retry later. A canceled context keeps the context error alone
// (gt-ya0gs9).
func TestEstimateEmbedderBusy(t *testing.T) {
	t.Parallel()
	t.Run("deadline passes while the embedder blocks", func(t *testing.T) {
		t.Parallel()
		// A deadline already in the past ends the context at once; no clock is read.
		ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
		defer cancel()
		deps := workingDeps()
		deps.Embedder = blockingEmbedder{stop: t.Context()}
		_, err := Estimate(ctx, deps, sampleBead())
		if !errors.Is(err, ErrEmbedderBusy) {
			t.Fatalf("Estimate error = %v, want it to match %v", err, ErrEmbedderBusy)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Estimate error = %v, want it to match %v", err, context.DeadlineExceeded)
		}
	})
	t.Run("context canceled while the embedder blocks", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		deps := workingDeps()
		deps.Embedder = cancelEmbedder(cancel)
		_, err := Estimate(ctx, deps, sampleBead())
		if errors.Is(err, ErrEmbedderBusy) {
			t.Fatalf("Estimate error = %v, want no match for %v: the caller gave up", err, ErrEmbedderBusy)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Estimate error = %v, want it to match %v", err, context.Canceled)
		}
	})
}

func TestEstimateNearestLimit(t *testing.T) {
	t.Parallel()
	var hits []string
	for i := range 7 {
		hits = append(hits, fmt.Sprintf(`{"rank":%d,"score":0.9,"kind":"bead","rig":"gastown","id":"gt-%d","title":"bead %d"}`, i+1, i, i))
	}
	deps := workingDeps()
	deps.HMRunner = fakeHM{out: []byte("[" + strings.Join(hits, ",") + "]")}.runner()
	got, err := Estimate(context.Background(), deps, sampleBead())
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	if len(got.Neighbors) != neighborLimit {
		t.Fatalf("neighbors = %d, want %d", len(got.Neighbors), neighborLimit)
	}
}

func TestEstimateNeighborsNone(t *testing.T) {
	t.Parallel()
	deps := workingDeps()
	deps.HMRunner = fakeHM{out: []byte(`[]`)}.runner()
	got, err := Estimate(context.Background(), deps, sampleBead())
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	if !strings.Contains(Note(got), "nearest beads: none") {
		t.Fatalf("note %q does not say there are no neighbors", Note(got))
	}
}

// TestEstimateNeighborMinutesNote: the nearest-beads line prints each known
// neighbor's actual minutes and says when none is recorded, without changing
// the hash or the labels the estimate writes.
func TestEstimateNeighborMinutesNote(t *testing.T) {
	t.Parallel()
	deps := workingDeps()
	deps.NeighborMinutes = func(rig, id string) (float64, bool) {
		if rig == "gastown" && id == "gt-a" {
			return 14, true
		}
		return 0, false
	}
	got, err := Estimate(context.Background(), deps, sampleBead())
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}

	if len(got.Neighbors) != 2 {
		t.Fatalf("neighbors = %+v, want two", got.Neighbors)
	}
	if got.Neighbors[0].Minutes == nil || *got.Neighbors[0].Minutes != 14 {
		t.Fatalf("gt-a minutes = %v, want 14", got.Neighbors[0].Minutes)
	}
	if got.Neighbors[1].Minutes != nil {
		t.Fatalf("dv-b minutes = %v, want nil", *got.Neighbors[1].Minutes)
	}

	note := Note(got)
	for _, want := range []string{
		"gt-a (gastown) first neighbor (took 14 min)",
		"dv-b (devops) second neighbor (no time recorded)",
	} {
		if !strings.Contains(note, want) {
			t.Fatalf("note %q does not contain %q", note, want)
		}
	}

	// The minutes are outside the hash and the blend, so a plain run labels the
	// bead the same.
	plain, err := Estimate(context.Background(), workingDeps(), sampleBead())
	if err != nil {
		t.Fatalf("Estimate without minutes: %v", err)
	}
	if got.Hash != plain.Hash {
		t.Fatalf("hash = %q, want %q unchanged", got.Hash, plain.Hash)
	}
	if got.Points != plain.Points || got.Rung != plain.Rung {
		t.Fatalf("sp:rung = %d:%s, want %d:%s unchanged", got.Points, got.Rung, plain.Points, plain.Rung)
	}
	gotFirst, _, _ := strings.Cut(note, "\n")
	plainFirst, _, _ := strings.Cut(Note(plain), "\n")
	if gotFirst != plainFirst {
		t.Fatalf("first line = %q, want %q unchanged", gotFirst, plainFirst)
	}
}

// TestEstimateNeighborMinutesNil: a nil NeighborMinutes leaves every neighbor
// as no time recorded.
func TestEstimateNeighborMinutesNil(t *testing.T) {
	t.Parallel()
	got, err := Estimate(context.Background(), workingDeps(), sampleBead())
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	for _, n := range got.Neighbors {
		if n.Minutes != nil {
			t.Fatalf("%s minutes = %v, want nil", n.ID, *n.Minutes)
		}
	}
	want := "nearest beads: gt-a (gastown) first neighbor (no time recorded); dv-b (devops) second neighbor (no time recorded)"
	if !strings.Contains(Note(got), want) {
		t.Fatalf("note %q does not contain %q", Note(got), want)
	}
	if strings.Contains(Note(got), "took ") {
		t.Fatalf("note %q records a time with no NeighborMinutes", Note(got))
	}
}

// TestEstimateNeighborMinutesRejectsBadValue: a reader that answers ok with a
// value the note cannot print leaves the neighbor as no time recorded.
func TestEstimateNeighborMinutesRejectsBadValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		minutes float64
	}{
		{name: "NaN", minutes: math.NaN()},
		{name: "positive infinity", minutes: math.Inf(1)},
		{name: "negative infinity", minutes: math.Inf(-1)},
		{name: "negative", minutes: -3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deps := workingDeps()
			deps.NeighborMinutes = func(string, string) (float64, bool) { return tt.minutes, true }
			got, err := Estimate(context.Background(), deps, sampleBead())
			if err != nil {
				t.Fatalf("Estimate: %v", err)
			}
			for _, n := range got.Neighbors {
				if n.Minutes != nil {
					t.Fatalf("%s minutes = %v, want nil for %s", n.ID, *n.Minutes, tt.name)
				}
			}
			if strings.Contains(Note(got), "took ") {
				t.Fatalf("note %q prints a %s time", Note(got), tt.name)
			}
		})
	}
}

func TestEstimateRefusals(t *testing.T) {
	t.Parallel()
	zero := storypoints.Weights{}
	tests := []struct {
		name    string
		ctx     context.Context
		deps    Deps
		issue   *beads.Issue
		wantErr error
	}{
		{
			name:    "no bead",
			ctx:     context.Background(),
			deps:    workingDeps(),
			issue:   nil,
			wantErr: ErrNoBead,
		},
		{
			name:    "a bead with no text",
			ctx:     context.Background(),
			deps:    workingDeps(),
			issue:   &beads.Issue{ID: "gt-empty"},
			wantErr: ErrNoBeadText,
		},
		{
			name:    "a canceled context",
			ctx:     canceled(),
			deps:    workingDeps(),
			issue:   sampleBead(),
			wantErr: context.Canceled,
		},
		{
			name:    "weights with no model",
			ctx:     context.Background(),
			deps:    Deps{Weights: &zero},
			issue:   sampleBead(),
			wantErr: storypoints.ErrNoWeights,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Estimate(tt.ctx, tt.deps, tt.issue)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Estimate error = %v, want %v", err, tt.wantErr)
			}
			if got.Points != 0 || got.Rung != "" || got.Hash != "" || len(got.Inputs) != 0 {
				t.Fatalf("Estimate = %+v, want no result", got)
			}
		})
	}
}

// TestEstimateWeightsSource drives the build of the estimate's weights: a
// missing, unreadable or invalid runtime file leaves the embedded weights in
// place, a valid one replaces them, and the version the result records names
// the file the estimate read.
func TestEstimateWeightsSource(t *testing.T) {
	t.Parallel()
	embedded, err := Estimate(context.Background(), Deps{}, sampleBead())
	if err != nil {
		t.Fatalf("Estimate(embedded): %v", err)
	}
	tests := []struct {
		name        string
		town        func(t *testing.T) string
		wantVersion string
		wantRuntime bool
	}{
		{"no town root", func(*testing.T) string { return "" }, "embedded v1", false},
		{"a town with no runtime file", func(t *testing.T) string { return t.TempDir() }, "embedded v1", false},
		{"a runtime file that does not parse", func(t *testing.T) string {
			return townWithRuntimeFile(t, []byte("not json"))
		}, "embedded v1", false},
		{"a valid runtime file", func(t *testing.T) string {
			return townWithRuntimeFile(t, runtimeWeightsWithIntercept(t, "4.0"))
		}, "runtime v1", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Estimate(context.Background(), Deps{TownRoot: tc.town(t)}, sampleBead())
			if err != nil {
				t.Fatalf("Estimate: %v", err)
			}
			if got.WeightsVersion != tc.wantVersion {
				t.Fatalf("WeightsVersion = %q, want %q", got.WeightsVersion, tc.wantVersion)
			}
			if want := "weights: " + tc.wantVersion; !strings.Contains(Note(got), want) {
				t.Fatalf("note %q has no line %q", Note(got), want)
			}
			// A moved intercept tells the two models apart by their number, so
			// a fallback that kept the runtime model would not pass by label.
			if tc.wantRuntime && !(got.Minutes > embedded.Minutes) {
				t.Fatalf("minutes = %v, want more than the embedded model's %v", got.Minutes, embedded.Minutes)
			}
			if !tc.wantRuntime && got.Minutes != embedded.Minutes {
				t.Fatalf("minutes = %v, want the embedded model's %v", got.Minutes, embedded.Minutes)
			}
		})
	}
}

// townWithRuntimeFile writes data as a town's runtime weights file and returns
// the town root it sits under.
func townWithRuntimeFile(t *testing.T, data []byte) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ".runtime", "storypoints")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "weights.json"), data, 0o644); err != nil {
		t.Fatalf("write the runtime weights: %v", err)
	}
	return root
}

// runtimeWeightsWithIntercept returns the embedded weights file with its shape
// intercept replaced by intercept, so a model read from it answers differently
// from the embedded one.
func runtimeWeightsWithIntercept(t *testing.T, intercept string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../weights.json")
	if err != nil {
		t.Fatalf("read the embedded weights: %v", err)
	}
	const old = `"intercept": 2.16992`
	if n := bytes.Count(raw, []byte(old)); n != 1 {
		t.Fatalf("%s occurs %d times in the weights file, want 1", old, n)
	}
	return bytes.Replace(raw, []byte(old), []byte(`"intercept": `+intercept), 1)
}

// fakeWeightsFile is the reader and logger a weights-loader test supplies: read
// serves data or readErr and records each path it was given, and logf records
// each line the loader wrote.
type fakeWeightsFile struct {
	data    []byte
	readErr error
	reads   []string
	logged  []string
}

func (f *fakeWeightsFile) read(path string) ([]byte, error) {
	f.reads = append(f.reads, path)
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.data, nil
}

func (f *fakeWeightsFile) logf(format string, args ...any) {
	f.logged = append(f.logged, fmt.Sprintf(format, args...))
}

// runtimeWeightsWithIsHaikuMean returns the embedded weights file with its
// is_haiku training mean set to mean, so a model read from it neutralizes the
// unknown seat differently from the embedded one.
func runtimeWeightsWithIsHaikuMean(t *testing.T, mean float64) []byte {
	t.Helper()
	raw, err := os.ReadFile("../weights.json")
	if err != nil {
		t.Fatalf("read the embedded weights: %v", err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("parse the embedded weights: %v", err)
	}
	shape, ok := f["shape"].(map[string]any)
	if !ok {
		t.Fatal("the embedded weights have no shape block")
	}
	features, ok := shape["features"].([]any)
	if !ok {
		t.Fatal("the embedded weights have no shape feature names")
	}
	means, ok := shape["mean"].([]any)
	if !ok {
		t.Fatal("the embedded weights have no shape means")
	}
	i := slices.IndexFunc(features, func(v any) bool { return v == "is_haiku" })
	if i < 0 || i >= len(means) {
		t.Fatal("the embedded weights have no is_haiku mean")
	}
	means[i] = mean
	out, err := json.Marshal(f)
	if err != nil {
		t.Fatalf("encode the runtime weights: %v", err)
	}
	return out
}

// TestEstimateUsesTheRuntimeShapeMean runs a shape-only estimate on a town
// whose runtime file moves the is_haiku mean. The estimate's unknown seat is
// neutralized with the runtime model's own mean, so that term is exactly zero
// and the minutes match the embedded model's. Had the feature kept the
// embedded file's mean, the runtime model would read a non-zero term and the
// minutes would move by about 12%, so the two equal is the evidence the
// runtime mean was the one used.
func TestEstimateUsesTheRuntimeShapeMean(t *testing.T) {
	t.Parallel()
	embedded, err := Estimate(context.Background(), Deps{}, sampleBead())
	if err != nil {
		t.Fatalf("Estimate(embedded): %v", err)
	}

	town := townWithRuntimeFile(t, runtimeWeightsWithIsHaikuMean(t, 0.9))
	got, err := Estimate(context.Background(), Deps{TownRoot: town}, sampleBead())
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	if got.Rung != "shape" {
		t.Fatalf("rung = %q, want shape", got.Rung)
	}
	if got.WeightsVersion != "runtime v1" {
		t.Fatalf("WeightsVersion = %q, want runtime v1", got.WeightsVersion)
	}
	if math.Abs(got.Minutes-embedded.Minutes) > 1e-12 {
		t.Fatalf("minutes = %v, want the embedded model's %v: the runtime mean did not neutralize the unknown seat", got.Minutes, embedded.Minutes)
	}
}

// TestEstimateReadsNoRuntimeFileWhenWeightsAreGiven checks an override is used
// as is: a broken runtime file cannot even log a fallback line for it.
func TestEstimateReadsNoRuntimeFileWhenWeightsAreGiven(t *testing.T) {
	t.Parallel()
	fake := &fakeWeightsFile{readErr: errors.New("read the runtime file")}
	deps := workingDeps()
	deps.TownRoot = "/town"
	deps.WeightsLoader = storypoints.NewTownWeightsLoader(fake.read, fake.logf)
	w := storypoints.Default()
	deps.Weights = &w

	got, err := Estimate(context.Background(), deps, sampleBead())
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	if got.WeightsVersion != "embedded v1" {
		t.Fatalf("WeightsVersion = %q, want the override's embedded v1", got.WeightsVersion)
	}
	if len(fake.reads) != 0 {
		t.Fatalf("read paths = %v, want none when the weights are given", fake.reads)
	}
	if len(fake.logged) != 0 {
		t.Fatalf("logged = %v, want no line when the weights are given", fake.logged)
	}
}

// TestEstimateReportsABrokenRuntimeFileOnce checks two estimates sharing one
// loader read the runtime file once and report it in one line, so a broken
// file does not repeat per estimate.
func TestEstimateReportsABrokenRuntimeFileOnce(t *testing.T) {
	t.Parallel()
	fake := &fakeWeightsFile{data: []byte("not json")}
	loader := storypoints.NewTownWeightsLoader(fake.read, fake.logf)
	deps := Deps{TownRoot: "/town", WeightsLoader: loader}
	for i := 0; i < 2; i++ {
		got, err := Estimate(context.Background(), deps, sampleBead())
		if err != nil {
			t.Fatalf("Estimate call %d: %v", i+1, err)
		}
		if got.WeightsVersion != "embedded v1" {
			t.Fatalf("Estimate call %d: WeightsVersion = %q, want embedded v1", i+1, got.WeightsVersion)
		}
	}
	if len(fake.reads) != 1 {
		t.Fatalf("read paths = %v, want one read", fake.reads)
	}
	if len(fake.logged) != 1 {
		t.Fatalf("logged = %v, want one line", fake.logged)
	}
}

// TestEstimateRefusesABlendFailure drives the blend error the inputs Estimate
// validates can never produce: a failing blend must reach the caller, not a
// result with a missing number.
func TestEstimateRefusesABlendFailure(t *testing.T) {
	t.Parallel()
	failed := errors.New("blend exploded")
	blend := func(storypoints.Inputs) (storypoints.Blended, error) {
		return storypoints.Blended{}, failed
	}
	got, err := estimateWith(context.Background(), workingDeps(), sampleBead(), blend)
	if !errors.Is(err, failed) {
		t.Fatalf("estimateWith error = %v, want %v", err, failed)
	}
	if got.Points != 0 || got.Rung != "" {
		t.Fatalf("estimateWith = %+v, want no result", got)
	}
}

// skippedLine returns the note's line for one skipped input.
func skippedLine(note, input string) (string, bool) {
	for _, line := range strings.Split(note, "\n") {
		if strings.HasPrefix(line, "skipped "+input+": ") {
			return line, true
		}
	}
	return "", false
}

// canceled returns a context that is already canceled.
func canceled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestSectionHash(t *testing.T) {
	t.Parallel()
	base := sampleBead()
	hash := SectionHash(base)

	withNotes := *base
	withNotes.Notes = "SP ESTIMATE v1 sp:8 rung:all hash:whatever"
	if SectionHash(&withNotes) != hash {
		t.Fatal("a note changed the hash; only the sections count")
	}

	// A comment carries the estimate note itself; reading it back would make
	// the next rerun hash its own output.
	withComment := *base
	withComment.Comments = []beads.Comment{{
		ID:      "c-1",
		IssueID: base.ID,
		Author:  "overseer",
		Text:    "SP ESTIMATE v1 sp:8 rung:all hash:whatever",
	}}
	if SectionHash(&withComment) != hash {
		t.Fatal("a comment changed the hash; only the sections count")
	}

	changed := map[string]func(*beads.Issue){
		"Goal": func(i *beads.Issue) {
			i.Description = strings.Replace(i.Description, "Combine the inputs", "Combine the three inputs", 1)
		},
		"Constraints": func(i *beads.Issue) {
			i.Description = strings.Replace(i.Description, "Create internal/storypoints/estimate", "Create internal/storypoints/estimate and tests", 1)
		},
		"Acceptance section": func(i *beads.Issue) {
			i.Description = strings.Replace(i.Description, "- [ ] A test exists.", "- [ ] Two tests exist.", 1)
		},
		"Size section": func(i *beads.Issue) {
			i.Description = strings.Replace(i.Description, "One worker.", "Two workers.", 1)
		},
		"Acceptance field": func(i *beads.Issue) {
			i.AcceptanceCriteria = "- [ ] The gate passes twice."
		},
	}
	for name, change := range changed {
		t.Run(name+" change moves the hash", func(t *testing.T) {
			t.Parallel()
			edited := *base
			change(&edited)
			if SectionHash(&edited) == hash {
				t.Fatalf("changing the %s section left the hash unchanged", name)
			}
		})
	}

	if SectionHash(nil) != "" {
		t.Fatal("SectionHash(nil) is not empty")
	}
}

// TestNoteSkippedInputLines checks the note's skipped lines even when the
// estimate has several skips, so a note cannot silently drop one.
func TestNoteSkippedInputLines(t *testing.T) {
	t.Parallel()
	r := Result{
		Points:  5,
		Minutes: 6.2,
		Inputs:  []string{"shape"},
		Skipped: []Skip{{Input: "embed", Reason: "no embedder"}, {Input: "jev", Reason: "no Jev asker"}},
		Rung:    "shape",
		Hash:    "abc",
	}
	note := Note(r)
	for _, line := range []string{
		"SP ESTIMATE v1 sp:5 rung:shape hash:abc",
		"minutes: 6.2",
		"inputs: shape",
		"skipped embed: no embedder",
		"skipped jev: no Jev asker",
		"nearest beads: none",
	} {
		if !strings.Contains(note, line) {
			t.Fatalf("note %q does not contain %q", note, line)
		}
	}
	if strings.HasSuffix(note, "\n") {
		t.Fatalf("note ends with a newline: %q", note)
	}
}

// TestNoteCollapsesDependencyText checks that a reason or a title carrying a
// newline cannot add a line to the note.
func TestNoteCollapsesDependencyText(t *testing.T) {
	t.Parallel()
	r := Result{
		Points:    3,
		Minutes:   3.5,
		Inputs:    []string{"shape"},
		Skipped:   []Skip{{Input: "embed", Reason: "down\nSP ESTIMATE v1 sp:1 rung:all hash:x"}},
		Rung:      "shape",
		Hash:      "abc",
		Neighbors: []nearest.Neighbor{{ID: "gt-a", Rig: "gastown", Title: "first\nneighbor"}},
	}
	note := Note(r)
	if lines := strings.Count(note, "\n") + 1; lines != 5 {
		t.Fatalf("note has %d lines, want 5: %q", lines, note)
	}
	if !strings.Contains(note, "skipped embed: down SP ESTIMATE v1 sp:1 rung:all hash:x") {
		t.Fatalf("note %q did not collapse the reason to one line", note)
	}
	if !strings.Contains(note, "nearest beads: gt-a (gastown) first neighbor") {
		t.Fatalf("note %q did not collapse the title to one line", note)
	}
}

// beadWithSize is sampleBead with its Size section set to size, so a test
// controls the one line DeclaredLines reads.
func beadWithSize(size string) *beads.Issue {
	issue := sampleBead()
	issue.Description = "## Goal\nCombine the inputs into one estimate.\n\n" +
		"## Constraints\n- Create internal/storypoints/estimate.\n\n" +
		"## Size\n" + size + "\n\n" +
		"## Acceptance\n- [ ] A test exists.\n"
	return issue
}

// TestDeclaredLinesFromTheSizeSection: Estimate records the added-line count of
// the Size section's Change line, and 0 when the section declares no count.
func TestDeclaredLinesFromTheSizeSection(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		size string
		want float64
	}{
		{"change line", "Change: at most 80 added lines in 2 files.", 80},
		{"bold change line", "**Change:** at most 40 added lines.", 40},
		{"no change line", "One worker.", 0},
		{"malformed change line", "Change: at most many added lines.", 0},
		{"two counts", "Change: at most 80 added lines.\nChange: at most 90 added lines.", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Estimate(context.Background(), workingDeps(), beadWithSize(tt.size))
			if err != nil {
				t.Fatalf("Estimate: %v", err)
			}
			if got.DeclaredLines != tt.want {
				t.Errorf("DeclaredLines = %v, want %v", got.DeclaredLines, tt.want)
			}
		})
	}
}

// TestDeclaredLinesReadsOnlyTheSizeSection: a Change line outside the Size
// section declares no count, so the log never records a size the bead's Size
// section did not state.
func TestDeclaredLinesReadsOnlyTheSizeSection(t *testing.T) {
	t.Parallel()
	issue := sampleBead()
	issue.Description = "## Goal\nChange: at most 80 added lines in 2 files.\n\n" +
		"## Size\nOne worker.\n"
	got, err := Estimate(context.Background(), workingDeps(), issue)
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	if got.DeclaredLines != 0 {
		t.Errorf("DeclaredLines = %v from a Goal line, want 0", got.DeclaredLines)
	}
}

// TestEstimateDeclaredInput: a bead whose Size section declares a Change line
// estimates at rung all from shape, embed and the declared-lines curve, and the
// note's inputs line names declared with its minutes. A bead that declares no
// count, or one outside the curve's fitted range, stays at rung shape-embed.
func TestEstimateDeclaredInput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name             string
		size             string
		wantRung         string
		wantInputs       []string
		wantDeclared     float64 // the added-line count the bead declares
		wantDeclaredLine string  // the inputs entry for declared, "" when the blend has none
	}{
		{"100 added lines", "Change: at most 100 added lines in 2 files.", "all", []string{"shape", "embed", "declared"}, 100, "declared 12.1"},
		{"no Change line", "One worker.", "shape-embed", []string{"shape", "embed"}, 0, ""},
		{"below the fitted range", "Change: at most 5 added lines.", "shape-embed", []string{"shape", "embed"}, 5, ""},
		{"above the fitted range", "Change: at most 500 added lines.", "shape-embed", []string{"shape", "embed"}, 500, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			issue := beadWithSize(tt.size)
			got, err := Estimate(context.Background(), workingDeps(), issue)
			if err != nil {
				t.Fatalf("Estimate: %v", err)
			}
			if got.Rung != tt.wantRung {
				t.Errorf("rung = %q, want %q", got.Rung, tt.wantRung)
			}
			if !slices.Equal(got.Inputs, tt.wantInputs) {
				t.Errorf("inputs = %v, want %v", got.Inputs, tt.wantInputs)
			}
			if got.DeclaredLines != tt.wantDeclared {
				t.Errorf("DeclaredLines = %v, want %v", got.DeclaredLines, tt.wantDeclared)
			}

			if tt.wantDeclaredLine == "" {
				if strings.Contains(Note(got), "declared") {
					t.Errorf("note %q names declared though the blend has no declared term", Note(got))
				}
				if got.ComponentMinutes.Declared != nil {
					t.Errorf("ComponentMinutes.Declared = %v, want nil", *got.ComponentMinutes.Declared)
				}
				return
			}
			if !strings.Contains(Note(got), ", "+tt.wantDeclaredLine) {
				t.Errorf("note %q does not name %q in its inputs line", Note(got), tt.wantDeclaredLine)
			}

			// The minutes are the three-term blend of shape, embed and the
			// declared curve, so a wiring error that feeds any other value
			// fails here.
			w := storypoints.Default()
			shape, err := w.ShapeMinutes(storypoints.Features(storypoints.EstimateText(issue), "gastown", storypoints.SeatUnknown, w))
			if err != nil {
				t.Fatalf("shape minutes: %v", err)
			}
			embed, err := w.EmbeddingMinutes(make([]float32, w.EmbeddingDimension()))
			if err != nil {
				t.Fatalf("embedding minutes: %v", err)
			}
			declared, ok := storypoints.DeclaredMinutes(int(tt.wantDeclared))
			if !ok {
				t.Fatalf("DeclaredMinutes(%v) is refused, so this row proves nothing", tt.wantDeclared)
			}
			want, err := storypoints.Blend(storypoints.Inputs{ShapeMinutes: &shape, EmbedMinutes: &embed, DeclaredMinutes: &declared, Weights: w})
			if err != nil {
				t.Fatalf("blend: %v", err)
			}
			if math.Abs(got.Minutes-want.Minutes) > 1e-9 {
				t.Errorf("minutes = %v, want %v", got.Minutes, want.Minutes)
			}
			if got.ComponentMinutes.Declared == nil || math.Abs(*got.ComponentMinutes.Declared-declared) > 1e-9 {
				t.Errorf("ComponentMinutes.Declared = %v, want %v", got.ComponentMinutes.Declared, declared)
			}
		})
	}
}
