package daemon

import (
	"strings"
	"testing"
)

func TestHeartbeatOutsideSteps(t *testing.T) {
	t.Parallel()
	var marked, unmarked []string
	for _, s := range heartbeatSteps {
		if s.outside {
			marked = append(marked, s.name)
		} else {
			unmarked = append(unmarked, s.name)
		}
	}
	t.Run("the marked set", func(t *testing.T) {
		t.Parallel()
		if got := strings.Join(marked, ","); got != "sandbox-request,unhandled-escalations,red-hold-push" {
			t.Errorf("%s: marked outside = %s", t.Name(), got)
		}
	})
	for name, want := range map[string][]string{"rehearsal": unmarked, "not a rehearsal": stepNames(len(heartbeatSteps))} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, order := timedHeartbeatDaemon(t, nil)
			d.config.SkipBuildCheckout = name == "rehearsal"
			d.heartbeatWork(&State{Running: true}, true)
			if got := strings.Join(*order, ","); got != strings.Join(want, ",") {
				t.Errorf("%s: steps ran as %s, want %s", t.Name(), got, strings.Join(want, ","))
			}
		})
	}
}

// The pending seat-end store and the step that retried it are removed
// (gt-guq8tj), so no heartbeat step is named sandbox-seat-ends. This fails on
// a registration of that step, whatever its flags.
func TestHeartbeatHasNoSandboxSeatEndsStep(t *testing.T) {
	t.Parallel()
	for _, s := range heartbeatSteps {
		if s.name == "sandbox-seat-ends" {
			t.Errorf("%s: heartbeat step %q is still registered, but the store it retried is removed", t.Name(), s.name)
		}
	}
}
