package storypoints

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
)

// ptr returns a pointer to v, for an optional input.
func ptr(v float64) *float64 {
	return &v
}

// geoMean is the geometric mean of xs, computed as a product root so the
// expected values do not repeat the implementation's log-space sum.
func geoMean(xs ...float64) float64 {
	prod := 1.0
	for _, x := range xs {
		prod *= x
	}
	return math.Pow(prod, 1/float64(len(xs)))
}

func TestBlendRungs(t *testing.T) {
	t.Parallel()
	// Shape 2 and embedding 18 give distinct averages, so a row that picks the
	// wrong inputs fails on its value.
	tests := []struct {
		name       string
		in         Inputs
		wantMin    float64
		wantRung   string
		wantInputs []string
	}{
		{
			name:       "shape and embedding",
			in:         Inputs{ShapeMinutes: ptr(2), EmbedMinutes: ptr(18)},
			wantMin:    geoMean(2, 18) * 0.92,
			wantRung:   "shape-embed",
			wantInputs: []string{"shape", "embed"},
		},
		{
			name:       "shape only",
			in:         Inputs{ShapeMinutes: ptr(2)},
			wantMin:    2,
			wantRung:   "shape",
			wantInputs: []string{"shape"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Blend(tt.in)
			if err != nil {
				t.Fatalf("Blend error = %v, want nil", err)
			}
			if math.Abs(got.Minutes-tt.wantMin) > 1e-9 {
				t.Errorf("Minutes = %v, want %v", got.Minutes, tt.wantMin)
			}
			if got.Rung != tt.wantRung {
				t.Errorf("Rung = %q, want %q", got.Rung, tt.wantRung)
			}
			if !slices.Equal(got.Inputs, tt.wantInputs) {
				t.Errorf("Inputs = %q, want %q", got.Inputs, tt.wantInputs)
			}
		})
	}
}

func TestBlendShapeEmbedScale(t *testing.T) {
	t.Parallel()
	// Shape and embedding alone are scaled by 0.92 before the point step. A
	// shape-only blend is not scaled.
	tests := []struct {
		name     string
		in       Inputs
		wantMin  float64
		wantRung string
	}{
		{
			name:     "shape and embedding at ten minutes blend to 9.2",
			in:       Inputs{ShapeMinutes: ptr(10), EmbedMinutes: ptr(10)},
			wantMin:  9.2,
			wantRung: "shape-embed",
		},
		{
			name:     "shape only at ten minutes is unchanged",
			in:       Inputs{ShapeMinutes: ptr(10)},
			wantMin:  10,
			wantRung: "shape",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Blend(tt.in)
			if err != nil {
				t.Fatalf("Blend error = %v, want nil", err)
			}
			if math.Abs(got.Minutes-tt.wantMin) > 1e-9 {
				t.Errorf("Minutes = %v, want %v", got.Minutes, tt.wantMin)
			}
			if got.Rung != tt.wantRung {
				t.Errorf("Rung = %q, want %q", got.Rung, tt.wantRung)
			}
		})
	}
}

func TestBlendDeclaredTerm(t *testing.T) {
	t.Parallel()
	// A declared-lines term joins shape and embedding with equal weight on the
	// log scale and scales the average by declaredScale. It applies only to a
	// shape-and-embed blend; any other blend ignores it.
	tests := []struct {
		name       string
		in         Inputs
		wantMin    float64
		wantRung   string
		wantInputs []string
	}{
		{
			name:       "shape, embedding and declared at ten minutes blend to 8.9",
			in:         Inputs{ShapeMinutes: ptr(10), EmbedMinutes: ptr(10), DeclaredMinutes: ptr(10)},
			wantMin:    8.9,
			wantRung:   "all",
			wantInputs: []string{"shape", "embed", "declared"},
		},
		{
			name:       "the same blend without declared is the 9.2 of the previous bead",
			in:         Inputs{ShapeMinutes: ptr(10), EmbedMinutes: ptr(10)},
			wantMin:    9.2,
			wantRung:   "shape-embed",
			wantInputs: []string{"shape", "embed"},
		},
		{
			name:       "the three inputs average on the log scale before the declared scale",
			in:         Inputs{ShapeMinutes: ptr(2), EmbedMinutes: ptr(18), DeclaredMinutes: ptr(4)},
			wantMin:    geoMean(2, 18, 4) * 0.89,
			wantRung:   "all",
			wantInputs: []string{"shape", "embed", "declared"},
		},
		{
			name:       "declared without embedding is ignored",
			in:         Inputs{ShapeMinutes: ptr(10), DeclaredMinutes: ptr(40)},
			wantMin:    10,
			wantRung:   "shape",
			wantInputs: []string{"shape"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Blend(tt.in)
			if err != nil {
				t.Fatalf("Blend error = %v, want nil", err)
			}
			if math.Abs(got.Minutes-tt.wantMin) > 1e-9 {
				t.Errorf("Minutes = %v, want %v", got.Minutes, tt.wantMin)
			}
			if got.Rung != tt.wantRung {
				t.Errorf("Rung = %q, want %q", got.Rung, tt.wantRung)
			}
			if !slices.Equal(got.Inputs, tt.wantInputs) {
				t.Errorf("Inputs = %q, want %q", got.Inputs, tt.wantInputs)
			}
		})
	}
}

func TestBlendDeclaredTermRefusals(t *testing.T) {
	t.Parallel()
	// A declared value is validated whenever it is set, even on a blend that
	// does not average it, so a bad value never passes silently.
	tests := []struct {
		name string
		in   Inputs
	}{
		{"zero declared minutes", Inputs{ShapeMinutes: ptr(10), EmbedMinutes: ptr(10), DeclaredMinutes: ptr(0)}},
		{"negative declared minutes", Inputs{ShapeMinutes: ptr(10), EmbedMinutes: ptr(10), DeclaredMinutes: ptr(-2)}},
		{"NaN declared minutes", Inputs{ShapeMinutes: ptr(10), EmbedMinutes: ptr(10), DeclaredMinutes: ptr(math.NaN())}},
		{"infinite declared minutes", Inputs{ShapeMinutes: ptr(10), EmbedMinutes: ptr(10), DeclaredMinutes: ptr(math.Inf(1))}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Blend(tt.in)
			if !errors.Is(err, ErrNoMinutes) {
				t.Fatalf("Blend error = %v, want ErrNoMinutes", err)
			}
			if !strings.Contains(err.Error(), "declared input") {
				t.Errorf("Blend error = %q, want it to name \"declared input\"", err)
			}
			if got.Rung != "" || got.Minutes != 0 {
				t.Errorf("Blend returned %+v with the error; want the zero value", got)
			}
		})
	}
}

func TestBlendPointsFollowFromMinutes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		shape   float64
		wantPts int
	}{
		// An average on an edge takes the lower point, as FromMinutes does.
		{"average on the four-minute edge is three", 4, 3},
		{"average above the four-minute edge is five", 5, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Blend(Inputs{ShapeMinutes: ptr(tt.shape)})
			if err != nil {
				t.Fatalf("Blend error = %v, want nil", err)
			}
			if got.Points != tt.wantPts {
				t.Errorf("Points = %d, want %d", got.Points, tt.wantPts)
			}
		})
	}
}

func TestBlendRefusals(t *testing.T) {
	t.Parallel()
	// wantNamed is the input the error must name. Naming it tells the caller
	// which estimate was refused, not only that some minutes were bad.
	tests := []struct {
		name      string
		in        Inputs
		wantErr   error
		wantNamed string
	}{
		{"no input at all", Inputs{}, ErrNoInputs, ""},
		{"embedding without shape", Inputs{EmbedMinutes: ptr(8)}, ErrNoShape, ""},
		{"zero shape minutes", Inputs{ShapeMinutes: ptr(0)}, ErrNoMinutes, "shape input"},
		{"negative shape minutes", Inputs{ShapeMinutes: ptr(-3)}, ErrNoMinutes, "shape input"},
		{"NaN shape minutes", Inputs{ShapeMinutes: ptr(math.NaN())}, ErrNoMinutes, "shape input"},
		{"infinite shape minutes", Inputs{ShapeMinutes: ptr(math.Inf(1))}, ErrNoMinutes, "shape input"},
		{"zero embedding minutes", Inputs{ShapeMinutes: ptr(2), EmbedMinutes: ptr(0)}, ErrNoMinutes, "embed input"},
		{"negative embedding minutes", Inputs{ShapeMinutes: ptr(2), EmbedMinutes: ptr(-1)}, ErrNoMinutes, "embed input"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Blend(tt.in)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Blend error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantNamed != "" && !strings.Contains(err.Error(), tt.wantNamed) {
				t.Errorf("Blend error = %q, want it to name %q", err, tt.wantNamed)
			}
			if got.Rung != "" || got.Minutes != 0 {
				t.Errorf("Blend returned %+v with the error; want the zero value", got)
			}
		})
	}
}

// TestValidMinutes pins the one rule the blend, SizeFlag and the estimator's
// prior reuse share: finite and positive.
func TestValidMinutes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		m    float64
		want bool
	}{
		{"zero", 0, false},
		{"negative", -1, false},
		{"positive infinity", math.Inf(1), false},
		{"NaN", math.NaN(), false},
		{"fraction", 0.5, true},
		{"whole", 10, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ValidMinutes(tt.m); got != tt.want {
				t.Errorf("ValidMinutes(%v) = %v, want %v", tt.m, got, tt.want)
			}
		})
	}
}

func TestBlendRefusesAverageWithNoPoint(t *testing.T) {
	t.Parallel()
	noPoint := func(float64) (int, error) { return 0, ErrNoMinutes }
	got, err := blendWith(Inputs{ShapeMinutes: ptr(2)}, noPoint)
	if !errors.Is(err, ErrNoMinutes) {
		t.Fatalf("blendWith error = %v, want ErrNoMinutes", err)
	}
	if got.Points != 0 || got.Rung != "" {
		t.Errorf("blendWith returned %+v with the error; want the zero value", got)
	}
}

func TestRungForNamesTheOptionalInputs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name            string
		embed, declared bool
		want            string
	}{
		{"shape only", false, false, "shape"},
		{"shape and embed", true, false, "shape-embed"},
		{"shape, embed and declared", true, true, "all"},
		{"declared without embed", false, true, "all"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := rungFor(tt.embed, tt.declared); got != tt.want {
				t.Errorf("rungFor(%v, %v) = %q, want %q", tt.embed, tt.declared, got, tt.want)
			}
		})
	}
}
