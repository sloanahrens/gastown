package sandboxstuck

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) { os.Exit(unittier.Main(m)) }

var t0 = time.Date(2026, 11, 25, 6, 20, 0, 0, time.UTC)

func checkStuck(t *testing.T, tr *Tracker, now time.Time, want []Finding) {
	t.Helper()
	if got := tr.Stuck(now); !slices.Equal(got, want) {
		t.Fatalf("Stuck(%v) = %+v, want %+v", now, got, want)
	}
}

func TestStuckAtThirtyMinutes(t *testing.T) {
	t.Parallel()
	var tr Tracker
	tr.Observe([]Sandbox{{Name: "b-1", Phase: "Provisioning"}, {Name: "a-1", Phase: "Provisioning"}}, t0)
	checkStuck(t, &tr, t0.Add(29*time.Minute), nil)
	checkStuck(t, &tr, t0.Add(After), []Finding{{"a-1", "Provisioning", After}, {"b-1", "Provisioning", After}})
}

func TestStuckClockRestartsAndForgets(t *testing.T) {
	t.Parallel()
	var tr Tracker
	tr.Observe([]Sandbox{{Name: "a", Phase: "Provisioning"}, {Name: "b", Phase: "Provisioning"}, {Name: "c", Phase: "Provisioning"}}, t0)
	tr.Observe([]Sandbox{{Name: "a", Phase: "Installing"}, {Name: "b", Phase: "Ready"}, {Name: "c", Phase: "Provisioning"}}, t0.Add(20*time.Minute))
	checkStuck(t, &tr, t0.Add(30*time.Minute), []Finding{{"c", "Provisioning", 30 * time.Minute}})
	tr.Observe([]Sandbox{{Name: "a", Phase: "Installing"}, {Name: "b", Phase: "Provisioning"}}, t0.Add(40*time.Minute))
	checkStuck(t, &tr, t0.Add(50*time.Minute), []Finding{{"a", "Installing", 30 * time.Minute}})
	tr.Observe([]Sandbox{{Name: "a", Phase: "Installing"}}, t0.Add(-time.Hour))
	checkStuck(t, &tr, t0.Add(-time.Hour+After), []Finding{{"a", "Installing", After}})
}

// TestStuckClockStartsAtTheGatewaysTime: a sandbox's clock starts at the
// gateway's time when the listing reports one, so a restarted tracker names a
// sandbox it never saw before; a zero or future time starts it at now, a later
// reading can move it back and never forward, and a phase change starts it at
// the new phase's gateway time (gt-euv5r8).
func TestStuckClockStartsAtTheGatewaysTime(t *testing.T) {
	t.Parallel()
	const name = "a-1"
	type read struct {
		at          time.Time
		phase       string
		gatewayTime time.Time
	}
	for _, tc := range []struct {
		name  string
		reads []read
		at    time.Time
		want  []Finding
	}{
		{"first read with a gateway time", []read{{t0, "Provisioning", t0.Add(-45 * time.Minute)}}, t0, []Finding{{name, "Provisioning", 45 * time.Minute}}},
		{"zero since", []read{{t0, "Provisioning", time.Time{}}}, t0.Add(After), []Finding{{name, "Provisioning", After}}},
		{"future since", []read{{t0, "Provisioning", t0.Add(time.Hour)}}, t0.Add(After), []Finding{{name, "Provisioning", After}}},
		{"earlier since wins", []read{{t0, "Provisioning", time.Time{}}, {t0.Add(10 * time.Minute), "Provisioning", t0.Add(-45 * time.Minute)}}, t0.Add(10 * time.Minute), []Finding{{name, "Provisioning", 55 * time.Minute}}},
		{"later since ignored", []read{{t0, "Provisioning", time.Time{}}, {t0.Add(10 * time.Minute), "Provisioning", t0.Add(5 * time.Minute)}}, t0.Add(After), []Finding{{name, "Provisioning", After}}},
		{"phase change", []read{{t0, "Provisioning", t0.Add(-time.Hour)}, {t0.Add(10 * time.Minute), "Installing", t0.Add(-40 * time.Minute)}}, t0.Add(10 * time.Minute), []Finding{{name, "Installing", 50 * time.Minute}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var tr Tracker
			for _, r := range tc.reads {
				tr.Observe([]Sandbox{{Name: name, Phase: r.phase, Since: r.gatewayTime}}, r.at)
			}
			checkStuck(t, &tr, tc.at, tc.want)
		})
	}
}

func TestStuckIgnoredPhases(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"", " ", "ready", " Ready ", "RUNNING", "Error", "failed"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			var tr Tracker
			tr.Observe([]Sandbox{{Name: "sb", Phase: phase}, {Name: "  ", Phase: "Provisioning"}}, t0)
			checkStuck(t, &tr, t0.Add(After), nil)
		})
	}
}
