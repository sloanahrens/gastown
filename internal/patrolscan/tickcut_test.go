package patrolscan

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/liveness"
)

// assessedDated counts Assess calls so a test shows TickCut takes no sample (gt-h7q5h5).
type assessedDated struct {
	*datedCutFake
	assessed int
}

func (f *assessedDated) Assess(rig, p string) liveness.Result {
	f.assessed++
	return f.datedCutFake.Assess(rig, p)
}

// tickCutCase is one TickCut scenario; setup may change the fake before the tick.
type tickCutCase struct {
	name   string
	dater  bool
	setup  func(*fakeEnv, *cutFake, *datedCutFake)
	want   Outcome // "" = no finding
	detail string
	reads  int // StreamCutAt calls a dated host allows
}

// runTickCut runs each case against a cut record six minutes old.
func runTickCut(t *testing.T, cases []tickCutCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := newFake()
			liveQuiet(base, "ruby", 0)
			cut := &cutFake{fakeEnv: base, cut: map[string]bool{"ruby": true}, cutErr: map[string]error{}}
			dated := &datedCutFake{cutFake: cut, cutAt: map[string]time.Time{"ruby": now.Add(-6 * time.Minute)}}
			if tc.setup != nil {
				tc.setup(base, cut, dated)
			}
			env := &assessedDated{datedCutFake: dated}
			s := scanner(base, nil)
			if tc.dater {
				s.env = env
			} else {
				s.env = cut
			}
			r := s.TickCut("gastown", "ruby")
			if r.Rig != "gastown" || r.Checked != 1 {
				t.Fatalf("report rig=%q checked=%d, want gastown/1", r.Rig, r.Checked)
			}
			if got := len(base.restarts) == 1 && base.restarts[0] == "ruby"; got != (tc.want == OutcomeRevived) {
				t.Fatalf("restarts = %v, want one exactly when revived; report %v", base.restarts, r.Lines())
			}
			if tc.want == "" && len(r.Findings) != 0 {
				t.Fatalf("findings = %v, want none; report %v", r.Findings, r.Lines())
			}
			if tc.want != "" {
				if f := seatFinding(t, r, "ruby"); f.Outcome != tc.want || !strings.Contains(f.Detail, tc.detail) {
					t.Fatalf("finding = %q %q, want %q with %q; report %v", f.Outcome, f.Detail, tc.want, tc.detail, r.Lines())
				}
			}
			if tc.dater && (dated.reads != tc.reads || env.assessed != 0) {
				t.Fatalf("StreamCutAt/Assess = %d/%d, want %d/0; a cut read takes no liveness sample", dated.reads, env.assessed, tc.reads)
			}
		})
	}
}

// gt-h7q5h5: TickCut revives a seat whose cut record is older than reviveQuiet
// from its age alone, with no liveness sample; a younger cut, an intact stream
// and a host without StreamCutDater restart nothing.
func TestTickCutRevives(t *testing.T) {
	t.Parallel()
	runTickCut(t, []tickCutCase{
		{"cut older than reviveQuiet revives", true, nil, OutcomeRevived, "model stream was cut", 1},
		{"cut younger than reviveQuiet is left", true, func(_ *fakeEnv, _ *cutFake, d *datedCutFake) {
			d.cutAt["ruby"] = now.Add(-2 * time.Minute)
		}, "", "", 1},
		{"intact stream is left", true, func(_ *fakeEnv, c *cutFake, _ *datedCutFake) { c.cut["ruby"] = false }, "", "", 1},
		{"host without StreamCutDater revives nothing", false, nil, "", "", 0},
	})
}

// gt-h7q5h5: TickCut leaves a held, submitted or unreadable intent record
// alone, the unreadable one as Unknown; a failed stream read stays Unknown.
func TestTickCutLeaves(t *testing.T) {
	t.Parallel()
	runTickCut(t, []tickCutCase{
		{"parked intent is silent", true, func(e *fakeEnv, _ *cutFake, _ *datedCutFake) {
			e.intents["ruby"] = intent.Record{Desired: intent.DesiredPark}
		}, "", "", 0},
		{"frozen intent is silent", true, func(e *fakeEnv, _ *cutFake, _ *datedCutFake) {
			e.intents["ruby"] = intent.Record{Frozen: true}
		}, "", "", 0},
		{"submitted intent is silent", true, func(e *fakeEnv, _ *cutFake, _ *datedCutFake) {
			e.intents["ruby"] = intent.Record{Desired: intent.DesiredSubmitted}
		}, "", "", 0},
		{"unreadable intent is Unknown", true, func(e *fakeEnv, _ *cutFake, _ *datedCutFake) {
			e.intentErr["ruby"] = errors.New("intent: permission denied")
		}, OutcomeUnknown, "intent record unreadable", 0},
		{"unreadable stream is Unknown", true, func(_ *fakeEnv, c *cutFake, _ *datedCutFake) {
			c.cutErr["ruby"] = errors.New("transcript: sandbox unreachable")
		}, OutcomeUnknown, "model stream unreadable", 1},
	})
}

// gt-mjpu9v: mergeCutReports names the rig, sums Checked and keeps findings and
// errors in the reports' order; no reports give a bare report for the rig.
func TestTickCutMerge(t *testing.T) {
	t.Parallel()
	first := Finding{Kind: "seat", Subject: "ruby", Outcome: OutcomeRevived}
	second := Finding{Kind: "seat", Subject: "jade", Outcome: OutcomeUnknown, Detail: "intent record unreadable"}
	reports := []Report{
		{Rig: "gastown", Checked: 1, Findings: []Finding{first}, Errors: []string{"polecats unreadable"}},
		{Rig: "gastown", Checked: 2, Findings: []Finding{second}, Errors: []string{"work unreadable"}},
	}

	t.Run("two reports join in order", func(t *testing.T) {
		t.Parallel()
		got := mergeCutReports("gastown", reports)
		if got.Rig != "gastown" || got.Checked != 3 {
			t.Fatalf("report rig=%q checked=%d, want gastown/3", got.Rig, got.Checked)
		}
		if want := []Finding{first, second}; !slices.Equal(got.Findings, want) {
			t.Fatalf("findings = %v, want %v", got.Findings, want)
		}
		if want := []string{"polecats unreadable", "work unreadable"}; !slices.Equal(got.Errors, want) {
			t.Fatalf("errors = %v, want %v", got.Errors, want)
		}
	})

	t.Run("no reports name only the rig", func(t *testing.T) {
		t.Parallel()
		got := mergeCutReports("gastown", nil)
		if got.Rig != "gastown" || got.Checked != 0 || len(got.Findings) != 0 || len(got.Errors) != 0 {
			t.Fatalf("report = %+v, want only rig gastown", got)
		}
	})
}
