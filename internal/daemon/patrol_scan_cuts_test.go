package daemon

import (
	"bytes"
	"log"
	"testing"

	"github.com/steveyegge/gastown/internal/patrolscan"
)

// TestPatrolScanCutsLog: a quiet report logs nothing, and a finding and an
// error log their two lines without the summary. (gt-ntva1l)
func TestPatrolScanCutsLog(t *testing.T) {
	t.Parallel()

	var quiet bytes.Buffer
	(&Daemon{logger: log.New(&quiet, "", 0)}).logPatrolCutReport(patrolscan.Report{Rig: "gastown", Checked: 3})
	if got := quiet.String(); got != "" {
		t.Errorf("a quiet report logged %q, want nothing", got)
	}

	var loud bytes.Buffer
	(&Daemon{logger: log.New(&loud, "", 0)}).logPatrolCutReport(patrolscan.Report{
		Rig:      "gastown",
		Checked:  2,
		Findings: []patrolscan.Finding{{Kind: "seat", Subject: "furiosa", Outcome: patrolscan.OutcomeRestarted}},
		Errors:   []string{"listing polecats: boom"},
	})
	want := "patrol_scan: gastown: seat furiosa: restarted\npatrol_scan: gastown: error: listing polecats: boom\n"
	if got := loud.String(); got != want {
		t.Fatalf("a report with a finding and an error logged %q, want %q (no summary line)", got, want)
	}
}
