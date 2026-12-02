package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/deadseats"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// The dispatchable-ready-bead predicate and the pool seat picture outlive the
// idle-seat dispatch check that introduced them (gt-rwp7z.3): the spec
// dispatcher's roster and the pool's admission read the seat helpers, and the
// ready board reads the predicate.

func TestIsActionableReadyBead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		issue *beads.Issue
		want  bool
	}{
		{"plain P2 task", &beads.Issue{ID: "gt-1", Title: "fix the thing", Priority: 2}, true},
		{"plain P0 bug", &beads.Issue{ID: "gt-2", Title: "[bug] broken", Priority: 0}, true},
		{"nil issue", nil, false},
		{"P3 backlog", &beads.Issue{ID: "gt-3", Title: "someday", Priority: 3}, false},
		{"unset priority", &beads.Issue{ID: "gt-4", Title: "unscored", Priority: -1}, false},
		{
			"agent bead",
			&beads.Issue{ID: "gt-gastown-polecat-flint", Title: "gt-gastown-polecat-flint", Priority: 2, Labels: []string{"gt:agent"}},
			false,
		},
		{
			"merge slot",
			&beads.Issue{ID: "gt-zdcv", Title: "merge-slot", Priority: 0, Labels: []string{"gt:merge-slot"}},
			false,
		},
		{
			"escalation",
			&beads.Issue{ID: "gt-5", Title: "[HIGH] disk full", Priority: 1, Labels: []string{"gt:escalation"}},
			false,
		},
		{
			"escalation titled without its label",
			&beads.Issue{ID: "gt-6", Title: "[CRITICAL] dolt is down", Priority: 0},
			false,
		},
		{
			"state collapse",
			&beads.Issue{ID: "gt-7", Title: "STATE_COLLAPSE gt-abc closed, MR still open", Priority: 1},
			false,
		},
		{
			"epic container",
			&beads.Issue{ID: "gt-8", Title: "[epic] de-flake the suite", Priority: 1, Type: "epic"},
			false,
		},
		{
			"label case and padding",
			&beads.Issue{ID: "gt-9", Title: "agent-ish", Priority: 2, Labels: []string{" GT:AGENT "}},
			false,
		},
		{
			// The operator's own work is not dispatchable: a sling of it
			// refuses (gt-21pl0).
			"operator-reserved bead",
			&beads.Issue{ID: "gt-10", Title: "Hand-run audit", Priority: 1, Labels: []string{"operator"}},
			false,
		},
		{
			"another label on the same bead shape",
			&beads.Issue{ID: "gt-11", Title: "Ordinary work", Priority: 1, Labels: []string{"run-blocker"}},
			true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isActionableReadyBead(tc.issue, 2, nil, nil); got != tc.want {
				t.Errorf("isActionableReadyBead = %v, want %v", got, tc.want)
			}
		})
	}
}

// The ceiling is the operator's, not a constant (gt-h2kyc): the same bead is
// backlog at the default and dispatchable work at a raised one, and an
// unscored bead is never dispatchable.
func TestIsActionableReadyBeadHonorsTheCeiling(t *testing.T) {
	t.Parallel()
	p3 := &beads.Issue{ID: "gt-3", Title: "someday", Priority: 3}
	if isActionableReadyBead(p3, 2, nil, nil) {
		t.Error("a P3 bead is dispatchable at the default P2 ceiling")
	}
	if !isActionableReadyBead(p3, 4, nil, nil) {
		t.Error("a P3 bead is backlog at a P4 ceiling")
	}
	if isActionableReadyBead(&beads.Issue{ID: "gt-u", Title: "unscored", Priority: -1}, 4, nil, nil) {
		t.Error("an unscored bead is dispatchable")
	}
}

// TestIsActionableReadyBead_HoldsRedMainBeadWhileItsRevertIsInFlight is
// gt-1fiv4: a bead the rig's red-main owner filed is not work to dispatch
// while that owner is undoing the same breakage. The predicate is
// specdispatch.RedMainHold's, so the dispatcher and the fold hold the same
// beads (gt-zkdwt).
func TestIsActionableReadyBead_HoldsRedMainBeadWhileItsRevertIsInFlight(t *testing.T) {
	t.Parallel()
	redMain := &beads.Issue{
		ID: "gt-3u7zu", Title: "gastown post-land test red", Priority: 1,
		Labels: []string{specdispatch.LabelRedMain},
	}
	revert := &specdispatch.Revert{Culprit: "gt-cq5gb"}
	plain := &beads.Issue{ID: "gt-plain", Title: "ordinary work", Priority: 1}

	if isActionableReadyBead(redMain, 2, revert, nil) {
		t.Error("a red-main bead is dispatchable while the rig's revert of the same breakage is in flight")
	}
	// The hold is the label's: a revert in flight does not hold the rig's
	// other work, and a red-main bead is work again once the revert is gone.
	if !isActionableReadyBead(plain, 2, revert, nil) {
		t.Error("a bead without the red-main label is held by another bead's revert")
	}
	if !isActionableReadyBead(redMain, 2, nil, nil) {
		t.Error("a red-main bead is held with no revert in flight")
	}
	if !isActionableReadyBead(redMain, 2, &specdispatch.Revert{}, nil) {
		t.Error("a revert with no culprit is no hold")
	}
}

// TestIsActionableReadyBead_AbsentRedMainStateCountsAsToday is the compat half
// of gt-1fiv4: a rig with no red-main state file reads as no revert, so the
// predicate counts its beads exactly as it did before the hold existed.
func TestIsActionableReadyBead_AbsentRedMainStateCountsAsToday(t *testing.T) {
	t.Parallel()
	bead := &beads.Issue{
		ID: "gt-3u7zu", Title: "gastown post-land test red", Priority: 1,
		Labels: []string{specdispatch.LabelRedMain},
	}

	rv := rigRevertInFlight(t.TempDir(), "gastown", func(string) bool { return false })
	if rv != nil {
		t.Fatalf("absent red-main state = %+v, want no revert", rv)
	}
	if !isActionableReadyBead(bead, 2, rv, nil) {
		t.Error("a red-main bead is held by a rig whose red-main state file does not exist")
	}
}

// ── The seat picture's sources (gt-thy6r) ───────────────────────────────────

// writeLandingSeat stages a seat mid-landing: the polecat's directory, so the
// seat exists, and the intent record `gt done` leaves behind — desired
// submitted, naming the work bead it handed to the landing worker. The seat
// was slung on no recorded agent.
func writeLandingSeat(t *testing.T, townRoot, rigName, polecatName, workBead string) {
	t.Helper()
	writeLandingSeatOnAgent(t, townRoot, rigName, polecatName, workBead, "")
}

// writeLandingSeatOnAgent is writeLandingSeat for a seat slung on agent: a
// submission keeps the agent the sling recorded (intent.MarkSubmitted does not
// clear it), so a fixture that stages a slung seat's landing names it too.
func writeLandingSeatOnAgent(t *testing.T, townRoot, rigName, polecatName, workBead, agent string) {
	t.Helper()
	// The seat picture reads the town's rig registry; a town without one
	// cannot be read, so the fixture names its rig.
	writeTestRigsConfig(t, townRoot, rigName)
	if err := os.MkdirAll(filepath.Join(townRoot, rigName, "polecats", polecatName), 0o755); err != nil {
		t.Fatal(err)
	}
	writeIntentRecord(t, intent.Seat{Rig: rigName, Role: constants.RolePolecat, Name: polecatName}, townRoot,
		intent.Record{Desired: intent.DesiredSubmitted, WorkBead: workBead, Agent: agent})
}

// writeIntentRecord writes an intent record at its own seat path.
func writeIntentRecord(t *testing.T, seat intent.Seat, townRoot string, rec intent.Record) {
	t.Helper()
	if err := writeSeatRecord(townRoot, seat, rec); err != nil {
		t.Fatal(err)
	}
}

// writeSeatRecord is writeIntentRecord for a fixture with no *testing.T in
// hand (a town's helper that stages sessions itself).
func writeSeatRecord(townRoot string, seat intent.Seat, rec intent.Record) error {
	path := seat.Path(townRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// recordSlungSeats writes a seat record for every polecat session a fake lister
// holds, naming the agent its GT_AGENT holds. The fixture's GT_AGENT is what a
// sling recorded on the seat; production no longer reads it back from the
// session (gt-5h87d7), so a fixture that stages a slung seat stages its record
// too.
func recordSlungSeats(t *testing.T, townRoot string, lister sessionLister) {
	t.Helper()
	names, err := lister.ListSessions()
	if err != nil {
		t.Fatalf("recordSlungSeats: ListSessions: %v", err)
	}
	for _, name := range names {
		role, err := lister.GetEnvironment(name, "GT_ROLE")
		if err != nil {
			continue
		}
		rigName, polecatName, ok := parsePolecatRole(role)
		if !ok {
			continue
		}
		// A session that stages no GT_AGENT was slung on no agent: its record
		// names none. The agent is merged into the seat's record, so the facts a
		// fixture already wrote survive (gt-fqlkmr).
		agent, _ := lister.GetEnvironment(name, "GT_AGENT")
		seat := intent.Seat{Rig: rigName, Role: constants.RolePolecat, Name: polecatName}
		if _, err := intent.Update(townRoot, seat, func(r *intent.Record) error {
			r.Agent = agent
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// writeSeatClaim stages the claim a sling holds on a seat while its session is
// still starting, at the path and in the shape poolSeatClaimSessions reads.
func writeSeatClaim(t *testing.T, townRoot, id, agent string) {
	t.Helper()
	dir := poolSeatClaimDir(townRoot)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(poolSeatClaim{ID: id, PID: os.Getpid(), Agent: agent, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// submittedWork answers the batched seat-work read with the named beads as
// they look while they are still waiting to land.
func submittedWork(ids ...string) poolSeatWorkFunc {
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	return func(got []string) (map[string]*beads.Issue, error) {
		out := map[string]*beads.Issue{}
		for _, id := range got {
			if want[id] {
				out[id] = &beads.Issue{ID: id, Status: string(beads.StatusOpen), Labels: []string{land.LabelReadyToLand}}
			}
		}
		return out, nil
	}
}

// TestPoolSeatSessionsCountsEveryKindOfTakenSeat pins the three sources the
// picture is built from — the live session, the in-flight claim a sling writes
// before its session exists, and the seat mid-landing — against the fourth
// state, a seat that is simply free. The mid-landing case is the one the
// deleted seat-refill plugin and the first cut of the Go fold both counted as
// free (gt-thy6r, gt-59o9, gt-t8q5).
func TestPoolSeatSessionsCountsEveryKindOfTakenSeat(t *testing.T) {
	t.Parallel()
	pool := seatPool("deepseek-flash", 3)
	live := &fakeLister{sessions: map[string]map[string]string{
		"gt-jade": {"GT_ROLE": "gastown/polecats/jade", "GT_AGENT": "deepseek-flash"},
	}}

	cases := []struct {
		name    string
		lister  sessionLister
		claim   bool
		landing bool
		want    int
	}{
		{"a live session holds the seat", live, false, false, 1},
		{"an in-flight claim holds the seat", &fakeLister{}, true, false, 1},
		{"a seat mid-landing holds the seat", &fakeLister{}, false, true, 1},
		{"no session, no claim, no submission: free", &fakeLister{}, false, false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTestRigsConfig(t, town, "gastown")
			recordSlungSeats(t, town, c.lister)
			work := submittedWork()
			if c.claim {
				writeSeatClaim(t, town, "claim-1", "deepseek-flash")
			}
			if c.landing {
				writeLandingSeat(t, town, "gastown", "ruby", "gt-ruby")
				work = submittedWork("gt-ruby")
			}

			got, err := poolSeatSessionsWith(c.lister, town, freeDeadSeats, work, pool)
			if err != nil {
				t.Fatalf("poolSeatSessionsWith: %v", err)
			}
			if n := poolSeatCount("deepseek-flash", got); n != c.want {
				t.Fatalf("seat count = %d, want %d (%+v)", n, c.want, got)
			}
		})
	}
}

// TestPoolSeatSessionsCountsDeadHookedSeats pins gt-tldj4 with the sessionless
// read gt-v5n2be settled on: a dead seat holds the pool's seat unless its
// measured read says it does not count toward capacity, whatever its hook
// holds. An unmeasured read — the zero value no path sets on purpose — counts
// the seat, so a bead-database hiccup refuses a sling rather than taking an
// occupied seat. The last case is the restart transition one step on: the same
// seat, live again, is one seat, so the restart cannot push the town over the
// cap.
func TestPoolSeatSessionsCountsDeadHookedSeats(t *testing.T) {
	t.Parallel()
	pool := seatPool("deepseek-flash", 3)

	held := deadSeatRead(false)
	held.HookHeld = true

	cases := []struct {
		name     string
		state    poolSeatState
		sessions map[string]map[string]string
		want     int
	}{
		{
			name:  "dead session with the bead still hooked holds the seat",
			state: held,
			want:  1,
		},
		{
			name:  "a measured read that does not count frees the seat",
			state: deadSeatRead(true),
			want:  0,
		},
		{
			name:  "the same seat live again is still exactly one seat",
			state: held,
			sessions: map[string]map[string]string{
				"gt-ember": {"GT_ROLE": "gastown/polecats/ember", "GT_AGENT": "deepseek-flash"},
			},
			want: 1,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTestRigsConfig(t, town, "gastown")
			writeTownPolecatDir(t, town, "gastown", "ember")
			recordSlungSeats(t, town, &fakeLister{sessions: c.sessions})

			disposition := func(rigName, polecatName string) (poolSeatState, error) {
				if rigName != "gastown" || polecatName != "ember" {
					t.Fatalf("unexpected seat read %s/%s", rigName, polecatName)
				}
				return c.state, nil
			}
			got, err := poolSeatSessionsWith(&fakeLister{sessions: c.sessions}, town, disposition, nil, pool)
			if err != nil {
				t.Fatalf("poolSeatSessionsWith: %v", err)
			}
			if n := poolSeatCount("deepseek-flash", got); n != c.want {
				t.Fatalf("seat count = %d, want %d (%+v)", n, c.want, got)
			}
		})
	}
}

// writeSandboxSeat stages a sandboxed seat: the registry record that makes the
// session a sandbox's (routing and the dead-seat read both look it up by
// session name) and the seat's intent record with the patrol's last sample and
// the agent its sling recorded.
func writeSandboxSeat(t *testing.T, town, sessionName, rigName, polecatName, agent string, progress *intent.Progress) {
	t.Helper()
	if err := session.WriteSandboxRecord(town, session.SandboxRecord{
		Session: sessionName, Rig: rigName, Polecat: polecatName, Profile: "openshell", Image: "gt",
	}); err != nil {
		t.Fatalf("WriteSandboxRecord: %v", err)
	}
	writeIntentRecord(t, intent.Seat{Rig: rigName, Role: constants.RolePolecat, Name: polecatName}, town,
		intent.Record{Progress: progress, Agent: agent})
}

// The roster's dead-seat answer is the verdict the patrol recorded for the
// seat, so a sandbox the patrol has given up on is not a working seat while
// one it has not — and a host seat, a seat with no sample, and a record that
// cannot be read — all keep their session (gt-tj446). The roster runs in its
// own process, so it cannot measure the patrol's phase grace itself; reading
// the recorded verdict is what keeps the two on one answer.
func TestSandboxSeatDeathsAreThePatrolsRecordedVerdict(t *testing.T) {
	t.Parallel()
	const sandbox = "gt-ember"
	dead := &intent.Progress{SampledAt: time.Unix(1760000000, 0), DeadSamples: 2}
	alive := &intent.Progress{SampledAt: time.Unix(1760000000, 0)}

	cases := []struct {
		name   string
		noTown bool
		stage  func(t *testing.T, town string)
		want   bool
	}{
		{
			name: "the patrol recorded the seat dead",
			stage: func(t *testing.T, town string) {
				writeSandboxSeat(t, town, sandbox, "gastown", "ember", "", dead)
			},
			want: true,
		},
		{
			name: "the patrol's last sample found the seat alive",
			stage: func(t *testing.T, town string) {
				writeSandboxSeat(t, town, sandbox, "gastown", "ember", "", alive)
			},
		},
		{
			name: "the seat has never been sampled",
			stage: func(t *testing.T, town string) {
				writeSandboxSeat(t, town, sandbox, "gastown", "ember", "", nil)
			},
		},
		{
			// A host seat has no sandbox record: the sandbox rule decides
			// nothing about it, whatever its liveness sample says.
			name: "a host seat is not judged by the sandbox rule",
			stage: func(t *testing.T, town string) {
				writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town,
					intent.Record{Progress: dead})
			},
		},
		{
			name: "a record that cannot be read is not a death",
			stage: func(t *testing.T, town string) {
				writeSandboxSeat(t, town, sandbox, "gastown", "ember", "", dead)
				path := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}.Path(town)
				if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:   "a caller with no town is handed no read at all",
			noTown: true,
			stage:  func(*testing.T, string) {},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			c.stage(t, town)
			readTown := town
			if c.noTown {
				readTown = ""
			}
			deadSeat := sandboxSeatDeathsFor(readTown)
			if c.noTown {
				if deadSeat != nil {
					t.Fatal("a caller with no town was handed a dead-seat read")
				}
				return
			}
			if deadSeat == nil {
				t.Fatal("a town was handed no dead-seat read")
			}
			if got := deadSeat(sandbox, "gastown", "ember"); got != c.want {
				t.Fatalf("dead = %v, want %v", got, c.want)
			}
		})
	}
}

// A sandbox seat the patrol has recorded dead is not a working seat even when
// its tmux still answers for it: the roster counts it dead-hooked while its
// bead is hooked, so a full pool says why it is full and no sling reads the
// seat free. A seat it holds no work on is free, and a seat the patrol has not
// judged dead is working (gt-tj446).
func TestPoolSeatSessionsCountsADeadSandboxSeatAsDeadHooked(t *testing.T) {
	t.Parallel()
	pool := seatPool("deepseek-flash", 3)
	held := deadSeatRead(false)
	held.HookHeld = true
	free := deadSeatRead(true)
	const sandbox = "gt-ember"
	answering := &fakeLister{sessions: map[string]map[string]string{
		sandbox: {"GT_ROLE": "gastown/polecats/ember", "GT_AGENT": "deepseek-flash"},
	}}
	recordedDead := &intent.Progress{SampledAt: time.Unix(1760000000, 0), DeadSamples: 2}
	recordedWaiting := &intent.Progress{SampledAt: time.Unix(1760000000, 0), DeadSamples: 1}
	recordedAlive := &intent.Progress{SampledAt: time.Unix(1760000000, 0)}

	cases := []struct {
		name     string
		state    poolSeatState
		progress *intent.Progress
		noTown   bool // the caller has no registry and no records to read
		want     int
		wantHeld bool
	}{
		{"a dead sandbox seat holding work is dead-hooked", held, recordedDead, false, 1, true},
		{"a dead sandbox seat holding nothing is free", free, recordedDead, false, 0, false},
		{"a seat the patrol is still waiting on is working", held, recordedWaiting, false, 1, false},
		{"a live sandbox seat is working", held, recordedAlive, false, 1, false},
		{"a caller with no town keeps the seat", held, recordedDead, true, 1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTestRigsConfig(t, town, "gastown")
			writeTownPolecatDir(t, town, "gastown", "ember")
			// The sandbox registry record is always staged: the case is a sandbox
			// seat, and noTown only withholds the town from the sandbox read.
			writeSandboxSeat(t, town, sandbox, "gastown", "ember", "deepseek-flash", c.progress)
			disposition := func(rigName, polecatName string) (poolSeatState, error) {
				if rigName != "gastown" || polecatName != "ember" {
					t.Fatalf("unexpected seat read %s/%s", rigName, polecatName)
				}
				return c.state, nil
			}
			readTown := town
			if c.noTown {
				readTown = ""
			}

			got, err := poolOccupiedSessions(answering, town, disposition, nil, pool, time.Now, sandboxSeatDeathsFor(readTown))
			if err != nil {
				t.Fatalf("poolOccupiedSessions: %v", err)
			}
			if n := poolSeatCount("deepseek-flash", got); n != c.want {
				t.Fatalf("seat count = %d, want %d (%+v)", n, c.want, got)
			}
			roster := specRosterFrom(got, nil)
			if deadHooked := roster.DeadHooked["deepseek-flash"]; (deadHooked > 0) != c.wantHeld {
				t.Fatalf("roster dead-hooked = %d, want held=%v (%+v)", deadHooked, c.wantHeld, roster)
			}
			for _, s := range got {
				if s.deadHooked != (c.wantHeld && s.rig == "gastown") {
					t.Fatalf("session %+v deadHooked = %v, want %v", s, s.deadHooked, c.wantHeld)
				}
			}
		})
	}
}

// An unreadable seat record counts its seat under config.UnknownSeatAgent: the
// seat still takes its place in the pool's total, no class is credited with it,
// and it is not a refusal. The session's own GT_AGENT is not the fallback.
func TestPoolSeatSessionsCountsAnUnreadableSeatRecordUnderUnknown(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", "jade")
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "jade"}
	if err := os.MkdirAll(filepath.Dir(seat.Path(town)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seat.Path(town), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	live := &fakeLister{sessions: map[string]map[string]string{
		"gt-jade": {"GT_ROLE": "gastown/polecats/jade", "GT_AGENT": "deepseek-flash"},
	}}
	held := poolSeatState{
		Disposition: polecat.WorkstateDisposition{
			Verdict: polecat.WorkstateVerdictNeedsRecovery, NeedsRecovery: true, CountsTowardCapacity: true,
		},
		HookHeld: true,
	}
	disposition := func(string, string) (poolSeatState, error) { return held, nil }

	got, err := poolOccupiedSessions(live, town, disposition, nil,
		seatPool("deepseek-flash", 3), time.Now, sandboxSeatDeathsFor(town))
	if err != nil {
		t.Fatalf("poolOccupiedSessions err = %v; want the seat counted, not a refusal", err)
	}
	if len(got) != 1 || got[0].agent != config.UnknownSeatAgent {
		t.Fatalf("poolOccupiedSessions = %+v; want one seat under %s, not the session's GT_AGENT", got, config.UnknownSeatAgent)
	}
}

// A live seat with no record at all is counted under config.UnknownSeatAgent,
// not on no class and not on a class nothing names. intent.Read answers an
// empty record for a missing file, so without the absent-record branch the
// seat's agent is "": it counts for no agent, and its seat is uncounted against
// every cap. A one-seat map shows the difference — the roster credits the sole
// seat with an empty agent, but nothing with the unknown class.
func TestPoolSeatSessionsCountsALiveSeatWithNoRecordUnderUnknown(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", "jade")
	live := &fakeLister{sessions: map[string]map[string]string{
		"gt-jade": {"GT_ROLE": "gastown/polecats/jade", "GT_AGENT": "deepseek-flash"},
	}}
	held := poolSeatState{
		Disposition: polecat.WorkstateDisposition{
			Verdict: polecat.WorkstateVerdictNeedsRecovery, NeedsRecovery: true, CountsTowardCapacity: true,
		},
		HookHeld: true,
	}
	disposition := func(string, string) (poolSeatState, error) { return held, nil }
	pool := seatPool("deepseek-flash", 3)

	got, err := poolOccupiedSessions(live, town, disposition, nil,
		pool, time.Now, sandboxSeatDeathsFor(town))
	if err != nil {
		t.Fatalf("poolOccupiedSessions: %v", err)
	}
	if len(got) != 1 || got[0].agent != config.UnknownSeatAgent {
		t.Fatalf("poolOccupiedSessions = %+v; want one seat under %s, not on no class and not on the session's GT_AGENT", got, config.UnknownSeatAgent)
	}
	if n := poolSeatCount("deepseek-flash", got); n != 0 {
		t.Errorf("deepseek-flash seat count = %d; a seat with no record must not be credited to a class", n)
	}
	if n := poolSeatCount(config.UnknownSeatAgent, got); n != 1 {
		t.Errorf("unknown seat count = %d, want 1: the seat still holds its place in the pool", n)
	}
	ts := config.NewTownSettings()
	ts.PolecatPool = pool
	roster := specRosterFrom(got, ts)
	if roster.Live[config.UnknownSeatAgent] != 1 || roster.Live["deepseek-flash"] != 0 {
		t.Errorf("roster live = %+v; want the one seat under %s", roster.Live, config.UnknownSeatAgent)
	}
}

// The unreadable-record reader warns once per reader, naming the seat. A reader
// serves one occupancy read, so a record that stays unreadable between two
// listing calls warns on the first read only.
func TestPoolSeatAgentWarnsOnceOnAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "flint"}
	if err := os.MkdirAll(filepath.Dir(seat.Path(town)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seat.Path(town), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	read := poolSeatAgentTo(town, &out)

	for range 2 {
		agent, err := read("gastown", "flint")
		if err == nil {
			t.Fatalf("read = %q, nil; want the unreadable-record error", agent)
		}
	}
	want := "warning: gastown/flint's seat record cannot be read, holding its seat"
	if got := out.String(); strings.Count(got, want) != 1 {
		t.Fatalf("warning wrote %q; want exactly one line naming gastown/flint and the held seat", got)
	}
}

// A death the patrol has not confirmed is not a death the roster reports: below
// the configured dead-sample count the patrol only waits, so the seat keeps its
// live session, the session's created time (which arms the spec dispatcher's
// spawn stagger) and the session's own GT_AGENT. The roster reads the same
// configured count, so a town that sets dead_samples to 1 confirms on the first
// sample in both processes (gt-4rxdi).
func TestPoolSeatSessionsKeepsASandboxSeatShortOfTheDeadThreshold(t *testing.T) {
	t.Parallel()
	pool := seatPool("deepseek-flash", 3)
	const sandbox = "gt-ember"
	created := time.Unix(1760000000, 0)
	held := poolSeatState{
		Disposition: polecat.WorkstateDisposition{
			Verdict: polecat.WorkstateVerdictNeedsRecovery, NeedsRecovery: true, CountsTowardCapacity: true,
		},
		HookHeld: true,
	}
	cases := []struct {
		name     string
		deadSet  int // the patrol's configured dead_samples; 0 leaves it unset
		wantDead bool
	}{
		{"the default threshold keeps a seat at one dead sample", 0, false},
		{"a configured threshold of one confirms it", 1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTestRigsConfig(t, town, "gastown")
			writeTownPolecatDir(t, town, "gastown", "ember")
			if c.deadSet > 0 {
				cfg := &daemon.DaemonPatrolConfig{Patrols: &daemon.PatrolsConfig{
					PatrolScan: &daemon.PatrolScanConfig{Enabled: true, DeadSamples: c.deadSet},
				}}
				if err := daemon.SavePatrolConfig(town, cfg); err != nil {
					t.Fatalf("SavePatrolConfig: %v", err)
				}
			}
			writeSandboxSeat(t, town, sandbox, "gastown", "ember", "deepseek-flash",
				&intent.Progress{SampledAt: created, DeadSamples: 1})
			answering := &fakeLister{
				sessions: map[string]map[string]string{
					sandbox: {"GT_ROLE": "gastown/polecats/ember", "GT_AGENT": "deepseek-flash"},
				},
				created: map[string]time.Time{sandbox: created},
			}

			heldRead := func(string, string) (poolSeatState, error) { return held, nil }
			got, err := poolOccupiedSessions(answering, town, heldRead, nil, pool, time.Now, sandboxSeatDeathsFor(town))
			if err != nil {
				t.Fatalf("poolOccupiedSessions: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("seat picture = %+v, want the one session", got)
			}
			if s := got[0]; s.deadHooked != c.wantDead {
				t.Fatalf("session %+v deadHooked = %v, want %v", s, s.deadHooked, c.wantDead)
			}
			roster := specRosterFrom(got, nil)
			if n := roster.DeadHooked["deepseek-flash"]; (n > 0) != c.wantDead {
				t.Fatalf("roster dead-hooked = %d, want %v (%+v)", n, c.wantDead, roster)
			}
			if c.wantDead {
				return
			}
			if s := got[0]; !s.created.Equal(created) || s.agent != "deepseek-flash" {
				t.Fatalf("session = %+v, want created %v and the session's own GT_AGENT", s, created)
			}
			if roster.Newest != created {
				t.Fatalf("roster newest = %v, want the session's created %v", roster.Newest, created)
			}
		})
	}
}

// A patrol config that does not parse leaves the roster on the compiled
// default, and the patrol itself falls back to the same count when its loader
// hands it no config: the two processes have to confirm a death at one count,
// or the roster calls a seat dead the patrol still holds (gt-4rxdi).
func TestSandboxDeadSamplesReadsTheCompiledDefaultWhenTheConfigIsUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, constants.DirMayor), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	broken := filepath.Join(town, constants.DirMayor, "daemon.json")
	if err := os.WriteFile(broken, []byte(`{"type":`), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := daemon.ReadPatrolConfig(town); err == nil {
		t.Fatal("ReadPatrolConfig accepted the broken config; the test does not reach the unreadable branch")
	}

	got := sandboxDeadSamples(town)
	if got != deadseats.DefaultSamples {
		t.Fatalf("sandboxDeadSamples over an unreadable config = %d, want the compiled default %d", got, deadseats.DefaultSamples)
	}
	if patrolscan.DefaultDeadSamples != got {
		t.Fatalf("the patrol scans with a dead-sample default of %d and the roster reads %d; the two would confirm a death at different counts", patrolscan.DefaultDeadSamples, got)
	}
}

// TestPoolSeatSessionsRestartKeepsTheCount walks the transition the fix is for:
// the crashed seat is counted while its session is gone, and stays counted when
// the supervisor restarts it. The count is the same on both sides, so the
// restart can no longer be the tick that pushes the town past its cap.
func TestPoolSeatSessionsRestartKeepsTheCount(t *testing.T) {
	t.Parallel()
	pool := seatPool("deepseek-flash", 3)
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", "ember")

	disposition := func(rigName, polecatName string) (poolSeatState, error) {
		return poolSeatState{
			Disposition: polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictNeedsRecovery, NeedsRecovery: true, CountsTowardCapacity: true},
			HookHeld:    true,
		}, nil
	}

	crashed, err := poolSeatSessionsWith(&fakeLister{}, town, disposition, nil, pool)
	if err != nil {
		t.Fatalf("poolSeatSessionsWith (crashed): %v", err)
	}
	if n := poolSeatCount("deepseek-flash", crashed); n != 1 {
		t.Fatalf("a crashed seat holds its seat: count = %d (%+v)", n, crashed)
	}

	restarted := &fakeLister{sessions: map[string]map[string]string{
		"gt-ember": {"GT_ROLE": "gastown/polecats/ember", "GT_AGENT": "deepseek-flash"},
	}}
	recordSlungSeats(t, town, restarted)
	after, err := poolSeatSessionsWith(restarted, town, disposition, nil, pool)
	if err != nil {
		t.Fatalf("poolSeatSessionsWith (restarted): %v", err)
	}
	if n := poolSeatCount("deepseek-flash", after); n != 1 {
		t.Fatalf("the restart must not change the count: got %d (%+v)", n, after)
	}
}

// writeTownPolecatDir makes one rig's polecat worktree directory, the seat
// enumeration poolDeadHookedSessions reads.
func writeTownPolecatDir(t *testing.T, townRoot, rigName, polecatName string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(townRoot, rigName, "polecats", polecatName), 0o755); err != nil {
		t.Fatalf("mkdir polecat %s/%s: %v", rigName, polecatName, err)
	}
}

// TestPoolLandingSeatEndsWithTheLabel pins that the intent record is only the
// cheap half of the signal: the bead decides. A submission pulled back for
// rework, or already landed, leaves a record the patrol scan has not corrected
// yet (gt-xs1ni); its bead no longer carries gt:ready-to-land, so the seat is
// free rather than held for a wait that is over.
func TestPoolLandingSeatEndsWithTheLabel(t *testing.T) {
	t.Parallel()
	pool := seatPool("deepseek-flash", 3)
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeLandingSeat(t, town, "gastown", "ruby", "gt-ruby")

	// The record says submitted, the bead says otherwise.
	over := func(got []string) (map[string]*beads.Issue, error) {
		out := map[string]*beads.Issue{}
		for _, id := range got {
			out[id] = &beads.Issue{ID: id, Status: string(beads.StatusOpen)}
		}
		return out, nil
	}
	got, err := poolSeatSessionsWith(&fakeLister{}, town, freeDeadSeats, over, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("want no occupied seat for a bead that is no longer submitted, got %+v", got)
	}

	// A record with no work bead names nothing to confirm, so it holds nothing.
	writeLandingSeat(t, town, "gastown", "opal", "")
	got, err = poolSeatSessionsWith(&fakeLister{}, town, freeDeadSeats, over, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("want no occupied seat for a submission with no bead, got %+v", got)
	}
}

// TestPoolLandingSeatSkipsASeatThatIsGone: an intent record outlives the seat
// it belongs to, and a seat that is gone holds nothing. Records that are not a
// polecat's — a witness, refinery or crew seat — hold no pool seat either.
func TestPoolLandingSeatSkipsASeatThatIsGone(t *testing.T) {
	t.Parallel()
	pool := seatPool("deepseek-flash", 3)
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")

	// A submitted record with no polecat directory behind it.
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ghost"}, town,
		intent.Record{Desired: intent.DesiredSubmitted, WorkBead: "gt-ghost"})
	// A submitted record for a seat that is not a polecat's.
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: "witness"}, town,
		intent.Record{Desired: intent.DesiredSubmitted, WorkBead: "gt-witness"})

	got, err := poolSeatSessionsWith(&fakeLister{}, town, nil, submittedWork("gt-ghost", "gt-witness"), pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("want no occupied seat, got %+v", got)
	}
}

// TestSpecRosterCountsACompletingSeatOnce is gt-xmcyk: `gt done` writes its
// Submitted record and then ends the session, and for those seconds the seat
// sits in both of the roster's sources at once. Counting both read 4/3 on a
// full pool and refused the tick a seat it had (2026-10-04 19:17:35 and
// 19:28:34). The roster here is the spec dispatcher's — the same
// poolSeatSessions → specRosterFrom path the tick line prints.
func TestSpecRosterCountsACompletingSeatOnce(t *testing.T) {
	t.Parallel()
	pool := seatPool("deepseek-flash", 3)
	ts := config.NewTownSettings()
	ts.PolecatPool = pool

	jade := map[string]map[string]string{
		"gt-jade": {"GT_ROLE": "gastown/polecats/jade", "GT_AGENT": "deepseek-flash"},
	}
	threeLive := map[string]map[string]string{
		"gt-jade":  {"GT_ROLE": "gastown/polecats/jade", "GT_AGENT": "deepseek-flash"},
		"gt-ruby":  {"GT_ROLE": "gastown/polecats/ruby", "GT_AGENT": "deepseek-flash"},
		"gt-ember": {"GT_ROLE": "gastown/polecats/ember", "GT_AGENT": "deepseek-flash"},
	}

	cases := []struct {
		name      string
		sessions  map[string]map[string]string
		landing   bool
		records   map[string]string // seats a sling recorded, and on which agent
		wantAgent string            // the class counted; empty means deepseek-flash
		want      int
	}{
		{"a seat live and still submitting counts once", jade, true, nil, "", 1},
		{"a seat mid-landing with no session counts once", nil, true, nil, "", 1},
		{"a live seat with no record counts once under the unknown class", jade, false, nil, config.UnknownSeatAgent, 1},
		{"the roster after gt done reads 3/3 while the session exits", threeLive, true,
			map[string]string{"ruby": "deepseek-flash", "ember": "deepseek-flash"}, "", 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTestRigsConfig(t, town, "gastown")
			work := submittedWork()
			if c.landing {
				writeLandingSeatOnAgent(t, town, "gastown", "jade", "gt-jade", "deepseek-flash")
				work = submittedWork("gt-jade")
			}
			for name, agent := range c.records {
				writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: name}, town,
					intent.Record{Agent: agent})
			}
			agent := c.wantAgent
			if agent == "" {
				agent = "deepseek-flash"
			}

			sessions, err := poolSeatSessionsWith(&fakeLister{sessions: c.sessions}, town, freeDeadSeats, work, pool)
			if err != nil {
				t.Fatalf("poolSeatSessionsWith: %v", err)
			}
			if got := specRosterFrom(sessions, ts).Live[agent]; got != c.want {
				t.Fatalf("%s roster = %d/%d, want %d/%d (%+v)", agent, got, 3, c.want, 3, sessions)
			}
		})
	}
}

// TestSessionlessSeatsCountOnTheAgentTheyWereSlung is gt-2q283: a seat with no
// tmux session — mid-landing after `gt done`, or dead-hooked and waiting for its
// supervised restart — is counted on the agent it was slung on, read from its
// intent record, rather than under the pool's own agent. The town is the shape
// of 2026-10-14: a two-seat claude-sonnet pool (the pool's only seat now, so the one
// a seat with no record falls back to) and a two-seat deepseek-flash hooked seat. A finished
// flash seat waiting to land read as Sonnet then, which made the tick line
// claude-sonnet 4/2 (1 dead-hooked), deepseek-flash 0/2 with two Sonnet sessions
// in the town.
func TestSessionlessSeatsCountOnTheAgentTheyWereSlung(t *testing.T) {
	t.Parallel()
	// The pool's only seat, which an unrecorded seat falls back to.
	pool := &config.PolecatPool{Seats: map[string]config.SeatConfig{"claude-sonnet": {Cap: 2}}, MaxTotal: intPtr(4)}
	// A map of two seats, the town's default agent being one of them. A seat
	// that records no agent is on neither by its record, and its restart
	// starts it on the polecat role default (the default agent, now that
	// role_agents.polecat is retired), so that is the seat it holds.
	seatMapPool := &config.PolecatPool{
		Seats:    map[string]config.SeatConfig{"claude-sonnet": {Cap: 1}, "claude-haiku": {Cap: 1}},
		MaxTotal: intPtr(2),
	}
	ts := config.NewTownSettings()
	ts.PolecatPool = pool

	cases := []struct {
		name string
		// seatMap runs the case on seatMapPool instead of pool.
		seatMap bool
		// deadHooked stages the seat as a crashed polecat whose bead is still
		// hooked instead of one mid-landing; one is no session at all and the
		// other is a session that ended.
		deadHooked bool
		// slungAgent is the agent the seat's record names. Empty is a seat
		// slung before the record existed, or one the sling left to the
		// pool's only seat.
		slungAgent string
		want       string
	}{
		{
			name:       "a seat mid-landing slung on deepseek-flash counts on deepseek-flash",
			slungAgent: "deepseek-flash",
			want:       "deepseek-flash",
		},
		{
			name:       "a dead-hooked seat counts on the agent it was slung on",
			deadHooked: true,
			slungAgent: "deepseek-flash",
			want:       "deepseek-flash",
		},
		{
			name: "a sessionless seat with no agent record falls back to the pool's only seat",
			want: "claude-sonnet",
		},
		{
			name:       "a dead-hooked seat with no agent record falls back to the pool's only seat",
			deadHooked: true,
			want:       "claude-sonnet",
		},
		{
			name:       "in a multi-seat map a dead-hooked seat with no agent record counts on the role default seat",
			seatMap:    true,
			deadHooked: true,
			want:       "claude-sonnet",
		},
		{
			name:    "in a multi-seat map a seat mid-landing with no agent record counts on the role default seat",
			seatMap: true,
			want:    "claude-sonnet",
		},
		{
			name:       "in a multi-seat map a dead-hooked seat still counts on the agent it was slung on",
			seatMap:    true,
			deadHooked: true,
			slungAgent: "claude-haiku",
			want:       "claude-haiku",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTestRigsConfig(t, town, "gastown")
			writeTownPolecatDir(t, town, "gastown", "jade")
			pool, ts := pool, ts
			if c.seatMap {
				pool = seatMapPool
				// The restart reads the default agent from the town's settings.
				ts = config.NewTownSettings()
				ts.DefaultAgent = "claude-sonnet"
				ts.PolecatPool = seatMapPool
				if err := config.SaveTownSettings(config.TownSettingsPath(town), ts); err != nil {
					t.Fatalf("SaveTownSettings: %v", err)
				}
			}

			seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "jade"}
			rec := intent.Record{Agent: c.slungAgent}
			// The seat's directory is read either way (gt-v5n2be); the landing
			// rows read it as a measured free seat and the dead row holds it.
			disposition := polecatDispositionFunc(freeDeadSeats)
			var work poolSeatWorkFunc
			if c.deadHooked {
				// A crashed polecat whose bead is still hooked: the seat-state
				// read is what holds it, and the record adds only the agent.
				disposition = func(_, _ string) (poolSeatState, error) {
					return poolSeatState{
						Disposition: polecat.WorkstateDisposition{
							Verdict:              polecat.WorkstateVerdictNeedsRecovery,
							NeedsRecovery:        true,
							CountsTowardCapacity: true,
						},
						HookHeld: true,
					}, nil
				}
			} else {
				rec.Desired = intent.DesiredSubmitted
				rec.WorkBead = "gt-jade"
				work = submittedWork("gt-jade")
			}
			writeIntentRecord(t, seat, town, rec)

			sessions, err := poolSeatSessionsWith(&fakeLister{}, town, disposition, work, pool)
			if err != nil {
				t.Fatalf("poolSeatSessionsWith: %v", err)
			}
			r := specRosterFrom(sessions, ts)
			if got := r.Live[c.want]; got != 1 {
				t.Fatalf("roster counted the seat %d times on %s, want 1 (%+v)\nthe sessionless seat read as: %+v",
					got, c.want, r.Live, sessions)
			}
			// Neither seat counted anywhere else: one seat is one seat, and the
			// pool's own seat is not where a seat another agent runs belongs.
			for agent, n := range r.Live {
				if n > 1 || (agent != c.want && n != 0) {
					t.Fatalf("the seat was counted on %s as well: %+v", agent, r.Live)
				}
			}
			if c.deadHooked && r.DeadHooked[c.want] != 1 {
				t.Fatalf("the dead-hooked breakdown lost the seat: %+v", r.DeadHooked)
			}
			// The pool's own seat cap is the count of polecats on its agent,
			// and cap arithmetic is unchanged: a seat another agent runs is
			// simply not one of its seats. The town's total still sees it.
			wantOnPoolSeat := 0
			if c.want == "claude-sonnet" {
				wantOnPoolSeat = 1
			}
			if n := poolSeatCount("claude-sonnet", sessions); n != wantOnPoolSeat {
				t.Fatalf("pool seat count = %d, want %d (%+v)", n, wantOnPoolSeat, sessions)
			}
			total := 0
			for _, n := range r.Live {
				total += n
			}
			if total != 1 {
				t.Fatalf("the town's total = %d, want 1 (%+v)", total, r.Live)
			}
		})
	}
}

// testServerMetadata names a database the way a tracked .beads/metadata.json
// does in gastown's server mode.
const testServerMetadata = `{"dolt_mode":"server","dolt_database":"beads_testrig"}`

func mkdirTestDir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

// TestHasBeadsDatabase pins the guard's contract: a rig has a database when one
// is reachable under the resolved beads directory, not when a tracked
// metadata.json merely names one.
func TestHasBeadsDatabase(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(t *testing.T, townRoot, rigPath string)
		want  bool
	}{
		{
			name:  "empty .beads directory",
			setup: func(*testing.T, string, string) {},
			want:  false,
		},
		{
			name: "tracked config.yaml without a database",
			setup: func(t *testing.T, _, rigPath string) {
				writeTestFile(t, filepath.Join(rigPath, ".beads", "config.yaml"), "status.custom: []\n")
			},
			want: false,
		},
		{
			name: "embedded dolt directory",
			setup: func(t *testing.T, _, rigPath string) {
				mkdirTestDir(t, filepath.Join(rigPath, ".beads", "dolt"))
			},
			want: true,
		},
		{
			// bd's embedded data root. A .beads directory carrying it needs no
			// metadata.json, so testing metadata.json alone would read the rig
			// as empty and report no ready work.
			name: "embeddeddolt directory",
			setup: func(t *testing.T, _, rigPath string) {
				mkdirTestDir(t, filepath.Join(rigPath, ".beads", "embeddeddolt", "beads", ".dolt"))
			},
			want: true,
		},
		{
			// A same-named regular file is not a database, and accepting it
			// would put the rig back on the store-open path.
			name: "dolt as a regular file",
			setup: func(t *testing.T, _, rigPath string) {
				writeTestFile(t, filepath.Join(rigPath, ".beads", "dolt"), "")
			},
			want: false,
		},
		{
			name: "unparseable metadata.json",
			setup: func(t *testing.T, _, rigPath string) {
				writeTestFile(t, filepath.Join(rigPath, ".beads", "metadata.json"), "{not json")
			},
			want: true,
		},
		{
			name: "metadata.json with no server database reference",
			setup: func(t *testing.T, _, rigPath string) {
				writeTestFile(t, filepath.Join(rigPath, ".beads", "metadata.json"), `{"dolt_mode":"embedded"}`)
			},
			want: true,
		},
		{
			name: "server mode naming a database the server has",
			setup: func(t *testing.T, townRoot, rigPath string) {
				mkdirTestDir(t, filepath.Join(townRoot, ".dolt-data", "beads_testrig"))
				writeTestFile(t, filepath.Join(rigPath, ".beads", "metadata.json"), testServerMetadata)
			},
			want: true,
		},
		{
			// The documented stale-metadata.json case: the file is tracked from
			// a workspace whose Dolt server had the database, this one does not.
			// It is an uninitialized rig, not a read failure.
			name: "server mode naming a database the server lacks",
			setup: func(t *testing.T, townRoot, rigPath string) {
				mkdirTestDir(t, filepath.Join(townRoot, ".dolt-data", "beads_other"))
				writeTestFile(t, filepath.Join(rigPath, ".beads", "metadata.json"), testServerMetadata)
			},
			want: false,
		},
		{
			name: "server mode with no town to look in",
			setup: func(t *testing.T, townRoot, rigPath string) {
				if err := os.RemoveAll(filepath.Join(townRoot, "mayor")); err != nil {
					t.Fatal(err)
				}
				writeTestFile(t, filepath.Join(rigPath, ".beads", "metadata.json"), testServerMetadata)
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			townRoot := t.TempDir()
			mkdirTestDir(t, filepath.Join(townRoot, "mayor"))
			writeTestFile(t, filepath.Join(townRoot, "mayor", "town.json"), "{}\n")
			rigPath := filepath.Join(townRoot, "testrig")
			mkdirTestDir(t, filepath.Join(rigPath, ".beads"))
			tt.setup(t, townRoot, rigPath)

			if got := hasBeadsDatabaseWith(filepath.Join(rigPath, ".beads"), os.Stat, func(string) string { return "" }, func(string) {}); got != tt.want {
				t.Errorf("hasBeadsDatabase() = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("missing directory", func(t *testing.T) {
		if hasBeadsDatabaseWith(filepath.Join(t.TempDir(), ".beads"), os.Stat, func(string) string { return "" }, func(string) {}) {
			t.Error("hasBeadsDatabase() = true for a directory that does not exist")
		}
	})
}

// TestPoolSeatSessionsDropsAnOverrunStoppedSeatOnceItsAgentBeadIsReset pins
// gt-2u3pv: the overrun guard hands the bead back (open, unassigned) and stops
// the session, but the polecat's agent bead kept naming it as hook_bead, so the
// roster counted the seat as dead-hooked until an operator reset it by hand.
// The stop now resets the agent bead the way a nuke does; the same seat read
// over that bead counts nothing.
func TestPoolSeatSessionsDropsAnOverrunStoppedSeatOnceItsAgentBeadIsReset(t *testing.T) {
	t.Parallel()
	pool := seatPool("deepseek-flash", 3)
	handedBack := &beads.Issue{ID: "gt-0pt32", Status: "open", Labels: []string{polecat.NeedsSplitLabel}}

	cases := []struct {
		name   string
		fields *beads.AgentFields
		want   int
	}{
		{"agent bead still names the handed-back bead", &beads.AgentFields{AgentState: "working", HookBead: "gt-0pt32"}, 1},
		{"agent bead reset by the stop", &beads.AgentFields{AgentState: string(beads.AgentStateNuked)}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTestRigsConfig(t, town, "gastown")
			writeTownPolecatDir(t, town, "gastown", "nux")
			reads := poolSeatReads{
				seatFields: func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
					return c.fields, nil
				},
				assigned: func(assignedIssueLookup, string, string) polecatActiveWorkEvidence {
					return polecatActiveWorkEvidence{}
				},
				show: func(_ beads.Client, id string) (*beads.Issue, error) {
					if id != handedBack.ID {
						return nil, beads.ErrNotFound
					}
					return handedBack, nil
				},
			}
			// The stop keeps the seat's worktree (the overrun guard keeps the
			// sandbox as it was); it is clean, so the reset seat is free.
			reads.probe = stageCleanProbeSeat(t, town, "gastown", "nux")
			sessions, err := poolSeatSessionsWith(&fakeLister{}, town, poolDispositionAnswering(town, reads), nil, pool)
			if err != nil {
				t.Fatalf("poolSeatSessionsWith: %v", err)
			}
			if n := poolSeatCount("deepseek-flash", sessions); n != c.want {
				t.Fatalf("pool seat count = %d, want %d (%+v)", n, c.want, sessions)
			}
		})
	}
}

// stageCleanProbeSeat leaves the seat a probeable worktree and returns the
// probe that answers it clean. A sessionless read that never probes — the
// recorded cleanup_status standing in — counts a seat the list frees; the
// worktree is what makes the two reads agree (gt-v5n2be).
func stageCleanProbeSeat(t *testing.T, town, rig, name string) func(string) polecat.LiveGitState {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(town, rig, "polecats", name, rig), 0o755); err != nil {
		t.Fatal(err)
	}
	return func(string) polecat.LiveGitState {
		return polecat.LiveGitState{Source: polecat.GitStateSourceLive, Branch: "polecat/gt-x"}
	}
}

// TestPoolSeatSessionsFreesACleanProbeWithoutACleanupStatus bridges the seat
// read's live and sessionless answers over a town fixture: a stop that keeps
// the worktree (the overrun guard keeps the sandbox as it was, and a hand-back
// keeps the seat's checkout) leaves a clean, probeable worktree behind, and the
// sessionless read frees that seat the way the list does.
func TestPoolSeatSessionsFreesACleanProbeWithoutACleanupStatus(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", "ember")
	if err := os.MkdirAll(filepath.Join(town, "gastown", "polecats", "ember", "gastown"), 0o755); err != nil {
		t.Fatal(err)
	}
	reads := poolSeatReadsAnswering(t, &beads.AgentFields{AgentState: string(beads.AgentStateNuked)}, polecatActiveWorkEvidence{})
	reads.probe = func(string) polecat.LiveGitState {
		return polecat.LiveGitState{Source: polecat.GitStateSourceLive, Branch: "polecat/gt-x"}
	}

	sessions, err := poolSeatSessionsWith(&fakeLister{}, town, poolDispositionAnswering(town, reads), nil, seatPool("deepseek-flash", 3))
	if err != nil {
		t.Fatalf("poolSeatSessionsWith: %v", err)
	}
	if n := poolSeatCount("deepseek-flash", sessions); n != 0 {
		t.Fatalf("pool seat count = %d, want the clean-probe seat freed (%+v)", n, sessions)
	}
}

// parkSeatAgo parks the polecat the way the overrun guard does, then backdates
// the park: Pause stamps now, and the release is a matter of how old the stamp is.
func parkSeatAgo(t *testing.T, town, rig, name string, ago time.Duration) {
	t.Helper()
	if err := agentpause.Pause(town, rig, constants.RolePolecat, name, "overrun (20 minute rule)", "overrun-guard", ""); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	seat := intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name}
	if _, err := intent.Update(town, seat, func(r *intent.Record) error {
		r.PausedAt = time.Now().UTC().Add(-ago)
		return nil
	}); err != nil {
		t.Fatalf("intent.Update: %v", err)
	}
}

// TestPoolDeadHookedSessions_ParkedSeatReleasesAfterThirtyMinutes is gt-t7k92:
// the overrun guard parks the seat it stops and crash detection skips a parked
// seat, so nothing restarts it and it held a seat for 23 hours. A sessionless
// park older than agentpause.ParkedSeatRelease stops being dead-hooked (it is parked-stale
// and counts nowhere); a younger one still holds its seat.
func TestPoolDeadHookedSessions_ParkedSeatReleasesAfterThirtyMinutes(t *testing.T) {
	t.Parallel()
	pool := &config.PolecatPool{Seats: map[string]config.SeatConfig{"deepseek-flash": {Cap: 1}}}
	hooked := func(_, _ string) (poolSeatState, error) {
		return poolSeatState{
			Disposition: polecat.WorkstateDisposition{CountsTowardCapacity: true},
			HookHeld:    true,
		}, nil
	}
	cases := []struct {
		name        string
		parkedAgo   time.Duration
		wantDead    int
		wantStale   int
		wantRefused bool
	}{
		{"parked 31 minutes ago releases the seat", 31 * time.Minute, 0, 1, false},
		{"parked 29 minutes ago still holds the seat", 29 * time.Minute, 1, 0, true},
		{"a park with no stamp keeps counting", 0, 1, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTestRigsConfig(t, town, "gastown")
			writeTownPolecatDir(t, town, "gastown", "mariner")
			if c.parkedAgo > 0 {
				parkSeatAgo(t, town, "gastown", "mariner", c.parkedAgo)
			} else {
				writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "mariner"}, town,
					intent.Record{Desired: intent.DesiredPark, Reason: "hand-edited"})
			}

			sessions, err := poolSeatSessionsWith(&fakeLister{}, town, hooked, nil, pool)
			if err != nil {
				t.Fatalf("poolSeatSessionsWith: %v", err)
			}
			dead, stale := 0, 0
			for _, s := range sessions {
				if s.deadHooked {
					dead++
				}
				if s.parkedStale {
					stale++
				}
			}
			if dead != c.wantDead || stale != c.wantStale {
				t.Fatalf("dead-hooked %d, parked-stale %d, want %d and %d (%+v)", dead, stale, c.wantDead, c.wantStale, sessions)
			}
			// The sessions go to the admission decision as the occupancy
			// source returns them: no call-site filter drops a stale park.
			_, reason, refused, _ := choosePoolAgent(pool, "", sessions, poolTestNow)
			if refused != c.wantRefused {
				t.Fatalf("refused = %v, want %v (%s)", refused, c.wantRefused, reason)
			}
		})
	}
}

// TestPoolDeadHookedSessions_SupervisorFreezeHoldsSeatPastThirtyMinutes: a
// seat the supervisor froze on an exhausted restart budget has no session and
// still holds its hooked bead. An hour-old freeze is not a stale park: it stays
// dead-hooked and counted, so the pool does not admit a polecat over the cap
// (gt-0rvkw).
func TestPoolDeadHookedSessions_SupervisorFreezeHoldsSeatPastThirtyMinutes(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", "mariner")
	frozenAt := time.Now().UTC().Add(-time.Hour)
	// The record the supervisor writes when the budget runs out
	// (supervisor.go restart path), not the Frozen flag alone.
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "mariner"}, town,
		intent.Record{
			Frozen:     true,
			Restarts:   []time.Time{frozenAt, frozenAt, frozenAt},
			Actor:      "supervisor",
			UpdatedAt:  frozenAt,
			Reason:     "restart budget exhausted: 3 restarts in 1h0m0s (last: crashed)",
			PausedBy:   "supervisor",
			PausedAt:   frozenAt,
			LastAction: &intent.Action{Verb: "restart", Reason: "crashed", Actor: "supervisor", Outcome: "refused", At: frozenAt},
		})
	// Control: an operator park of the same age is released, so the freeze
	// flag, not the age or the pause stamp, is what spares the first seat.
	writeTownPolecatDir(t, town, "gastown", "flint")
	parkSeatAgo(t, town, "gastown", "flint", time.Hour)
	pool := &config.PolecatPool{Seats: map[string]config.SeatConfig{"deepseek-flash": {Cap: 1}}}
	hooked := func(_, _ string) (poolSeatState, error) {
		return poolSeatState{
			Disposition: polecat.WorkstateDisposition{CountsTowardCapacity: true},
			HookHeld:    true,
		}, nil
	}

	sessions, err := poolSeatSessionsWith(&fakeLister{}, town, hooked, nil, pool)
	if err != nil {
		t.Fatalf("poolSeatSessionsWith: %v", err)
	}
	stale := 0
	for _, s := range sessions {
		if s.parkedStale {
			stale++
		}
	}
	if stale != 1 {
		t.Fatalf("parked-stale seats = %d, want 1: only the operator park is released (%+v)", stale, sessions)
	}
	if n := poolHeldCount(sessions); n != 1 {
		t.Fatalf("poolHeldCount = %d, want 1: a frozen seat still holds its seat (%+v)", n, sessions)
	}
}

// TestPoolCounts_SkipParkedStaleSeat: the pool's own tallies skip a released
// seat, the per-agent count and the max_total one alike, so no admission path
// has to filter the sessions first (gt-t7k92).
func TestPoolCounts_SkipParkedStaleSeat(t *testing.T) {
	t.Parallel()
	total := 1
	pool := &config.PolecatPool{
		Seats:    map[string]config.SeatConfig{"deepseek-flash": {Cap: 2}},
		MaxTotal: &total,
	}
	sessions := []poolSession{{name: "dead/gastown/mariner", agent: "deepseek-flash", parkedStale: true}}
	if n := poolSeatCount("deepseek-flash", sessions); n != 0 {
		t.Errorf("poolSeatCount = %d, want 0 for a released seat", n)
	}
	if n := poolHeldCount(sessions); n != 0 {
		t.Errorf("poolHeldCount = %d, want 0 for a released seat", n)
	}
	if _, reason, refused, _ := choosePoolAgent(pool, "deepseek-flash", sessions, poolTestNow); refused {
		t.Errorf("a released seat filled max_total: %s", reason)
	}
	held := append(sessions, poolSession{name: "live/ember", agent: "deepseek-flash"})
	if _, _, refused, _ := choosePoolAgent(pool, "deepseek-flash", held, poolTestNow); !refused {
		t.Error("a live session beside a released seat did not fill max_total 1")
	}
}

// deadHookedWalkTestTown stages one polecat directory per name under one rig,
// the enumeration poolDeadHookedSessions walks, and the pool those seats count
// against.
func deadHookedWalkTestTown(t *testing.T, names ...string) (string, *config.PolecatPool) {
	t.Helper()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	for _, name := range names {
		writeTownPolecatDir(t, town, "gastown", name)
	}
	return town, seatPool("deepseek-flash", 3)
}

// TestPoolDeadHookedCountsTheMeasuredDeadRead is the walk's behaviour after
// gt-v5n2be: a sessionless seat counts unless its measured read says it does
// not count toward capacity. The hook's answer no longer decides the seat, and
// a read that never reached a disposition (DeadRead false) counts it. A live
// session keeps its own seat, so the walk never runs for it.
func TestPoolDeadHookedCountsTheMeasuredDeadRead(t *testing.T) {
	t.Parallel()
	now := time.Unix(1760000000, 0)
	cases := []struct {
		name   string
		state  poolSeatState
		live   bool
		want   int
		probed int
	}{
		{"a measured read that counts holds the seat", deadSeatRead(false), false, 1, 1},
		{"a measured read that does not count frees the seat", deadSeatRead(true), false, 0, 1},
		{"an unmeasured read counts the seat", poolSeatState{}, false, 1, 1},
		{"a held hook does not override a measured free read", deadSeatRead(true), false, 0, 1},
		{"a live session keeps its seat and is not walked", deadSeatRead(false), true, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town, pool := deadHookedWalkTestTown(t, "ember")
			var live []poolSession
			if c.live {
				live = []poolSession{{name: "gt-ember", agent: "deepseek-flash", rig: "gastown", polecat: "ember"}}
			}
			disposition := func(string, string) (poolSeatState, error) { return c.state, nil }

			got, probed, err := poolDeadHookedSessions(town, pool, disposition, live, now)
			if err != nil {
				t.Fatalf("poolDeadHookedSessions: %v", err)
			}
			if len(got) != c.want {
				t.Fatalf("dead-hooked seats = %+v, want %d", got, c.want)
			}
			if probed != c.probed {
				t.Fatalf("probed %d worktrees, want %d", probed, c.probed)
			}
		})
	}
}

// TestPoolDeadHookedSeatCarriesItsDispositionClass pins that a counted
// dead-hooked seat names the class its measured disposition reads (gt-fp32o8):
// the ReuseStatus when it has one, the verdict when it has none, and unread for
// a measured read with no verdict to name.
func TestPoolDeadHookedSeatCarriesItsDispositionClass(t *testing.T) {
	t.Parallel()
	now := time.Unix(1760000000, 0)
	cases := []struct {
		name        string
		disposition polecat.WorkstateDisposition
		want        string
	}{
		{"a submitted seat is idle-submitted", polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictSubmitted, ReuseStatus: "idle-submitted", CountsTowardCapacity: true}, "idle-submitted"},
		{"a seat with no reuse status is its verdict", polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictNeedsRecovery, CountsTowardCapacity: true}, "needs_recovery"},
		{"a measured read with no verdict is unread", polecat.WorkstateDisposition{CountsTowardCapacity: true}, "unread"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town, pool := deadHookedWalkTestTown(t, "ember")
			state := poolSeatState{Disposition: c.disposition, DeadDisposition: c.disposition, DeadRead: true}
			disposition := func(string, string) (poolSeatState, error) { return state, nil }

			got, _, err := poolDeadHookedSessions(town, pool, disposition, nil, now)
			if err != nil {
				t.Fatalf("poolDeadHookedSessions: %v", err)
			}
			if len(got) != 1 || !got[0].deadHooked || got[0].deadClass != c.want {
				t.Fatalf("dead-hooked seats = %+v, want one dead-hooked seat of class %q", got, c.want)
			}
		})
	}
}

// TestPoolDeadHookedSeatCarriesWhetherItRunsNothing pins the runsNothing mark
// the walk gives a counted dead-hooked seat (gt-p1og4z): a measured seat with
// nothing held and an idle agent bead carries it, while held work, a working
// agent bead, a failed read and an unmeasured seat do not. A seat the walk does
// not count carries no mark at all.
func TestPoolDeadHookedSeatCarriesWhetherItRunsNothing(t *testing.T) {
	t.Parallel()
	now := time.Unix(1760000000, 0)
	cases := []struct {
		name    string
		state   poolSeatState
		err     error
		counted bool
		want    bool
	}{
		{"a measured unheld idle seat runs nothing", deadSeatRead(false), nil, true, true},
		{"a seat with held work runs something", poolSeatState{DeadDisposition: polecat.WorkstateDisposition{CountsTowardCapacity: true}, DeadRead: true, HookHeld: true}, nil, true, false},
		{"a working agent bead runs something", poolSeatState{DeadDisposition: polecat.WorkstateDisposition{CountsTowardCapacity: true}, DeadRead: true, AgentWorking: true}, nil, true, false},
		{"a seat whose read failed is not proven to run nothing", deadSeatRead(false), errors.New("beads down"), true, false},
		{"an unmeasured seat is not proven to run nothing", poolSeatState{}, nil, true, false},
		{"a measured free seat carries no mark", deadSeatRead(true), nil, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town, pool := deadHookedWalkTestTown(t, "ember")
			disposition := func(string, string) (poolSeatState, error) { return c.state, c.err }

			got, _, _ := poolDeadHookedSessions(town, pool, disposition, nil, now)
			if c.counted {
				if len(got) != 1 || got[0].runsNothing != c.want {
					t.Fatalf("dead-hooked seats = %+v, want one seat with runsNothing %v", got, c.want)
				}
				return
			}
			if len(got) != 0 {
				t.Fatalf("dead-hooked seats = %+v, want none", got)
			}
		})
	}
}

// TestPoolDeadHookedSeatWhoseReadFailedIsClassUnread pins that a seat whose
// state read failed, or whose state was never measured, is counted with the
// class unread. A failed read is returned beside the seat, so the count stays
// fail-closed and the overseer can tell it from a measured class.
func TestPoolDeadHookedSeatWhoseReadFailedIsClassUnread(t *testing.T) {
	t.Parallel()
	now := time.Unix(1760000000, 0)
	cases := []struct {
		name        string
		disposition polecatDispositionFunc
		wantErr     bool
	}{
		{
			name:        "a state read that fails",
			disposition: func(string, string) (poolSeatState, error) { return poolSeatState{}, errors.New("state unavailable") },
			wantErr:     true,
		},
		{
			// The disposition names a reuse status, but DeadRead is false: the
			// read never measured the seat, so the class is unread, not idle-submitted.
			name: "an unmeasured read",
			disposition: func(string, string) (poolSeatState, error) {
				d := polecat.WorkstateDisposition{ReuseStatus: "idle-submitted", CountsTowardCapacity: true}
				return poolSeatState{Disposition: d, DeadDisposition: d}, nil
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town, pool := deadHookedWalkTestTown(t, "ember")
			got, _, err := poolDeadHookedSessions(town, pool, c.disposition, nil, now)
			if (err != nil) != c.wantErr {
				t.Fatalf("poolDeadHookedSessions error = %v, want error %v", err, c.wantErr)
			}
			if len(got) != 1 || got[0].deadClass != "unread" {
				t.Fatalf("dead-hooked seats = %+v, want one seat of class unread", got)
			}
		})
	}
}

// TestPoolDeadHookedSeatClassIsWorkingForAWorkingVerdict pins that a seat whose
// disposition reads WORKING is class working even when the disposition still
// carries a finished bead's ReuseStatus. A seat re-slung under a finished seat's
// name is working on its new bead, not the old bead's idle-submitted.
func TestPoolDeadHookedSeatClassIsWorkingForAWorkingVerdict(t *testing.T) {
	t.Parallel()
	now := time.Unix(1760000000, 0)
	town, pool := deadHookedWalkTestTown(t, "ember")
	working := polecat.WorkstateDisposition{
		Verdict:              polecat.WorkstateVerdictWorking,
		ReuseStatus:          "idle-submitted",
		CountsTowardCapacity: true,
	}
	state := poolSeatState{Disposition: working, DeadDisposition: working, DeadRead: true, HookedBead: "gt-new"}
	disposition := func(string, string) (poolSeatState, error) { return state, nil }

	got, _, err := poolDeadHookedSessions(town, pool, disposition, nil, now)
	if err != nil {
		t.Fatalf("poolDeadHookedSessions: %v", err)
	}
	if len(got) != 1 || got[0].deadClass != "working" {
		t.Fatalf("dead-hooked seats = %+v, want one seat of class working", got)
	}
}

// TestPoolDeadHookedProbesEachDeadSeatOnce is the cost bound gt-v5n2be owes
// after reversing gt-gg9hv.73's probe cut (decision A): every sessionless
// directory is probed, and each exactly once per pass, while a directory a live
// session already holds is not probed at all. A walk that probed twice, or that
// probed a live seat, makes one of the counts below larger.
func TestPoolDeadHookedProbesEachDeadSeatOnce(t *testing.T) {
	t.Parallel()
	const deadDirs = 20
	names := make([]string, 0, deadDirs+1)
	for i := 0; i < deadDirs; i++ {
		names = append(names, fmt.Sprintf("p%02d", i))
	}
	town, pool := deadHookedWalkTestTown(t, append(names, "live1")...)
	live := []poolSession{{name: "gt-live1", agent: "deepseek-flash", rig: "gastown", polecat: "live1"}}

	probes := map[string]int{}
	disposition := func(_ string, polecatName string) (poolSeatState, error) {
		probes[polecatName]++
		return deadSeatRead(false), nil
	}
	got, probed, err := poolDeadHookedSessions(town, pool, disposition, live, time.Unix(1760000000, 0))
	if err != nil {
		t.Fatalf("poolDeadHookedSessions: %v", err)
	}
	if probed != deadDirs || len(got) != deadDirs {
		t.Fatalf("probed %d seats, counted %d, want %d of each", probed, len(got), deadDirs)
	}
	for _, name := range names {
		if probes[name] != 1 {
			t.Fatalf("seat %s was probed %d times in one pass, want once", name, probes[name])
		}
	}
	if probes["live1"] != 0 {
		t.Fatalf("the live seat was probed %d times, want none", probes["live1"])
	}
}

// TestPoolHookRetireWalkCounts is the walk after the separate hook read was
// retired (gt-j8elkb): every sessionless seat is read once through its
// disposition, and that disposition alone decides whether the seat counts. An
// unhooked seat whose measured read does not count toward capacity is not a
// seat; a held seat whose read counts is. The walk takes no hook seam at all,
// so its disposition is the only answer it can consult; the test pins that it
// reads that answer exactly once per sessionless seat.
func TestPoolHookRetireWalkCounts(t *testing.T) {
	t.Parallel()
	heldCounting := deadSeatRead(false)
	heldCounting.HookHeld = true
	cases := []struct {
		name  string
		state poolSeatState
		want  int
	}{
		{"an unhooked sessionless seat is not counted", deadSeatRead(true), 0},
		{"a held seat whose disposition counts is counted", heldCounting, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town, pool := deadHookedWalkTestTown(t, "ember")
			reads := 0
			disposition := func(string, string) (poolSeatState, error) {
				reads++
				return c.state, nil
			}

			got, probed, err := poolDeadHookedSessions(town, pool, disposition, nil, time.Unix(1760000000, 0))
			if err != nil {
				t.Fatalf("poolDeadHookedSessions: %v", err)
			}
			if len(got) != c.want {
				t.Fatalf("sessionless seats = %+v, want %d", got, c.want)
			}
			if reads != 1 {
				t.Fatalf("the walk read the disposition %d times, want exactly once", reads)
			}
			if probed != 1 {
				t.Fatalf("the walk probed %d seats, want 1", probed)
			}
		})
	}
}

// TestPoolHookRetireWalkFailed is the fail-closed half of the retired hook read
// (gt-j8elkb): a disposition that fails keeps its seat counted as unread with
// the error returned beside the seats, and a nil disposition is a seam not
// wired, named by the error rather than walked to an empty result.
func TestPoolHookRetireWalkFailed(t *testing.T) {
	t.Parallel()
	now := time.Unix(1760000000, 0)

	t.Run("a failed disposition read keeps the seat counted and returns the error", func(t *testing.T) {
		t.Parallel()
		town, pool := deadHookedWalkTestTown(t, "ember")
		disposition := func(string, string) (poolSeatState, error) {
			return poolSeatState{}, errors.New("state unavailable")
		}
		got, probed, err := poolDeadHookedSessions(town, pool, disposition, nil, now)
		if err == nil || !strings.Contains(err.Error(), "state unavailable") {
			t.Fatalf("a failed disposition = %v, want the read's error beside the seats", err)
		}
		if len(got) != 1 || got[0].polecat != "ember" || !got[0].deadHooked || got[0].deadClass != "unread" {
			t.Fatalf("a failed disposition counted %+v, want the seat counted as dead-hooked and unread", got)
		}
		if probed != 0 {
			t.Fatalf("a failed disposition counted %d probes, want none", probed)
		}
	})

	t.Run("a nil disposition is an error naming the seat disposition", func(t *testing.T) {
		t.Parallel()
		town, pool := deadHookedWalkTestTown(t, "ember")
		if _, _, err := poolDeadHookedSessions(town, pool, nil, nil, now); err == nil ||
			!strings.Contains(err.Error(), "needs a seat disposition") {
			t.Fatalf("a nil disposition = %v, want the seat disposition error", err)
		}
	})
}

// TestPoolDeadHookedLeavesOtherCallersAlone pins that the split stays inside
// the dead-hooked walk (gt-gg9hv.73): the live-session occupancy read through
// polecatSeatOccupied and the `gt polecat list` inventory still measure the
// worktree, because for them CountsTowardCapacity decides whatever the hook
// says.
func TestPoolDeadHookedLeavesOtherCallersAlone(t *testing.T) {
	t.Parallel()
	// A live seat's occupancy is the full seat state, hook or no hook.
	reads := 0
	disposition := func(string, string) (poolSeatState, error) {
		reads++
		return poolSeatState{Disposition: polecat.WorkstateDisposition{CountsTowardCapacity: true}, HookHeld: false}, nil
	}
	if !polecatSeatOccupied(disposition, "gastown", "ember") {
		t.Fatal("an occupied seat read as free")
	}
	if reads != 1 {
		t.Fatalf("polecatSeatOccupied read the seat state %d times, want once", reads)
	}

	// The list path measures the worktree through its own probe.
	probes := 0
	env := polecatInventoryEnv{
		WorktreePath: filepath.Join(t.TempDir(), "gastown", "polecats", "ember"),
		probe: func(string, bool) polecat.LiveGitState {
			probes++
			return polecat.LiveGitState{}
		},
	}
	buildPolecatInventoryItem("gastown", "ember", &beads.AgentFields{AgentState: "idle"}, nil, polecatSessionSet{}, env)
	if probes != 1 {
		t.Fatalf("the polecat list path probed the worktree %d times, want once", probes)
	}
}

// agentBeadFailsStore is a store whose bead reads all fail, so the batch's own
// read answers nothing and its seat read falls through to the live lookup the
// failure is measured on.
type agentBeadFailsStore struct {
	*beadsfake.Fake
	err error
}

func (s agentBeadFailsStore) List(beads.ListOptions) ([]*beads.Issue, error) { return nil, s.err }
func (s agentBeadFailsStore) ShowMultiple([]string) (map[string]*beads.Issue, error) {
	return nil, s.err
}
func (s agentBeadFailsStore) Show(string) (*beads.Issue, error) { return nil, s.err }

// TestPoolDeadHookedReadFailuresAreReturned is the fail-closed half of the
// split (gt-gg9hv.73): each read the seat picture can fail on returns its
// error rather than a smaller count. An unreadable read is an unknown count,
// not an empty one.
func TestPoolDeadHookedReadFailuresAreReturned(t *testing.T) {
	t.Parallel()
	now := time.Unix(1760000000, 0)
	heldDisposition := func(string, string) (poolSeatState, error) {
		return poolSeatState{Disposition: polecat.WorkstateDisposition{CountsTowardCapacity: true}, HookHeld: true}, nil
	}

	t.Run("the rig registry cannot be read", func(t *testing.T) {
		t.Parallel()
		town, pool := deadHookedWalkTestTown(t, "ember")
		if err := os.WriteFile(filepath.Join(town, "mayor", "rigs.json"), []byte("{"), 0o644); err != nil {
			t.Fatalf("write rigs.json: %v", err)
		}
		_, _, err := poolDeadHookedSessions(town, pool, heldDisposition, nil, now)
		if err == nil || !strings.Contains(err.Error(), "rig registry") {
			t.Fatalf("an unreadable rig registry = %v, want the load failure", err)
		}
	})

	t.Run("a rig's polecats cannot be listed", func(t *testing.T) {
		t.Parallel()
		town, pool := deadHookedWalkTestTown(t, "ember")
		polecats := filepath.Join(town, "gastown", "polecats")
		if err := os.RemoveAll(polecats); err != nil {
			t.Fatalf("clear %s: %v", polecats, err)
		}
		if err := os.WriteFile(polecats, []byte("not a directory"), 0o644); err != nil {
			t.Fatalf("write %s: %v", polecats, err)
		}
		_, _, err := poolDeadHookedSessions(town, pool, heldDisposition, nil, now)
		if err == nil || !strings.Contains(err.Error(), "listing polecats in gastown") {
			t.Fatalf("an unlistable rig = %v, want the listing failure", err)
		}
	})

	t.Run("the claim set cannot be read", func(t *testing.T) {
		t.Parallel()
		town, pool := deadHookedWalkTestTown(t, "ember")
		claims := poolSeatClaimDir(town)
		if err := os.MkdirAll(filepath.Dir(claims), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(claims, []byte("not a directory"), 0o644); err != nil {
			t.Fatalf("write %s: %v", claims, err)
		}
		if _, _, err := poolSeatSessionsProbedWith(&fakeLister{}, town, heldDisposition, nil, pool); err == nil {
			t.Fatal("an unreadable claim set counted as no claims")
		}
	})

	t.Run("the town's hold read cannot read the seat record", func(t *testing.T) {
		t.Parallel()
		reads := poolSeatReads{seatFields: func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
			return nil, errors.New("bd show: boom")
		}}
		if held, err := poolPolecatHookHeldWith(t.TempDir(), "gastown", "ember", reads); err == nil {
			t.Fatalf("a failing seat-record read answered held=%v", held)
		}
	})

	t.Run("a state read that fails on a held seat keeps the seat counted and returns the error", func(t *testing.T) {
		t.Parallel()
		town, pool := deadHookedWalkTestTown(t, "ember")
		disposition := func(string, string) (poolSeatState, error) {
			return poolSeatState{}, errors.New("worktree unreadable")
		}
		got, probed, err := poolDeadHookedSessions(town, pool, disposition, nil, now)
		if err == nil || !strings.Contains(err.Error(), "worktree unreadable") {
			t.Fatalf("an unreadable state = %v, want the read's error", err)
		}
		if len(got) != 1 || got[0].polecat != "ember" || !got[0].deadHooked {
			t.Fatalf("an unreadable state counted %+v, want the held seat counted as dead-hooked", got)
		}
		if probed != 0 {
			t.Fatalf("an unreadable state counted %d probes, want none", probed)
		}
	})
}

// TestRosterLogsTheProbedWorktreeCount is gt-gg9hv.73's observable effect: the
// tick's roster read counts the worktrees its dead-hooked walk probed, and the
// report logs that count. Since gt-v5n2be reversed the probe cut (the pool
// counts what the list counts, decision A), that is every sessionless polecat
// directory, hooked or not.
func TestRosterLogsTheProbedWorktreeCount(t *testing.T) {
	t.Parallel()
	now := time.Unix(1760000000, 0)
	cases := []struct {
		name       string
		held       func(string) bool
		wantProbed int
	}{
		{"a roster of polecats with no held hook", func(string) bool { return false }, 2},
		{"a roster with one held hook", func(name string) bool { return name == "cobalt" }, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town, pool := deadHookedWalkTestTown(t, "amber", "cobalt")
			disposition := func(_ string, polecatName string) (poolSeatState, error) {
				return poolSeatState{Disposition: polecat.WorkstateDisposition{CountsTowardCapacity: true}, HookHeld: c.held(polecatName)}, nil
			}
			snap, err := poolSeatSnapshotWith(&fakeLister{}, town, disposition, nil, pool, func() time.Time { return now })
			if err != nil {
				t.Fatalf("poolSeatSnapshotWith: %v", err)
			}
			ts := config.NewTownSettings()
			ts.PolecatPool = pool
			roster, err := specRosterOf(snap, ts, func() ([]poolSession, error) { return snap.sessions, nil })
			if err != nil {
				t.Fatalf("specRosterOf: %v", err)
			}
			if roster.ProbedWorktrees != c.wantProbed {
				t.Fatalf("the roster probed %d worktrees, want %d", roster.ProbedWorktrees, c.wantProbed)
			}
			probed := roster.ProbedWorktrees
			report := specDispatchReport{Template: "spec.md", Roster: "deepseek-flash 0/3", ProbedWorktrees: &probed}
			var out bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&out)
			printSpecDispatchReport(cmd, report)
			want := fmt.Sprintf("roster probed %d worktrees", c.wantProbed)
			if !strings.Contains(out.String(), want) {
				t.Fatalf("the tick's output does not log %q:\n%s", want, out.String())
			}
			// The daemon reads the count from the tick's JSON, so it has to be
			// there whether it is zero or not.
			wire, err := json.Marshal(report)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if !strings.Contains(string(wire), fmt.Sprintf(`"probed_worktrees":%d`, c.wantProbed)) {
				t.Fatalf("the tick's report does not carry the count: %s", wire)
			}
		})
	}

	// A tick that read no roster reports no count: an unread roster is not a
	// roster that probed nothing.
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	printSpecDispatchReport(cmd, specDispatchReport{Template: "spec.md", Roster: "unreadable"})
	if strings.Contains(out.String(), "roster probed") {
		t.Fatalf("a tick with no roster logged a probe count:\n%s", out.String())
	}
}

// TestPoolSandboxlessCount pins the switch-on: a submitted sandbox seat holds
// no pool slot, whether or not its sandbox record exists, because the cap
// bounds running agents (gt-z276ne, gt-nmqgwt). It reads through the production
// count, so the filter has to be wired into that count, not merely exist beside
// it.
func TestPoolSandboxlessCount(t *testing.T) {
	t.Parallel()
	const settings = `{"type":"town-settings","version":1,"sandboxes":{"p":{"image":"i","policy":"p"}},"polecat_pool":{"seats":{"sandbox":{"cap":1,"backend":"openshell","sandbox":"p"},"host":{"cap":1}}}}`
	now := time.Date(2026, time.November, 27, 17, 30, 0, 0, time.UTC)
	cases := []struct {
		name   string
		record bool
		want   string
	}{
		{"submitted sandbox seat with no record is not counted", false, ""},
		{"submitted sandbox seat with a record is not counted", true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town, _ := writeProfileTown(t, settings)
			writeLandingSeatOnAgent(t, town, "gastown", "p", "gt-p", "sandbox")
			if c.record {
				if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: "ga-p", Rig: "gastown", Polecat: "p"}); err != nil {
					t.Fatalf("WriteSandboxRecord: %v", err)
				}
			}
			got, _, err := poolOccupiedSessionsProbed(&fakeLister{}, town, freeDeadSeats, submittedWork("gt-p"),
				seatPool("sandbox", 3), func() time.Time { return now }, func(string, string, string) bool { return false })
			if err != nil {
				t.Fatalf("poolOccupiedSessionsProbed: %v", err)
			}
			var names []string
			for _, s := range got {
				names = append(names, s.name)
			}
			if joined := strings.Join(names, ","); joined != c.want {
				t.Fatalf("occupied seats = %q, want %q", joined, c.want)
			}
		})
	}
}

// TestPoolSandboxlessKeeps pins which seats the production count keeps
// (gt-yoyiio): a finished dead sandbox seat that runs nothing with no record is
// dropped; held work, a failed state read and a dead seat that did not submit
// count even when the registry record cannot be read. A seat that did submit is
// dropped without reading its record (gt-nmqgwt).
func TestPoolSandboxlessKeeps(t *testing.T) {
	t.Parallel()
	const settings = `{"type":"town-settings","version":1,"sandboxes":{"p":{"image":"i","policy":"p"}},"polecat_pool":{"seats":{"sandbox":{"cap":1,"backend":"openshell","sandbox":"p"}}}}`
	now := time.Date(2026, time.November, 27, 17, 30, 0, 0, time.UTC)
	held := deadSeatRead(false)
	held.HookHeld = true
	submitted := func(t *testing.T, town string) { writeLandingSeatOnAgent(t, town, "gastown", "p", "gt-p", "sandbox") }
	corrupt := func(t *testing.T, town string) {
		submitted(t, town)
		writeProfileFile(t, filepath.Join(session.SandboxRegistryDir(town), "zz-corrupt.json"), "{not json")
	}
	cases := []struct {
		name    string
		stage   func(*testing.T, string)
		lister  sessionLister
		state   poolSeatState
		readErr error
		work    poolSeatWorkFunc
		want    string
	}{
		{"a finished dead sandbox seat with nothing held and no record is not counted",
			submitted, &fakeLister{}, deadSeatRead(false), nil, nil, ""},
		{"a crashed sandbox seat with held work and no record is counted",
			submitted, &fakeLister{}, held, nil, nil, "dead/gastown/p"},
		{"a seat whose state read fails is counted",
			submitted, &fakeLister{sessions: map[string]map[string]string{"gt-p": {"GT_ROLE": "gastown/polecats/p"}}},
			poolSeatState{}, errors.New("state unavailable"), nil, "gt-p"},
		{"a dead sandbox seat of another class that runs nothing is counted when the registry holds a corrupt record and none that names it",
			corrupt, &fakeLister{}, deadSeatRead(false), nil, nil, "dead/gastown/p"},
		{"a submitted sandbox seat is not counted when the registry holds a corrupt record and none that names it",
			corrupt, &fakeLister{}, deadSeatRead(true), nil, submittedWork("gt-p"), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town, _ := writeProfileTown(t, settings)
			c.stage(t, town)
			disposition := func(string, string) (poolSeatState, error) { return c.state, c.readErr }
			got, _, err := poolOccupiedSessionsProbed(c.lister, town, disposition, c.work, seatPool("sandbox", 3),
				func() time.Time { return now }, func(string, string, string) bool { return false })
			if err != nil {
				t.Fatalf("poolOccupiedSessionsProbed: %v", err)
			}
			var names []string
			for _, s := range got {
				names = append(names, s.name)
			}
			if joined := strings.Join(names, ","); joined != c.want {
				t.Fatalf("occupied seats = %q, want %q", joined, c.want)
			}
		})
	}
}
