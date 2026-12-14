package cmd

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/specdispatch"
)

// TestSpecDispatchGatewayDownIsADeferral: a sling that fails because the bd
// gateway did not answer failed on the town's gateway, not on the bead. The
// dispatcher defers it to the next tick and adds neither the failed label nor
// a note, so a silent gateway does not hold a bead out of the queue until a
// person clears it (gt-209vxx). The gateway's text must open the message or a
// wrap segment: a bead note that only quotes the phrase still labels the bead.
func TestSpecDispatchGatewayDownIsADeferral(t *testing.T) {
	t.Parallel()
	gatewayDown := "gtwrap: the bd gateway at http://127.0.0.1:7000 did not answer, so the call did not run: dial tcp: i/o timeout"
	cases := []struct {
		name         string
		err          error
		wantFailed   int
		wantDeferred int
		wantLabel    bool
	}{
		{"gateway_down_defers", fmt.Errorf("dep list gt-cl31e9: %w", errors.New(gatewayDown)), 0, 1, false},
		{"quoted_in_prose_labels", errors.New("instantiating formula mol-polecat-work: the bead note quoted " + gatewayDown), 1, 0, true},
		{"another_failure_labels", errors.New("instantiating formula mol-polecat-work: unknown var"), 1, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
			f.slingErrs["gt-a"] = []error{tc.err}
			r := runSpecDispatchCycle(f.env())
			if len(r.Failed) != tc.wantFailed || len(r.Deferred) != tc.wantDeferred || len(f.slung) != 0 {
				t.Fatalf("failed %+v deferred %+v slung %v; want %d failed and %d deferred", r.Failed, r.Deferred, f.slung, tc.wantFailed, tc.wantDeferred)
			}
			if got := slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel); got != tc.wantLabel {
				t.Errorf("labels = %v, want %s added = %v", f.labels["gt-a"], specdispatch.DispatchFailedLabel, tc.wantLabel)
			}
			if tc.wantLabel {
				return
			}
			if n := len(f.notes["gt-a"]); n != 0 {
				t.Errorf("annotated %d times, want none: the bead is not held out of the queue", n)
			}
			if line := r.Deferred[0].Line; line != "gt-a: sling deferred, the bd gateway did not answer: "+tc.err.Error() {
				t.Errorf("deferral line = %q, want it to name the gateway and the first error line", line)
			}
			// Still a candidate: the next tick slings it once the gateway answers.
			if r := runSpecDispatchCycle(f.env()); len(r.Dispatched) != 1 || len(f.slung) != 1 {
				t.Errorf("next tick: dispatched %+v, slung %v; want the bead slung", r.Dispatched, f.slung)
			}
		})
	}
}
