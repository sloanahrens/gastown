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
		if got := strings.Join(marked, ","); got != "sandbox-request,sandbox-seat-ends,unhandled-escalations,red-hold-push" {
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
