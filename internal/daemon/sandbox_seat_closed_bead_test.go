package daemon

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// seedPolecatDir creates the seat's worktree directory that
// patrolScanHost.PolecatDirExists stats.
func seedPolecatDir(t *testing.T, town, rig, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(town, rig, "polecats", name), 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestClosedBeadKeep judges a cleanup status keep on a closed bead: a seat
// moved on or gone drops it, and every other record keeps (gt-ba6cy2). A keep
// the seat still counts as there logs its reason once (gt-uvppo3).
func TestClosedBeadKeep(t *testing.T) {
	t.Parallel()
	const ev = "bead " + movedOnLandedBead + " is closed, kept since 2026-11-12T15:57:28Z"
	const still = ev + ", but the seat still counts as there"
	const keep = cleanupStatusKeepPrefix + "has_unpushed: unpushed or unrecorded work keeps the seat"
	tests := []struct {
		name, status, hook, reason     string
		noSeat, badSeat, noBead, fails bool
		seatDir, unlanded              bool
		setup                          func(*testing.T, *keptSeatPatrol)
		wantDrop                       bool
		wantEv, wantErr                string
		// wantLog is the tail of the keep line, logged once; "" logs nothing.
		wantLog string

		// intent, when set, seeds the seat's intent record with its work and slung beads.
		intent *[2]string
	}{
		{name: "closed bead, seat moved on", status: "closed", hook: movedOnOtherBead, reason: keep, wantDrop: true, wantEv: ev + ", the seat holds " + movedOnOtherBead},
		{name: "closed bead, seat gone", status: "closed", reason: keep, noSeat: true, wantDrop: true, wantEv: ev + ", the seat is gone"},
		{name: "open bead, seat moved on", status: "open", hook: movedOnOtherBead, reason: keep},
		{name: "closed bead, seat on the kept bead", status: "closed", hook: movedOnLandedBead, reason: keep, seatDir: true, wantLog: still + " (hook \"" + movedOnLandedBead + "\", last source issue \"\", sandbox record absent)"},
		{name: "closed bead, seat names no bead", status: "closed", reason: keep, seatDir: true, wantLog: still + " (hook \"\", last source issue \"\", sandbox record absent)"},
		{name: "closed bead, orphan seat names the kept bead", status: "closed", reason: keep, wantDrop: true, wantEv: ev + ", the seat has no worktree and its record names no other bead", intent: &[2]string{"", movedOnLandedBead}},
		{name: "closed bead, orphan seat names no bead", status: "closed", reason: keep, wantDrop: true, wantEv: ev + ", the seat has no worktree and its record names no other bead", intent: &[2]string{}},
		{name: "closed bead, landing not landed", status: "closed", hook: movedOnLandedBead, reason: keep, unlanded: true, wantLog: still + " (hook \"" + movedOnLandedBead + "\", last source issue \"\", sandbox record absent)"},
		{name: "closed bead, intent names another bead", status: "closed", reason: keep, intent: &[2]string{movedOnLandedBead, movedOnOtherBead}, wantLog: still + " (hook \"" + movedOnLandedBead + "\", last source issue \"\", sandbox record absent)"},
		{name: "closed bead, worktree stat fails", status: "closed", reason: keep, wantErr: "cannot check the seat's worktree",
			setup: func(t *testing.T, p *keptSeatPatrol) {
				p.seatFields.AgentState, p.seatFields.HookBead, p.seatFields.LastSourceIssue = string(beads.AgentStateWorking), movedOnLandedBead, ""
				p.seedAgent()
				put(t, filepath.Join(p.town, endRig, "polecats"), "x")
			}},
		{name: "closed bead, silent seat, unreadable sandbox record", status: "closed", reason: keep, seatDir: true,
			setup: func(t *testing.T, p *keptSeatPatrol) {
				writeSeatRecordFacts(t, p.town, endRig, endPolecat, beads.AgentFields{}, "")
				put(t, filepath.Join(session.SandboxRegistryDir(p.town), p.host.sessionName(endRig, endPolecat)+".json"), "{")
			},
			wantLog: still + " (hook \"\", last source issue \"\", no seat record read, sandbox record unreadable: sandbox record " + session.PolecatSessionName(session.DefaultPrefix, endPolecat) + ": unexpected end of JSON input)"},
		{name: "closed bead, unreadable seat record", status: "closed", reason: keep, badSeat: true, wantErr: "cannot read its record"},
		{name: "bead lookup fails", status: "closed", hook: movedOnOtherBead, reason: keep, fails: true, wantErr: "store unavailable"},
		{name: "bead reads as no bead", status: "closed", hook: movedOnOtherBead, reason: keep, noBead: true, wantErr: "reads as no bead"},
		{name: "reason not a cleanup_status keep", status: "closed", hook: movedOnOtherBead, reason: seatWorksKeepPrefix + "gt-other", fails: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
			seedMovedOnRecord(t, p, tt.reason, !tt.unlanded)
			if tt.seatDir {
				seedPolecatDir(t, p.town, endRig, endPolecat)
			}
			r := keptSeatHookReader{issues: map[string]*beads.Issue{movedOnLandedBead: {ID: movedOnLandedBead, Status: tt.status}}, noBead: map[string]bool{movedOnLandedBead: tt.noBead}}
			if tt.fails {
				r.fail = map[string]error{movedOnLandedBead: errors.New("bd show: store unavailable")}
			}
			p.host.d.openWorkBeads = r.open
			if tt.intent != nil {
				seedIntentRecord(t, p.town, endRecordSeat, func(r *intent.Record) { r.WorkBead, r.SlungBead = tt.intent[0], tt.intent[1] })
			} else if tt.setup != nil {
				tt.setup(t, p)
			} else if !tt.noSeat {
				p.seatFields.AgentState, p.seatFields.HookBead, p.seatFields.LastSourceIssue = string(beads.AgentStateWorking), tt.hook, ""
				p.seedAgent()
				if tt.badSeat {
					p.brokenRecord()
				}
			}
			var logs strings.Builder
			p.host.d.logger = log.New(&logs, "", 0)
			for i := 0; i < 2; i++ {
				drop, evidence, err := p.host.closedBeadKeep(endRig, endPolecat, p.keptSeatOf(t))
				if drop != tt.wantDrop || evidence != tt.wantEv || (tt.wantErr == "") != (err == nil) || tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("closedBeadKeep #%d = %v, %q, %v; want %v, %q, %q", i+1, drop, evidence, err, tt.wantDrop, tt.wantEv, tt.wantErr)
				}
			}
			want, n := "patrol_scan: kept record of "+endRig+"/"+endPolecat+" kept: ", 0
			if tt.wantLog != "" {
				want, n = want+tt.wantLog, 1
			}
			if got := strings.Count(logs.String(), want); got != n {
				t.Errorf("the log over two judgments = %q; %q appears %d times, want %d", logs.String(), want, got, n)
			}
		})
	}
}

// TestClosedBeadKeepOrphanSubmittedSeat drives orphanSubmittedSeat's intent read error, which closedBeadKeep's earlier reads shadow.
func TestClosedBeadKeepOrphanSubmittedSeat(t *testing.T) {
	t.Parallel()
	p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
	p.brokenRecord()
	if got, err := p.host.orphanSubmittedSeat(endRig, endPolecat, keptSandboxSeatRecord{Bead: movedOnLandedBead, Landing: &sandboxSeatLanding{Landed: true}}); got || err == nil || !strings.Contains(err.Error(), "cannot read the seat's intent record") {
		t.Errorf("orphanSubmittedSeat = %v, %v; want false and an error reading the intent record", got, err)
	}
}
