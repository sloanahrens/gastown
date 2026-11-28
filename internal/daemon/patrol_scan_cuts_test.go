package daemon

import (
	"bytes"
	"context"
	"log"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/patrolscan"
)

// TestPatrolScanCutsEachRig: a nil context checks every rig in order, no rigs
// check nothing, and a cancel during the first check ends the walk after it
// (gt-41squ4).
func TestPatrolScanCutsEachRig(t *testing.T) {
	t.Parallel()

	t.Run("nil context", func(t *testing.T) {
		var got []string
		(&Daemon{}).eachCutRig([]string{"alpha", "beta", "gamma"}, func(rig string) { got = append(got, rig) })
		if want := []string{"alpha", "beta", "gamma"}; !slices.Equal(got, want) {
			t.Fatalf("checked %v, want %v", got, want)
		}
	})
	t.Run("no rigs", func(t *testing.T) {
		calls := 0
		(&Daemon{}).eachCutRig(nil, func(string) { calls++ })
		if calls != 0 {
			t.Fatalf("made %d checks, want none", calls)
		}
	})
	t.Run("cancel during first check", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var got []string
		(&Daemon{ctx: ctx}).eachCutRig([]string{"alpha", "beta", "gamma"}, func(rig string) {
			got = append(got, rig)
			cancel()
		})
		if want := []string{"alpha"}; !slices.Equal(got, want) {
			t.Fatalf("checked %v, want %v", got, want)
		}
	})
}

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
