package specdispatch

import (
	"slices"
	"strings"
	"testing"
)

// hygieneSpec is goodSpec with Constraints and Gate replaced, their paths on main.
func hygieneSpec(constraints, gate string) Spec {
	s := goodSpec()
	s.Description = strings.NewReplacer("Go only.", constraints, "make gate", gate).Replace(s.Description)
	s.Target = targetOf(constraintFilePaths(constraints)...)
	return s
}

// The tests call Lint, the call site: removing the lint.go wiring reddens these rows.
func TestHygieneWarnRows(t *testing.T) {
	t.Parallel()
	const edit = "Edit `internal/specdispatch/x.go`; "
	tests := []struct {
		name, constraints string
		want              []string
	}{
		{"backticked home path", edit + "keep `/Users/example/x` out.", []string{hygieneWarnText}},
		{"allow row named", edit + "keep `/Users/example/x` out; see `tests/hygiene/allow.tsv`.", nil},
		{"home path outside backticks", edit + "/home/runner is not a literal.", nil},
		{"no path", edit + "keep it out.", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Lint(hygieneSpec(tc.constraints, "make gate"), defaultTemplate()).Warnings; !slices.Equal(got, tc.want) {
				t.Errorf("warnings = %q, want %q", got, tc.want)
			}
		})
	}
}

// The warning is advice: the warned bead and its plain twin share route and refusals. An empty Gate refuses both.
func TestHygieneWarnKeepsRoute(t *testing.T) {
	t.Parallel()
	for _, gate := range []string{"make gate", ""} {
		t.Run("gate "+gate, func(t *testing.T) {
			t.Parallel()
			warned := Lint(hygieneSpec("Edit `internal/specdispatch/x.go`; keep `/Users/example/x` out.", gate), defaultTemplate())
			plain := Lint(hygieneSpec("Edit `internal/specdispatch/x.go`; keep the path out.", gate), defaultTemplate())
			if !slices.Contains(warned.Warnings, hygieneWarnText) || slices.Contains(plain.Warnings, hygieneWarnText) || warned.Route != plain.Route || len(warned.Refusals) != len(plain.Refusals) {
				t.Errorf("warned %q route %s refusals %d; plain %q route %s refusals %d; want the warning only on the warned bead and equal route and refusals", warned.Warnings, warned.Route, len(warned.Refusals), plain.Warnings, plain.Route, len(plain.Refusals))
			}
		})
	}
}
