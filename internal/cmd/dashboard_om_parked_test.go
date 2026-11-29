package cmd

import (
	"testing"
	"time"
)

// A parked landing logs no [land] line: the worker logs "<rig>: <bead>:
// <stage> failed, PARKED until ...", whose stage may hold spaces. That line
// must end the bead's merge and drop its running row (gt-h6s60z). The lines go
// through scanLog, so the prefilter is exercised too.
func TestScanLogEndsAMergeAtThePark(t *testing.T) {
	t.Parallel()
	const (
		landing = "2026/10/12 19:58:10 landing_worker: gastown: gt-7qz2h: landing failed, PARKED until the cause is fixed and the daemon restarts, or the bead is labeled gt:landing-retry: landing failed at ci: 4 consecutive status reads failed"
		tip     = "2026/10/12 19:58:10 landing_worker: gastown: gt-7qz2h: reading the branch tip failed, PARKED until the cause is fixed and the daemon restarts, or the bead is labeled gt:landing-retry: no ref"
	)
	for name, park := range map[string]string{"the landing stage": landing, "a stage with spaces": tip} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &omReader{logPath: omTestLogFile(t, omTestMergeLine, park)}
			if err := r.scanLog(); err != nil {
				t.Fatal(err)
			}
			if m, ok := r.merges["gt-7qz2h"]; !ok || !m.Done {
				t.Fatalf("merge = %+v, want it ended by the PARKED line", m)
			}
			if got := len(r.running(time.Date(2026, 10, 12, 0, 0, 0, 0, time.Local))); got != 0 {
				t.Errorf("running rows = %d, want 0", got)
			}
		})
	}
}

// A PARK line ends only the merge it names and only one that began before it;
// a merge logged after the park is a retry that runs again.
func TestScanLogParkLeavesOtherMerges(t *testing.T) {
	t.Parallel()
	const (
		park      = "2026/10/12 19:58:10 landing_worker: gastown: gt-7qz2h: landing failed, PARKED until the cause is fixed and the daemon restarts, or the bead is labeled gt:landing-retry: landing failed at ci: unavailable"
		otherBead = "2026/10/12 19:58:10 landing_worker: gastown: gt-other: landing failed, PARKED until the cause is fixed and the daemon restarts, or the bead is labeled gt:landing-retry: landing failed at ci: unavailable"
		earlier   = "2026/10/12 19:50:00 landing_worker: gastown: gt-7qz2h: landing failed, PARKED until the cause is fixed and the daemon restarts, or the bead is labeled gt:landing-retry: landing failed at push: refused"
		retry     = "2026/10/12 20:01:00 landing_worker: [land] gt-7qz2h: merged 49f6dbfd onto origin/main (8d0d9b28) as 5e6f7a8b; pushing the merge candidate"
	)
	for name, lines := range map[string][]string{
		"another bead's park":            {omTestMergeLine, otherBead},
		"a park dated before the merge":  {omTestMergeLine, earlier},
		"a retry's merge after the park": {omTestMergeLine, park, retry},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &omReader{logPath: omTestLogFile(t, lines...)}
			if err := r.scanLog(); err != nil {
				t.Fatal(err)
			}
			if m, ok := r.merges["gt-7qz2h"]; !ok || m.Done {
				t.Fatalf("merge = %+v, want it still running", m)
			}
			if got := len(r.running(time.Date(2026, 10, 12, 0, 0, 0, 0, time.Local))); got != 1 {
				t.Errorf("running rows = %d, want 1", got)
			}
		})
	}
}
