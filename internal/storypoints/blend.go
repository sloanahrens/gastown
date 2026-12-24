package storypoints

import (
	"errors"
	"fmt"
	"math"
)

// shapeEmbedScale scales the blend of shape and embedding alone; 0.92 keeps the
// 22.8% flag rate that the blend with Jev had at 10 minutes (gt-gl12sr).
const shapeEmbedScale = 0.92

// declaredScale scales the blend of shape, embedding and declared lines. 0.89 is
// the factor that keeps the hold rate at the measured 22.6% on 842 logged
// estimates whose bead declared lines (gt-r1gm6c).
const declaredScale = 0.89

// ErrNoInputs reports a Blend call with no input at all.
var ErrNoInputs = errors.New("storypoints: blend has no inputs")

// ErrNoShape reports a Blend call whose shape minutes are absent. Shape is
// always available, so a blend without it is a caller bug, not a rung.
var ErrNoShape = errors.New("storypoints: blend needs the shape minutes")

// Inputs are the estimates a blend may use. A nil pointer is an input that is
// not available. Shape is required; embedding is optional. DeclaredMinutes is
// the declared-lines estimate; it is averaged only with shape and embedding.
type Inputs struct {
	ShapeMinutes    *float64
	EmbedMinutes    *float64
	DeclaredMinutes *float64
	Weights         Weights
}

// Blended is one estimate: the averaged minutes, the point they round to, the
// inputs that were averaged, and the rung they name.
type Blended struct {
	Minutes float64
	Points  int
	Inputs  []string
	Rung    string
}

// Blend averages the inputs that are present on the log scale with equal
// weight. Every minutes input must be finite and positive; any other input is
// refused before the average is taken. A blend of shape and embedding alone is
// then scaled by shapeEmbedScale. A shape-and-embedding blend with declared
// lines averages the declared lines too and is scaled by declaredScale instead.
func Blend(in Inputs) (Blended, error) {
	return blendWith(in, FromMinutes)
}

// blendWith is Blend with the step that turns the blended minutes into a point
// passed in. A blend of validated inputs reaches a zero average only at the
// bottom of the float range, so the refusal for a time with no point is
// exercised through this seam.
func blendWith(in Inputs, toPoints func(float64) (int, error)) (Blended, error) {
	if in.ShapeMinutes == nil && in.EmbedMinutes == nil {
		return Blended{}, ErrNoInputs
	}
	if in.ShapeMinutes == nil {
		return Blended{}, ErrNoShape
	}
	// A declared value is checked whenever it is set, so a bad one is refused
	// even on a blend that does not average it.
	if in.DeclaredMinutes != nil && !ValidMinutes(*in.DeclaredMinutes) {
		return Blended{}, fmt.Errorf("%w: declared input is %v", ErrNoMinutes, *in.DeclaredMinutes)
	}
	hasDeclared := in.DeclaredMinutes != nil && in.EmbedMinutes != nil

	type term struct {
		name    string
		minutes float64
	}
	terms := []term{{"shape", *in.ShapeMinutes}}
	if in.EmbedMinutes != nil {
		terms = append(terms, term{"embed", *in.EmbedMinutes})
	}
	if hasDeclared {
		terms = append(terms, term{"declared", *in.DeclaredMinutes})
	}

	names := make([]string, 0, len(terms))
	var logSum float64
	for _, t := range terms {
		if !ValidMinutes(t.minutes) {
			return Blended{}, fmt.Errorf("%w: %s input is %v", ErrNoMinutes, t.name, t.minutes)
		}
		logSum += math.Log(t.minutes)
		names = append(names, t.name)
	}

	minutes := math.Exp(logSum / float64(len(terms)))
	switch {
	case hasDeclared:
		minutes *= declaredScale
	case in.EmbedMinutes != nil:
		minutes *= shapeEmbedScale
	}
	points, err := toPoints(minutes)
	if err != nil {
		return Blended{}, err
	}
	return Blended{
		Minutes: minutes,
		Points:  points,
		Inputs:  names,
		Rung:    rungFor(in.EmbedMinutes != nil, hasDeclared),
	}, nil
}

// rungFor names the rung for the optional inputs that are present. A declared
// term on a shape-and-embedding blend names the rung all.
func rungFor(embed, declared bool) string {
	switch {
	case declared:
		return "all"
	case embed:
		return "shape-embed"
	}
	return "shape"
}

// ValidMinutes reports whether m is a finite, positive number of minutes. The
// blend, SizeFlag and the estimator's prior reuse (estimate.reusablePrior) all
// share this one rule, so a value one accepts is accepted by all of them.
func ValidMinutes(m float64) bool {
	return m > 0 && !math.IsInf(m, 1)
}
