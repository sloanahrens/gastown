package daemon

import (
	"bytes"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// pushTick runs one guard tick a minute after the last, without the seat list
// (a stopped seat is no longer listed; the pending stop resumes from its state).
func pushTick(d *Daemon, f *overrunFake) {
	f.seats, f.calls = nil, nil
	f.now = f.now.Add(time.Minute)
	d.runOverrunGuard(f.seams())
}

// Failures short of the cap that end in a good push hand the bead back with no
// note and release the seat as before (gt-bcgyj).
func TestStop_PushThatRecoversBeforeTheCapDoesNotGiveUp(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.failOn = map[string]error{"push": errors.New("remote unreachable")}
	d.runOverrunGuard(f.seams())
	for i := 2; i < overrunPushMaxAttempts; i++ {
		pushTick(d, f)
	}
	if st, _ := readOverrunState(d.config.TownRoot, "gt-aaa11"); st.PushFailures != overrunPushMaxAttempts-1 || st.PushGaveUp {
		t.Fatalf("state %+v, want %d failures and no give-up", st, overrunPushMaxAttempts-1)
	}

	f.failOn = nil
	pushTick(d, f)

	if len(f.handBackNotes) != 1 || f.handBackNotes[0] != "" {
		t.Errorf("notes = %q, want one empty note", f.handBackNotes)
	}
	want := []string{"recheck gastown/capable", "push gastown/capable", "hand-back gastown/capable", "recheck gastown/capable", "record-cleanup gastown/capable", "retire gastown/capable"}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls = %q, want %q (seat released)", f.calls, want)
	}
	if st, _ := readOverrunState(d.config.TownRoot, "gt-aaa11"); st.PushedAt.IsZero() || st.PushGaveUp || st.StoppedAt.IsZero() {
		t.Errorf("state %+v, want pushed, not gave up, stopped", st)
	}
}

// A push refused on every tick is bounded: after overrunPushMaxAttempts the
// bead is handed back with a note naming the worktree and the cause, the pause
// stays down and the agent bead is left alone, and the stop does not run again.
func TestStop_PersistentlyFailedPushIsGivenUpOnAndHandedBack(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.failOn = map[string]error{"push": errors.New("remote: permission\ndenied")}

	d.runOverrunGuard(f.seams())
	for i := 2; i < overrunPushMaxAttempts; i++ {
		pushTick(d, f)
		if len(f.handedBack) != 0 {
			t.Fatalf("tick %d: handed back before the cap: %q", i, f.handedBack)
		}
	}
	pushTick(d, f)

	want := []string{"recheck gastown/capable", "push gastown/capable", "hand-back gastown/capable"}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls at the cap = %q, want %q (no reset, no retire: the seat stays parked)", f.calls, want)
	}
	if len(f.handedBack) != 1 || len(f.handBackNotes) != 1 {
		t.Fatalf("hand-backs = %q notes = %q, want one each", f.handedBack, f.handBackNotes)
	}
	worktree := filepath.Join(d.config.TownRoot, "gastown", "polecats", "capable")
	for _, w := range []string{
		"exists only in the seat's worktree (" + worktree + ")",
		"could not be pushed to origin (remote: permission denied)",
		"gastown/capable stays paused", "gt agent resume",
	} {
		if !strings.Contains(f.handBackNotes[0], w) {
			t.Errorf("hand-back note %q lacks %q", f.handBackNotes[0], w)
		}
	}
	if !strings.Contains(buf.String(), "giving up on the push of branch polecat/capable/gt-aaa11+x1 after 5 attempt(s)") {
		t.Errorf("log lacks the give-up line:\n%s", buf.String())
	}
	st, _ := readOverrunState(d.config.TownRoot, "gt-aaa11")
	if st.StoppedAt.IsZero() || !st.PushedAt.IsZero() || !st.PushGaveUp || st.PushFailures != overrunPushMaxAttempts {
		t.Errorf("state %+v, want stopped, not pushed, gave up after %d failures", st, overrunPushMaxAttempts)
	}

	pushTick(d, f)
	if len(f.calls) != 0 || len(f.handedBack) != 1 {
		t.Errorf("a finished stop ran again: calls %q hand-backs %q", f.calls, f.handedBack)
	}
}

// A rejection no retry can change, an origin that holds other history for the
// branch, gives up on the first tick and reports the origin sha.
func TestStop_NonFastForwardPushGivesUpAtOnceWithTheOriginSha(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.failOn = map[string]error{"push": &overrunPushDivergedError{
		Branch: stopSeat.Branch, OriginSHA: "9f8e7d6", Err: errors.New("rejected (non-fast-forward)"),
	}}

	d.runOverrunGuard(f.seams())

	want := []string{"pause gastown/capable", "stop gastown/capable", "checkpoint gastown/capable", "push gastown/capable", "hand-back gastown/capable"}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls = %q, want %q (one push, then the hand-back, seat left paused)", f.calls, want)
	}
	if len(f.handBackNotes) != 1 || !strings.Contains(f.handBackNotes[0], "origin holds a different history for this branch (origin sha 9f8e7d6)") {
		t.Errorf("notes = %q, want the different-history note with the origin sha", f.handBackNotes)
	}
	st, _ := readOverrunState(d.config.TownRoot, "gt-aaa11")
	if st.StoppedAt.IsZero() || !st.PushGaveUp || st.PushFailures != 1 {
		t.Errorf("state %+v, want stopped and gave up after one failure", st)
	}
}

// Both caps can trip in one stop: the comment carries both notes.
func TestStop_GivenUpCheckpointAndPushBothAreNoted(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	f := newOverrunFake(22*time.Minute, stopSeat)
	f.failOn = map[string]error{"checkpoint": errors.New("refused"), "push": errors.New("no route")}
	d.runOverrunGuard(f.seams())
	for i := 1; i < overrunCheckpointMaxAttempts+overrunPushMaxAttempts; i++ {
		pushTick(d, f)
	}

	if len(f.handBackNotes) != 1 {
		t.Fatalf("notes = %q, want one hand-back", f.handBackNotes)
	}
	for _, w := range []string{"could not be checkpointed", "exists only in the seat's worktree"} {
		if !strings.Contains(f.handBackNotes[0], w) {
			t.Errorf("note %q lacks %q", f.handBackNotes[0], w)
		}
	}
	if len(f.agentBeadsReset) != 0 {
		t.Errorf("agent bead reset %q although the seat stays parked", f.agentBeadsReset)
	}
}

// The push comes after the checkpoint and before the hand-back, and a push that
// fails stops the stop there: the bead is not handed back (its comment would
// name a branch that exists only in the worktree), and every later tick retries
// the push alone.
func TestStop_FailedPushHoldsTheHandBackAndIsRetried(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.failOn = map[string]error{"push": errors.New("remote unreachable")}

	d.runOverrunGuard(f.seams())

	want := []string{"pause gastown/capable", "stop gastown/capable", "checkpoint gastown/capable", "push gastown/capable"}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls = %q, want %q (nothing after the failed push)", f.calls, want)
	}
	if len(f.handedBack) != 0 || len(f.agentBeadsReset) != 0 {
		t.Errorf("hand-back %q / agent bead reset %q happened past a failed push", f.handedBack, f.agentBeadsReset)
	}
	if !strings.Contains(buf.String(), "push of branch polecat/capable/gt-aaa11+x1 failed, retrying next tick: remote unreachable") {
		t.Errorf("log lacks the push failure:\n%s", buf.String())
	}
	st, _ := readOverrunState(d.config.TownRoot, "gt-aaa11")
	if !st.StoppedAt.IsZero() || !st.PushedAt.IsZero() || st.CheckpointedAt.IsZero() {
		t.Errorf("state %+v, want checkpointed, not pushed, not stopped", st)
	}

	// Still failing on the next tick: the checkpoint is not repeated.
	f.seats, f.calls = nil, nil
	f.now = f.now.Add(time.Minute)
	d.runOverrunGuard(f.seams())
	want = []string{"recheck gastown/capable", "push gastown/capable"}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("retry calls = %q, want %q", f.calls, want)
	}

	// The push goes through: the hand-back follows it, the seat is released,
	// and the pushed branch is the one the comment names.
	f.calls, f.failOn = nil, nil
	f.now = f.now.Add(time.Minute)
	d.runOverrunGuard(f.seams())
	want = []string{"recheck gastown/capable", "push gastown/capable", "hand-back gastown/capable", "recheck gastown/capable", "record-cleanup gastown/capable", "retire gastown/capable"}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls after the push recovered = %q, want %q", f.calls, want)
	}
	if len(f.pushed) != 1 || f.pushed[0] != "gt-aaa11 polecat/capable/gt-aaa11+x1" {
		t.Errorf("pushed %q, want the kept branch", f.pushed)
	}
	if len(f.handedBack) != 1 || !strings.HasPrefix(f.handedBack[0], "gt-aaa11 polecat/capable/gt-aaa11+x1 ") {
		t.Errorf("hand-back %q, want one naming the pushed branch", f.handedBack)
	}
}

// A stop that gave up on the checkpoint still pushes what the branch holds
// before its hand-back, and stays paused with the agent bead untouched.
func TestStop_GivenUpCheckpointStillPushesAndLeavesTheAgentBead(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	f := newOverrunFake(22*time.Minute, stopSeat)
	f.failOn = map[string]error{"checkpoint": errors.New("refused")}
	for i := 0; i < overrunCheckpointMaxAttempts; i++ {
		d.runOverrunGuard(f.seams())
		f.seats = nil
		f.now = f.now.Add(time.Minute)
	}

	if len(f.pushed) != 1 || len(f.handedBack) != 1 {
		t.Fatalf("pushed %q, handed back %q, want one each", f.pushed, f.handedBack)
	}
	if len(f.agentBeadsReset) != 0 {
		t.Errorf("agent bead reset %q although the seat stays parked", f.agentBeadsReset)
	}
}

const nuxAgentBead = "gt-gastown-polecat-nux"

// agentBeadFake is a store holding nux's agent bead, hooked to hook, as the
// "key: value" description lines the reset reads and writes.
func agentBeadFake(t *testing.T, hook string) *beadsfake.Fake {
	t.Helper()
	if hook == "" {
		hook = "null"
	}
	c := beadsfake.New()
	if _, err := c.Create(beads.CreateOptions{
		ID: nuxAgentBead, Title: nuxAgentBead, Labels: []string{"gt:agent"}, Priority: -1,
		Description: nuxAgentBead + "\n\nrole_type: polecat\nrig: gastown\nagent_state: working\n" +
			"hook_bead: " + hook + "\ncleanup_status: has_unpushed\n" +
			"branch: polecat/nux/gt-0pt32+x1\n",
	}); err != nil {
		t.Fatal(err)
	}
	return c
}

// nuxAgentFields is nux's agent bead description as its field lines; an empty
// value is written "null".
func nuxAgentFields(t *testing.T, c beads.Client) map[string]string {
	t.Helper()
	issue, err := c.Show(nuxAgentBead)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{}
	for _, line := range strings.Split(issue.Description, "\n") {
		if k, v, ok := strings.Cut(line, ": "); ok {
			fields[k] = v
		}
	}
	return fields
}

// The release step resets the stopped seat's agent bead like a nuke: the hook
// is cleared and the state reads nuked, so the roster stops counting the seat.
func TestResetOverrunAgentBead_ClearsTheHandedBackHook(t *testing.T) {
	t.Parallel()
	c := agentBeadFake(t, "gt-0pt32")

	if err := resetOverrunAgentBead(c, nuxAgentBead, "gt-0pt32"); err != nil {
		t.Fatal(err)
	}

	got := nuxAgentFields(t, c)
	if got["hook_bead"] != "null" || got["branch"] != "" || got["cleanup_status"] != "null" || got["agent_state"] != string(beads.AgentStateNuked) {
		t.Errorf("agent bead after the reset = %v, want hook, branch and cleanup cleared and state nuked", got)
	}
	if got["role_type"] != "polecat" || got["rig"] != "gastown" {
		t.Errorf("reset lost the identity fields: %v", got)
	}
}

// A re-sling to the same polecat name that has already hooked another bead is
// not clobbered, and a missing agent bead or one already reset is not an error.
func TestResetOverrunAgentBead_LeavesAReSlungSeatAlone(t *testing.T) {
	t.Parallel()

	c := agentBeadFake(t, "gt-newer")
	if err := resetOverrunAgentBead(c, nuxAgentBead, "gt-0pt32"); err != nil {
		t.Fatal(err)
	}
	if got := nuxAgentFields(t, c); got["hook_bead"] != "gt-newer" || got["agent_state"] != "working" {
		t.Errorf("re-slung agent bead = %v, want hook gt-newer and state working untouched", got)
	}

	// Already reset by an earlier tick: nothing left to clear, nothing rewritten.
	unhooked := agentBeadFake(t, "")
	if err := resetOverrunAgentBead(unhooked, nuxAgentBead, "gt-0pt32"); err != nil {
		t.Fatal(err)
	}
	if got := nuxAgentFields(t, unhooked); got["agent_state"] != "working" {
		t.Errorf("agent bead with no hook was rewritten: %v", got)
	}

	if err := resetOverrunAgentBead(beadsfake.New(), nuxAgentBead, "gt-0pt32"); err != nil {
		t.Errorf("missing agent bead: %v, want nil", err)
	}
}

// A read that fails is an error, not a seat to leave alone: the reset reports
// it and the hook stays for the next tick to retry.
func TestResetOverrunAgentBead_ReturnsAFailedRead(t *testing.T) {
	t.Parallel()
	c := agentBeadFake(t, "gt-0pt32")
	boom := errors.New("show timed out")
	c.FailWith("show", boom)

	if err := resetOverrunAgentBead(c, nuxAgentBead, "gt-0pt32"); !errors.Is(err, boom) {
		t.Fatalf("reset over a failed read = %v, want the read error", err)
	}

	c.FailWith("show", nil)
	if got := nuxAgentFields(t, c); got["hook_bead"] != "gt-0pt32" {
		t.Errorf("agent bead after a failed read = %v, want hook gt-0pt32 kept", got)
	}
}

// A seat with no bead names no hook to match, so the reset never clears one.
func TestResetOverrunAgentBead_LeavesASeatWithNoBeadAlone(t *testing.T) {
	t.Parallel()
	c := agentBeadFake(t, "")

	if err := resetOverrunAgentBead(c, nuxAgentBead, ""); err != nil {
		t.Fatal(err)
	}
	if got := nuxAgentFields(t, c); got["agent_state"] != "working" {
		t.Errorf("agent bead with an empty bead was rewritten: %v", got)
	}
}

// The cleanup status the reset cleared is recorded from the worktree the
// release keeps: clean once the checkpoint committed and the push put the
// branch on origin, and the worktree's own state when it holds more.
func TestOverrunCleanupStatus_ReadsTheWorktree(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	workDir, f := checkpointSeat(t, d, map[string]string{"a.go": "package a\n"})
	g := d.gitAt(workDir)

	if got := overrunCleanupStatus(g); got != string(polecat.CleanupClean) {
		t.Errorf("clean worktree = %q, want clean", got)
	}
	writeWorkFiles(t, workDir, map[string]string{"a.go": "package a\n// work\n"})
	if got := overrunCleanupStatus(g); got != string(polecat.CleanupUncommitted) {
		t.Errorf("worktree with uncommitted work = %q, want has_uncommitted", got)
	}
	f.Stash(t, workDir, "wip")
	if got := overrunCleanupStatus(g); got != string(polecat.CleanupStash) {
		t.Errorf("worktree with a stash = %q, want has_stash", got)
	}
	// A worktree the probe cannot read is unknown, never clean: the nuke
	// preflight reads unknown and a missing status the same way.
	if got := overrunCleanupStatus(d.gitAt(t.TempDir())); got != string(polecat.CleanupUnknown) {
		t.Errorf("unreadable worktree = %q, want unknown", got)
	}
}

// The status the release records lands only on the seat's intent record: the
// guard asks the worktree for it and writes no agent bead (gt-ahdwas).
func TestAgentBeadRetireOverrunCleanupIntentOnly(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	d.clock = newFixedClock()
	town := d.config.TownRoot
	seat := intent.Seat{Rig: stopSeat.Rig, Role: constants.RolePolecat, Name: stopSeat.Polecat}
	// The park the stop writes in its first step, and the record this write
	// updates.
	if err := agentpause.Pause(town, seat.Rig, seat.Role, seat.Name, overrunPauseReason, overrunActor, ""); err != nil {
		t.Fatal(err)
	}
	checkpointSeat(t, d, map[string]string{"a.go": "package a\n"})

	if err := d.overrunRecordCleanupStatus(stopSeat); err != nil {
		t.Fatalf("overrunRecordCleanupStatus: %v", err)
	}

	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the intent record: %v", err)
	}
	if rec.CleanupStatus != string(polecat.CleanupClean) {
		t.Errorf("intent record cleanup status = %q, want %q", rec.CleanupStatus, polecat.CleanupClean)
	}
}

// The cleanup status the release records lands on the seat's intent record,
// where the agent bead's readers move (gt-bnugwz), without lifting the park the
// stop wrote to hold the seat.
func TestAgentBeadRetireCleanupStatusReachesTheIntentRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "nux"}
	// The park the stop writes in its first step, and the record this write
	// updates.
	if err := agentpause.Pause(town, seat.Rig, seat.Role, seat.Name, overrunPauseReason, overrunActor, ""); err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer

	if err := recordOverrunCleanupStatus(town, seat, string(polecat.CleanupUnpushed),
		time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC), log.New(&logBuf, "", 0)); err != nil {
		t.Fatalf("recordOverrunCleanupStatus: %v", err)
	}

	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the intent record: %v", err)
	}
	if rec.CleanupStatus != string(polecat.CleanupUnpushed) {
		t.Errorf("intent record cleanup status = %q, want %q", rec.CleanupStatus, polecat.CleanupUnpushed)
	}
	if !rec.Held() || rec.PausedBy != overrunActor {
		t.Errorf("intent record after recording = %+v, want the stop's park kept", rec)
	}
	if logBuf.Len() != 0 {
		t.Errorf("a recorded status logged:\n%s", logBuf.String())
	}
}

// An intent record that cannot be written is returned for the release step to
// log: the intent record is the only carrier of the cleanup status (gt-ahdwas).
func TestAgentBeadRetireFailedIntentWriteIsReturned(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "nux"}
	// The park the stop writes in its first step: it gives the record this write
	// is meant to update.
	if err := agentpause.Pause(town, seat.Rig, seat.Role, seat.Name, overrunPauseReason, overrunActor, ""); err != nil {
		t.Fatal(err)
	}
	// A regular file where the intent lock directory belongs fails the record
	// write at once, without depending on file modes.
	if err := os.RemoveAll(filepath.Join(town, ".runtime", "locks")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, ".runtime", "locks"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := agentBeadFake(t, "gt-0pt32")
	before := nuxAgentFields(t, c)

	err := recordOverrunCleanupStatus(town, seat, string(polecat.CleanupClean),
		time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC), log.New(io.Discard, "", 0))
	if err == nil {
		t.Fatal("recordOverrunCleanupStatus over a failed intent write = nil, want the error")
	}
	if got := nuxAgentFields(t, c); !reflect.DeepEqual(got, before) {
		t.Errorf("agent bead after a failed recording = %+v, want it untouched at %+v", got, before)
	}
}

// A seat with no intent record is left with none: the stop parks the seat
// before recording, so a missing record is one something else removed — a nuke
// — and a record built from the zero value would put that seat back as running
// (gt-zgl13s).
func TestAgentBeadRetireCleanupStatusCreatesNoRecordForASeatWithNone(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "nux"}
	var logBuf bytes.Buffer

	if err := recordOverrunCleanupStatus(town, seat, string(polecat.CleanupClean),
		time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC), log.New(&logBuf, "", 0)); err != nil {
		t.Fatalf("recordOverrunCleanupStatus: %v", err)
	}

	if _, err := os.Stat(seat.Path(town)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recordOverrunCleanupStatus created an intent record (stat err %v)", err)
	}
	if want := "no intent record"; !strings.Contains(logBuf.String(), want) {
		t.Errorf("log lacks %q:\n%s", want, logBuf.String())
	}
}

// A seat the guard stopped and released is not reported dead: the release
// retires its record to stop in the write that lifts the pause, so a seat with
// no session is never left reading as a running seat whose session died
// (gt-6ixtp).
func TestStop_ReleasedSeatReadsIdleNotDead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 15, 1, 0, 0, 0, time.UTC)
	d, _ := newOverrunDaemon(t, false)
	town := d.config.TownRoot
	// The fixture is a stopped, released seat: the polecat directory the kept
	// branch lives in is still there, the session is gone, and the last
	// liveness sample found the seat dead.
	if err := os.MkdirAll(filepath.Join(town, stopSeat.Rig, "polecats", stopSeat.Polecat), 0o755); err != nil {
		t.Fatal(err)
	}
	seat := intent.Seat{Rig: stopSeat.Rig, Role: constants.RolePolecat, Name: stopSeat.Polecat}
	park := func() {
		t.Helper()
		if err := agentpause.Pause(town, stopSeat.Rig, constants.RolePolecat, stopSeat.Polecat, overrunPauseReason, overrunActor, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := intent.Update(town, seat, func(r *intent.Record) error {
			r.Progress = &intent.Progress{SampledAt: now, DeadSamples: 2}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	health := func() []townhealth.Seat {
		t.Helper()
		got, err := (&healthSources{d: d, evidence: time.Hour, now: now}).Seats()
		if err != nil {
			t.Fatalf("Seats: %v", err)
		}
		return got
	}
	park()

	// Lifting the pause alone — what the release used to do — is the bug: the
	// record stays at run with no session, so the field judges the seat dead.
	if err := agentpause.Resume(town, stopSeat.Rig, constants.RolePolecat, stopSeat.Polecat); err != nil {
		t.Fatal(err)
	}
	if got := health(); len(got) != 1 || got[0].DeadSamples != 2 {
		t.Fatalf("after the pause alone: health = %+v, want the sessionless seat judged dead", got)
	}

	// The release retires it: nothing runs the seat, so the field does not
	// judge it at all, with no operator action.
	park()
	if err := agentpause.Retire(town, stopSeat.Rig, constants.RolePolecat, stopSeat.Polecat, overrunActor); err != nil {
		t.Fatal(err)
	}
	if got := health(); len(got) != 0 {
		t.Errorf("after the release: health = %+v, want the released seat left out of the seat field", got)
	}
}

// pushStubGit stands in for the seat's worktree git: it knows one local branch
// and records the pushes.
type pushStubGit struct {
	daemonGit
	branch, sha string
	pushErr     error
	pushes      []string
	// originRefs is what ls-remote answers; originErr fails it.
	originRefs []git.RemoteRef
	originErr  error
	// commitTime is what CommitTime answers for the branch head; the zero time
	// means the commit time cannot be read.
	commitTime time.Time
	// revs answers Rev for refs beyond the local branch, such as the clone's
	// remote-tracking copies; the refused-push check must not consult them.
	// ancestors lists the "<ancestor> <descendant>" pairs
	// IsAncestor answers true for. cherry maps "<upstream> <head>" to git
	// cherry's output; a pair it does not list, like any other unknown history,
	// is an error, and cherryErr fails every call.
	revs      map[string]string
	ancestors map[string]bool
	cherry    map[string]string
	cherryErr error
	// hasObject is HasObject's answer per sha; a sha it does not list is absent,
	// as a commit the worktree never fetched is. hasObjectErr fails every read,
	// standing in for a repository it cannot ask. fetches records the "remote
	// refspec" of each fetch, and fetchErr fails every one.
	hasObject    map[string]bool
	hasObjectErr error
	fetches      []string
	fetchErr     error
	// ancestorErr fails every IsAncestor call, standing in for a repository
	// that cannot answer the ancestry question.
	ancestorErr error
	// The revert detector's history reads: the stub's trees hold no files and
	// its history no commits, so a rechecked seat branch reports nothing
	// reverted. Each error field fails the read it names.
	mergeBaseErr         error
	treeFileBlobsErr     error
	commitFileChangesErr error
}

func (g *pushStubGit) HasObject(sha string) (bool, error) {
	if g.hasObjectErr != nil {
		return false, g.hasObjectErr
	}
	return g.hasObject[sha], nil
}

func (g *pushStubGit) FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error {
	g.fetches = append(g.fetches, remote+" "+refspec)
	return g.fetchErr
}

func (g *pushStubGit) FetchRefWithoutTracking(remote, ref string, _ time.Duration) error {
	g.fetches = append(g.fetches, remote+" "+ref)
	return g.fetchErr
}

func (g *pushStubGit) ListRemoteRefsWithHashes(remote, prefix string) ([]git.RemoteRef, error) {
	return g.originRefs, g.originErr
}

func (g *pushStubGit) CurrentBranch() (string, error) { return g.branch, nil }

func (g *pushStubGit) CommitTime(rev string) (time.Time, error) {
	if g.commitTime.IsZero() {
		return time.Time{}, errors.New("no commit time for " + rev)
	}
	return g.commitTime, nil
}

func (g *pushStubGit) Rev(ref string) (string, error) {
	if ref == "refs/heads/"+g.branch {
		return g.sha, nil
	}
	if sha, ok := g.revs[ref]; ok {
		return sha, nil
	}
	return "", errors.New("unknown revision " + ref)
}

func (g *pushStubGit) IsAncestor(ancestor, descendant string) (bool, error) {
	if g.ancestorErr != nil {
		return false, g.ancestorErr
	}
	return g.ancestors[ancestor+" "+descendant], nil
}

func (g *pushStubGit) Cherry(upstream, head string) (string, error) {
	if g.cherryErr != nil {
		return "", g.cherryErr
	}
	out, ok := g.cherry[upstream+" "+head]
	if !ok {
		return "", errors.New("no history for " + upstream + " " + head)
	}
	return out, nil
}

func (g *pushStubGit) RemoteDefaultBranch() string { return "main" }

// pushStubMergeBase is the sha MergeBase answers: the history is empty, so the
// value only has to be a stable sha.
const pushStubMergeBase = "stubmergebase"

func (g *pushStubGit) MergeBase(a, b string) (string, error) {
	if g.mergeBaseErr != nil {
		return "", g.mergeBaseErr
	}
	return pushStubMergeBase, nil
}

func (g *pushStubGit) TreeFileBlobs(rev string) (map[string]string, error) {
	if g.treeFileBlobsErr != nil {
		return nil, g.treeFileBlobsErr
	}
	return map[string]string{}, nil
}

func (g *pushStubGit) CommitFileChanges(rev string, limit int) ([]git.CommitFileChange, error) {
	if g.commitFileChangesErr != nil {
		return nil, g.commitFileChangesErr
	}
	return nil, nil
}

// CommitsSinceCut reports no commits in the window, so the revert scan stays at
// its floor. The embedded daemonGit is nil here, so this must not fall through.
func (g *pushStubGit) CommitsSinceCut(target, head, mergeBase string) (int, error) {
	return 0, nil
}

func (g *pushStubGit) CleanDefaultBranchBaseRef(remote, defaultBranch string) string {
	return remote + "/" + defaultBranch
}

func (g *pushStubGit) Push(remote, refspec string, force bool) error {
	g.pushes = append(g.pushes, remote+" "+refspec)
	if force {
		g.pushes = append(g.pushes, "FORCED")
	}
	return g.pushErr
}

// A seat submission rechecked through the stub reaches the revert detector,
// which reads history: over a zero stub it reports nothing reverted and no
// error instead of panicking on the nil daemonGit (gt-kgj101, gt-t1ymbo).
func TestPushStubGitReportsNothingReverted(t *testing.T) {
	t.Parallel()
	report, err := git.DetectRevertedMergesFrom(&pushStubGit{}, "main", "abc123", "tree")
	if err != nil {
		t.Fatalf("DetectRevertedMergesFrom: %v", err)
	}
	if len(report.Reverted) != 0 || len(report.Relocated) != 0 {
		t.Errorf("report = %+v, want nothing reverted or relocated", report)
	}
}

// The production push sends the local branch's commit to the same branch name
// on origin, without force: git push origin <sha>:refs/heads/<branch>.
func TestOverrunPushBranch_PushesTheBranchTipToOrigin(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	worktree := filepath.Join(d.config.TownRoot, "gastown", "polecats", "capable", "gastown")
	if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := &pushStubGit{branch: stopSeat.Branch, sha: "abc123"}
	d.openGitFn = func(dir string) daemonGit {
		if dir != worktree {
			t.Errorf("git opened in %s, want the seat's worktree %s", dir, worktree)
		}
		return g
	}

	if err := d.overrunPushBranch(stopSeat); err != nil {
		t.Fatal(err)
	}
	if want := []string{"origin abc123:refs/heads/" + stopSeat.Branch}; !reflect.DeepEqual(g.pushes, want) {
		t.Errorf("pushes = %q, want %q", g.pushes, want)
	}

	// A refused push is the stop's error, so it retries.
	g.pushErr = errors.New("rejected")
	if err := d.overrunPushBranch(stopSeat); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Errorf("push error = %v, want the rejection", err)
	}

	// A seat with no worktree has nothing to push.
	other := stopSeat
	other.Polecat = "gone"
	if err := d.overrunPushBranch(other); err != nil {
		t.Errorf("seat with no worktree: %v, want nil", err)
	}
}

// An unforced push origin rejects as non-fast-forward comes back as the typed
// divergence error carrying origin's sha for the branch (read exactly, not by
// prefix), so the stop gives up on it; any other refusal stays a plain error.
func TestOverrunPushBranch_NonFastForwardReportsTheOriginSha(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	worktree := filepath.Join(d.config.TownRoot, "gastown", "polecats", "capable", "gastown")
	if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := &pushStubGit{branch: stopSeat.Branch, sha: "abc123", originRefs: []git.RemoteRef{
		{Hash: "1111111", Name: "refs/heads/" + stopSeat.Branch + "-other"},
		{Hash: "9f8e7d6", Name: "refs/heads/" + stopSeat.Branch},
	}}
	d.openGitFn = func(string) daemonGit { return g }

	for _, stderr := range []string{
		" ! [rejected]  abc123 -> branch (non-fast-forward)",
		" ! [rejected]  abc123 -> branch (fetch first)",
	} {
		g.pushErr = &git.GitError{Command: "push", Stderr: stderr, Err: errors.New("exit status 1")}
		var diverged *overrunPushDivergedError
		if err := d.overrunPushBranch(stopSeat); !errors.As(err, &diverged) || diverged.OriginSHA != "9f8e7d6" {
			t.Errorf("stderr %q: error = %v, want the divergence error at origin sha 9f8e7d6", stderr, err)
		}
	}
	if slices.Contains(g.pushes, "FORCED") {
		t.Errorf("pushes %q include a force push", g.pushes)
	}

	// Origin cannot be asked: still a divergence, sha unknown.
	g.originErr = errors.New("unreachable")
	var diverged *overrunPushDivergedError
	if err := d.overrunPushBranch(stopSeat); !errors.As(err, &diverged) || diverged.OriginSHA != "" ||
		!strings.Contains(pushFailureReason(err), "origin sha unknown") {
		t.Errorf("error = %v, want a divergence error with no sha", err)
	}

	// Any other refusal is retried like before.
	g.pushErr = &git.GitError{Command: "push", Stderr: "remote: permission denied", Err: errors.New("exit status 1")}
	if err := d.overrunPushBranch(stopSeat); err == nil || errors.As(err, &diverged) {
		t.Errorf("error = %v, want a plain push error", err)
	}
}

// overrunPushRejected is origin's non-fast-forward refusal of the local tip.
func overrunPushRejected() error {
	return &git.GitError{
		Command: "push",
		Stderr:  " ! [rejected]  abc123 -> branch (non-fast-forward)",
		Err:     errors.New("exit status 1"),
	}
}

// A branch whose tip adds no patch origin lacks — origin holds another history
// for the same branch name (gt-ao7zh) — has nothing left for the refused push
// to send, so the push counts as done and the stop can release the seat.
func TestOverrunPushNonFastForwardNothingUnique(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		ancestors  map[string]bool
		cherry     map[string]string
		originRefs []git.RemoteRef
	}{
		{
			name:      "the tip is an ancestor of origin's branch",
			ancestors: map[string]bool{"abc123 9f8e7d6": true},
		},
		{
			name:   "origin's branch already holds the tip's patches",
			cherry: map[string]string{"9f8e7d6 abc123": "- 1234567\n"},
		},
		{
			name: "origin's branch was never fetched and origin's main holds the tip",
			originRefs: []git.RemoteRef{
				{Hash: "9f8e7d6", Name: "refs/heads/" + stopSeat.Branch},
				{Hash: "abc123", Name: "refs/heads/main"},
			},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _ := newOverrunDaemon(t, false)
			worktree := filepath.Join(d.config.TownRoot, stopSeat.Rig, "polecats", stopSeat.Polecat, stopSeat.Rig)
			if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			originRefs := tt.originRefs
			if originRefs == nil {
				originRefs = []git.RemoteRef{{Hash: "9f8e7d6", Name: "refs/heads/" + stopSeat.Branch}}
			}
			g := &pushStubGit{
				branch:     stopSeat.Branch,
				sha:        "abc123",
				pushErr:    overrunPushRejected(),
				originRefs: originRefs,
				ancestors:  tt.ancestors,
				cherry:     tt.cherry,
			}
			d.openGitFn = func(string) daemonGit { return g }

			if err := d.overrunPushBranch(stopSeat); err != nil {
				t.Fatalf("push = %v, want nil: the tip adds nothing origin lacks", err)
			}
		})
	}
}

// A stale remote-tracking ref is not origin's content: with the clone's
// origin/<branch> and origin's default branch both naming the tip, but origin
// itself holding history that lacks one of the tip's patches, the push stays
// refused and the seat paused (gt-ao7zh).
func TestOverrunPushNonFastForwardStaleTrackingRefStaysPaused(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		revs map[string]string
	}{
		{
			name: "the clone's origin/<branch> ref is stale",
			revs: map[string]string{"refs/remotes/origin/" + stopSeat.Branch: "abc123"},
		},
		{
			name: "the clone's origin/<default> ref is stale",
			revs: map[string]string{"origin/main": "abc123"},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _ := newOverrunDaemon(t, false)
			worktree := filepath.Join(d.config.TownRoot, stopSeat.Rig, "polecats", stopSeat.Polecat, stopSeat.Rig)
			if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			g := &pushStubGit{
				branch:  stopSeat.Branch,
				sha:     "abc123",
				pushErr: overrunPushRejected(),
				originRefs: []git.RemoteRef{
					{Hash: "9f8e7d6", Name: "refs/heads/" + stopSeat.Branch},
					{Hash: "9f8e7d6", Name: "refs/heads/main"},
				},
				revs:   tt.revs,
				cherry: map[string]string{"9f8e7d6 abc123": "+ 1234567\n"},
			}
			d.openGitFn = func(string) daemonGit { return g }

			var diverged *overrunPushDivergedError
			if err := d.overrunPushBranch(stopSeat); !errors.As(err, &diverged) {
				t.Fatalf("push = %v, want the divergence error: a stale tracking ref is not origin's content", err)
			}
		})
	}
}

// A tip that carries a commit origin lacks is work the seat must not lose: the
// refused push is still given up, with origin's sha in the error, so the seat
// stays paused (gt-ao7zh).
func TestOverrunPushNonFastForwardUniqueWork(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	worktree := filepath.Join(d.config.TownRoot, stopSeat.Rig, "polecats", stopSeat.Polecat, stopSeat.Rig)
	if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := &pushStubGit{
		branch:     stopSeat.Branch,
		sha:        "abc123",
		pushErr:    overrunPushRejected(),
		originRefs: []git.RemoteRef{{Hash: "9f8e7d6", Name: "refs/heads/" + stopSeat.Branch}},
		cherry:     map[string]string{"9f8e7d6 abc123": "+ 1234567\n"},
	}
	d.openGitFn = func(string) daemonGit { return g }

	var diverged *overrunPushDivergedError
	if err := d.overrunPushBranch(stopSeat); !errors.As(err, &diverged) || diverged.OriginSHA != "9f8e7d6" {
		t.Fatalf("push = %v, want the divergence error at origin sha 9f8e7d6", err)
	}
}

// A history git cannot compare is no proof the tip adds nothing: cherry failing
// leaves the push refused and the seat paused, as before (gt-ao7zh).
func TestOverrunPushNonFastForwardUnreadableHistoryStaysPaused(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	worktree := filepath.Join(d.config.TownRoot, stopSeat.Rig, "polecats", stopSeat.Polecat, stopSeat.Rig)
	if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := &pushStubGit{
		branch:     stopSeat.Branch,
		sha:        "abc123",
		pushErr:    overrunPushRejected(),
		originRefs: []git.RemoteRef{{Hash: "9f8e7d6", Name: "refs/heads/" + stopSeat.Branch}},
		cherryErr:  errors.New("bad object 9f8e7d6"),
	}
	d.openGitFn = func(string) daemonGit { return g }

	var diverged *overrunPushDivergedError
	if err := d.overrunPushBranch(stopSeat); !errors.As(err, &diverged) {
		t.Fatalf("push = %v, want the divergence error: an uncomparable history is not a match", err)
	}
}

// With the production push step in the stop, a refused push whose tip adds
// nothing origin lacks runs past the push to the seat release: the pause ends
// and the hand-back note does not claim the branch lives only in the worktree
// (gt-ao7zh).
func TestStop_ReleasedWhenRefusedPushAddsNothing(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	worktree := filepath.Join(d.config.TownRoot, stopSeat.Rig, "polecats", stopSeat.Polecat, stopSeat.Rig)
	if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := &pushStubGit{
		branch:     stopSeat.Branch,
		sha:        "abc123",
		pushErr:    overrunPushRejected(),
		originRefs: []git.RemoteRef{{Hash: "9f8e7d6", Name: "refs/heads/" + stopSeat.Branch}},
		ancestors:  map[string]bool{"abc123 9f8e7d6": true},
	}
	d.openGitFn = func(string) daemonGit { return g }

	f := newOverrunFake(20*time.Minute, stopSeat)
	seams := f.seams()
	seams.push = d.overrunPushBranch
	d.runOverrunGuard(seams)

	if !slices.Contains(f.calls, "retire "+stopSeat.Rig+"/"+stopSeat.Polecat) {
		t.Errorf("calls = %q, want the seat retired: the push had nothing left to send", f.calls)
	}
	if len(f.handBackNotes) != 1 || strings.Contains(f.handBackNotes[0], "exists only in the seat's worktree") {
		t.Errorf("hand-back notes = %q, want no note naming the branch as worktree-only", f.handBackNotes)
	}
	st, err := readOverrunState(d.config.TownRoot, stopSeat.Bead)
	if err != nil || st.PushedAt.IsZero() || st.PushGaveUp {
		t.Errorf("state = %+v (err %v), want the push recorded as done", st, err)
	}
}

// A refused push whose tip carries a commit origin lacks still gives up and
// leaves the seat paused, with the note naming the branch as worktree-only: the
// release above is for a push with nothing left to send, not for every
// non-fast-forward refusal (gt-ao7zh).
func TestStop_PausedWhenRefusedPushCarriesUniqueWork(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	worktree := filepath.Join(d.config.TownRoot, stopSeat.Rig, "polecats", stopSeat.Polecat, stopSeat.Rig)
	if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := &pushStubGit{
		branch:     stopSeat.Branch,
		sha:        "abc123",
		pushErr:    overrunPushRejected(),
		originRefs: []git.RemoteRef{{Hash: "9f8e7d6", Name: "refs/heads/" + stopSeat.Branch}},
		cherry:     map[string]string{"9f8e7d6 abc123": "+ 1234567\n"},
	}
	d.openGitFn = func(string) daemonGit { return g }

	f := newOverrunFake(20*time.Minute, stopSeat)
	seams := f.seams()
	seams.push = d.overrunPushBranch
	d.runOverrunGuard(seams)

	if slices.Contains(f.calls, "retire "+stopSeat.Rig+"/"+stopSeat.Polecat) {
		t.Errorf("calls = %q, want the seat left paused: the tip carries work origin lacks", f.calls)
	}
	if len(f.handBackNotes) != 1 || !strings.Contains(f.handBackNotes[0], "exists only in the seat's worktree") {
		t.Errorf("hand-back notes = %q, want the note naming the branch as worktree-only", f.handBackNotes)
	}
	st, err := readOverrunState(d.config.TownRoot, stopSeat.Bead)
	if err != nil || !st.PushGaveUp || !st.PushedAt.IsZero() {
		t.Errorf("state = %+v (err %v), want the push given up and no PushedAt", st, err)
	}
}
