package formula

import (
	"strings"
	"testing"
)

// TestReportOnlyFormulasCloseTheirBeadBeforeDeferred guards gt-hqbkr: gt done
// --status DEFERRED keeps a non-workflow bead hooked, so a finished report-only
// run that does not close its own bead leaves it hooked and the patrol reads
// the retired session as a crash. Each report-only submit step closes the bead
// with gt bead close (the only bd verb agent prose may run to close) as its
// last action before gt done.
func TestReportOnlyFormulasCloseTheirBeadBeforeDeferred(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"mol-doc-audit"} {
		t.Run(name, func(t *testing.T) {
			raw, err := GetEmbeddedFormulaContent(name)
			if err != nil {
				t.Fatalf("GetEmbeddedFormulaContent(%q): %v", name, err)
			}
			text := string(raw)
			const closeCmd = `gt bead close {{issue}} --reason="no-changes:`
			closeAt := strings.Index(text, closeCmd)
			if closeAt < 0 {
				t.Fatalf("%s lacks %q", name, closeCmd)
			}
			deferredAt := strings.Index(text[closeAt:], "gt done --status DEFERRED")
			if deferredAt < 0 {
				t.Fatalf("%s runs no gt done --status DEFERRED after its bead close", name)
			}
			if between := text[closeAt : closeAt+deferredAt]; strings.Contains(between, "gt done") {
				t.Errorf("%s runs a gt done between the bead close and the DEFERRED exit", name)
			}
		})
	}
}

// TestDeepReviewFormulasNotEmbedded guards hq-dhex3 Q6: the deep-review
// formulas are deleted, so neither may be embedded again.
func TestDeepReviewFormulasNotEmbedded(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"mol-deep-review", "deep-review-run"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := GetEmbeddedFormulaContent(name); err == nil {
				t.Errorf("GetEmbeddedFormulaContent(%q) succeeded; the formula was deleted", name)
			}
		})
	}
}
