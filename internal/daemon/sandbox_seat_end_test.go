package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/jev/battery"
	jevrules "github.com/steveyegge/gastown/internal/jev/rules"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

const (
	endRig       = "gastown"
	endPolecat   = "agate"
	endBead      = "gt-n4xq8"
	endBranch    = "polecat/agate/gt-n4xq8+x1"
	endSandboxIn = "deepseek-flash-sandbox"
	endHostAgent = "deepseek-flash"
	// endSubmittedHead is the head seatOutboxSubmission reports; origin holds it.
	endSubmittedHead = "0123456789abcdef0123456789abcdef01234567"
)

// endSettings is a town with one tmux seat and one openshell seat, the two
// backends a polecat's agent bead can name.
const endSettings = `{"type":"town-settings","version":1,
"agents":{"deepseek-flash":{"command":"claude"},"deepseek-flash-sandbox":{"command":"claude"}},
"sandboxes":{"polecat-default":{"gateway":"gw1","image":"gastown-polecat:dev","policy":"deploy/polecat/policy.yaml"}},
"polecat_pool":{"seats":{
 "deepseek-flash":{"cap":1},
 "deepseek-flash-sandbox":{"cap":1,"backend":"openshell","sandbox":"polecat-default"}}}}`

// seatEndFake is one sandbox-seat end scenario: the town, the seat's agent
// bead, the gateway's answers, and what the step did.
type seatEndFake struct {
	t         *testing.T
	town      string
	agentBead string
	agentDB   *beadsfake.Fake
	host      *patrolScanHost
	removals  []string
	removeErr error
	// removeDeleted is what the seam reports deleted beside removeErr: true
	// is a removal that failed halfway and left the seat partly gone.
	removeDeleted bool
	gwAsked       []string
	// deleted is the sandbox the seat-end deleter removed, by session name.
	deleted    []string
	seatFields beads.AgentFields
	// cursorAt and cursorErr answer the daemon's jev_rules cursor seam: a zero
	// cursorAt with no err is a town that has not written a cursor yet.
	cursorAt  time.Time
	cursorErr error
	// origin is the git seam's answer about the seat's branch.
	origin *pushStubGit
}

// newSeatEndTown is the town a seat end runs in: a fresh directory holding the
// settings file the seat's backends are read from. It writes only what the seat
// end reads from disk, so a family of cases can share one built town.
func newSeatEndTown(t *testing.T) string {
	t.Helper()
	town := t.TempDir()
	writeTownFile(t, town, "settings/config.json", endSettings)
	return town
}

// newSeatEndFake is the one-case fake: its own town, with the seat's fake on it.
func newSeatEndFake(t *testing.T) *seatEndFake {
	t.Helper()
	return newSeatEndFakeOn(t, newSeatEndTown(t))
}

// newSeatEndFakeOn is the per-case fake on a town newSeatEndTown built. The town
// must already exist: writeTownFile would create a missing directory, and a case
// would then read an empty town as its own.
func newSeatEndFakeOn(t *testing.T, town string) *seatEndFake {
	t.Helper()
	checkSeatEndTown(t, town)
	f := &seatEndFake{
		t:       t,
		town:    town,
		agentDB: beadsfake.New(),
		seatFields: beads.AgentFields{
			// A fresh fixture is the finished seat the seat end most often
			// judges: its record answers a done turn, so a test that wants
			// another state sets it explicitly.
			AgentState: string(beads.AgentStateDone),
			RoleType:   "polecat", Rig: endRig, Agent: endSandboxIn,
			Branch: endBranch, CleanupStatus: string(polecat.CleanupClean),
			// A finished turn keeps the bead it ended on as the last work bead.
			LastSourceIssue: endBead,
		},
	}
	f.agentBead = beads.AgentBeadIDFor(constants.RolePolecat, endRig, endPolecat, town)
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0), tmux: newFakeTmux(newFixedClock())}
	// The origin a seat's ready write reads; a test about origin's answer replaces it.
	f.origin = &pushStubGit{originRefs: []git.RemoteRef{{Name: "refs/heads/" + endBranch, Hash: endSubmittedHead}}}
	d.openGitFn = func(string) daemonGit { return f.origin }
	// The work-bead reader a stale-hook clear reaches is the fixture's own, so a
	// seat end reads only fake beads and never the real bd client (gt-nayme0).
	d.openWorkBeads = func([]string, time.Duration) workBeadReader { return f.agentDB }
	d.rulesCursorAt = func(string) (time.Time, bool, error) {
		if f.cursorErr != nil {
			return time.Time{}, false, f.cursorErr
		}
		if f.cursorAt.IsZero() {
			return time.Time{}, false, nil
		}
		return f.cursorAt, true, nil
	}
	f.host = &patrolScanHost{
		d:                 d,
		openRecoveryBeads: func([]string) beads.Client { return f.agentDB },
		// The town's usage_records store the seat's record row is filed in: the
		// fake the agent beads come from, so a seat end writes no bd call.
		seatUsage: seatUsageHook{store: f.agentDB},
		sandboxExists: func(gateway, name string) (bool, error) {
			f.gwAsked = append(f.gwAsked, gateway+"|"+name)
			return false, nil
		},
		sandboxStatus: func(gateway, name string) (sandbox.Status, error) {
			return sandbox.Status{Name: name, Phase: "Ready"}, nil
		},
		sandboxDeleter: func(_ string, rec session.SandboxRecord) error {
			f.deleted = append(f.deleted, rec.Session)
			return nil
		},
		// The unit tier has no gateway to copy an outbox out of: a seat's outbox
		// copy succeeds with nothing, and a test that needs a copy, or a copy
		// that fails, sets its own seam (gt-c6tofd).
		sandboxOutboxCopy: func(string, session.SandboxRecord) error { return nil },
		// The ended marker is not set unless a test says so: a held sandbox the
		// seat end asks about must never reach the real gateway exec.
		sandboxEndedMarker: func(string, string) (bool, error) { return false, nil },
		removeSandboxSeatDirs: func(rigPath, rig, name string) (bool, error) {
			if f.removeErr != nil {
				return f.removeDeleted, f.removeErr
			}
			f.removals = append(f.removals, rig+"|"+name)
			return polecat.RemoveSandboxSeatHostDirs(rigPath, rig, name, func(_, _ string) error { return nil })
		},
	}
	fakePodReadOn(f.host)
	return f
}

// seatEndFailer is the part of *testing.T the town check uses. It is an
// interface so the failure branch has a test of its own: a *testing.T cannot be
// failed and then keep running.
type seatEndFailer interface {
	Helper()
	Fatalf(format string, args ...any)
}

// checkSeatEndTown fails the calling test, naming the path, when town cannot
// carry a seat-end fake, so a fake built on a missing town stops at the build
// rather than reading an empty town later.
func checkSeatEndTown(t seatEndFailer, town string) {
	t.Helper()
	if err := seatEndTownErr(town); err != nil {
		t.Fatalf("%v", err)
	}
}

// seatEndTownErr says why town cannot carry a seat-end fake: it must be an
// existing directory. The error names the path.
func seatEndTownErr(town string) error {
	info, err := os.Stat(town)
	if err != nil {
		return fmt.Errorf("seat end town %s: %w", town, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("seat end town %s is not a directory", town)
	}
	return nil
}

// seatRecordHolds reports whether f's facts answer from the seat's intent
// record: a turn end, or a working seat's slung hook. A done turn has no hook,
// so a done seat that still hooks a bead stays on the bead fallback.
func seatRecordHolds(f beads.AgentFields) bool {
	return f.AgentState == "stuck" || f.AgentState == "awaiting-gate" ||
		(f.AgentState == "working" && f.HookBead != "") || (f.AgentState == "done" && f.HookBead == "")
}

// seatAgentDescription is the bead a seat's fallback readers parse: the facts
// an intent record cannot answer, and its facts while the record is silent.
func seatAgentDescription(title string, f beads.AgentFields) string {
	recorded := ""
	if !seatRecordHolds(f) {
		recorded = fmt.Sprintf("agent_state: %s\nhook_bead: %s\ncleanup_status: %s\nexit_type: %s\nagent: %s\nlast_source_issue: %s\n",
			f.AgentState, f.HookBead, f.CleanupStatus, f.ExitType, f.Agent, f.LastSourceIssue)
	}
	return fmt.Sprintf("%s\n\nrole_type: %s\nrig: %s\n%sbranch: %s\nactive_mr: %s\nmr_failed: %t\npush_failed: %t",
		title, f.RoleType, f.Rig, recorded, f.Branch, f.ActiveMR, f.MRFailed, f.PushFailed)
}

// writeSeatRecord writes seat endRig/name's facts to its intent record.
func writeSeatRecord(t *testing.T, town, name string, f beads.AgentFields) {
	t.Helper()
	writeSeatRecordFor(t, town, endRig, name, f)
}

// writeSeatRecordFor writes seat rig/name's facts to its intent record: the turn
// end or sling its state names, with its hook, and the other facts. A seat with
// no state and a hooked bead is a fact no record can hold, so the record takes
// the other facts and the caller seeds the hook on the bead. A state that is no
// record state fails the test, as seatrecord.Write does, rather than being
// skipped.
func writeSeatRecordFor(t *testing.T, town, rig, name string, f beads.AgentFields) {
	t.Helper()
	switch f.AgentState {
	case string(beads.AgentStateWorking):
		if f.HookBead == "" {
			// A working seat with no hooked bead is no sling the record can
			// hold: write its state as the turn state so the record is not
			// silent.
			writeSeatRecordFacts(t, town, rig, name, f, string(beads.AgentStateWorking))
			return
		}
	case string(beads.AgentStateDone), string(beads.AgentStateStuck), string(beads.AgentStateAwaitingGate):
		// A turn end's hook goes to the record as its work bead, with the state
		// (gt-42okop); seatrecord.Write below writes both. A finished turn also
		// keeps the bead it ended on as the last work bead, as gt done records
		// it, so the seat end can tell which bead the seat last worked.
		if f.LastSourceIssue == "" {
			f.LastSourceIssue = f.HookBead
		}
	case "":
		if f.HookBead == "" {
			return // a silent record: nothing to write
		}
		// An empty state with a hooked bead is a fact no record can hold:
		// write the other facts, and the caller seeds the hook.
		writeSeatRecordFacts(t, town, rig, name, f, "")
		return
	default:
		t.Fatalf("agent state %q is not a seat record state, so the record cannot hold it", f.AgentState)
	}
	seatrecord.Write(t, town, rig, name, seatrecord.Fields{
		AgentState: f.AgentState, HookBead: f.HookBead, ExitType: f.ExitType,
		CleanupStatus: f.CleanupStatus, Agent: f.Agent, LastSourceIssue: f.LastSourceIssue,
	})
}

// writeSeatRecordFacts writes the record fields that need no state, and the
// turn state turnState when it names one.
func writeSeatRecordFacts(t *testing.T, town, rig, name string, f beads.AgentFields, turnState string) {
	t.Helper()
	seat := intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name}
	if _, err := intent.Update(town, seat, func(r *intent.Record) error {
		r.ExitType, r.CleanupStatus, r.Agent, r.LastWorkBead = f.ExitType, f.CleanupStatus, f.Agent, f.LastSourceIssue
		if turnState != "" {
			r.TurnState = turnState
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// seedAgent writes the seat's facts to its intent record and agent bead. The
// seat end reads the record; the bead stays for the readers that still take
// their facts from it.
func (f *seatEndFake) seedAgent() {
	f.t.Helper()
	writeSeatRecord(f.t, f.town, endPolecat, f.seatFields)
	if _, err := f.agentDB.Create(beads.CreateOptions{
		ID: f.agentBead, Title: f.agentBead, Labels: []string{"gt:agent"}, Priority: -1,
		Description: seatAgentDescription(f.agentBead, f.seatFields),
	}); err != nil {
		f.t.Fatal(err)
	}
}

// setAgent rewrites the seat's facts between two passes of the end.
func (f *seatEndFake) setAgent() {
	f.t.Helper()
	writeSeatRecord(f.t, f.town, endPolecat, f.seatFields)
	// The branch comes from the sandbox record now, so a test that rewrites the
	// facts rewrites it there too when a record exists.
	sessionName := f.host.sessionName(endRig, endPolecat)
	if rec, ok, err := session.ReadSandboxRecord(f.town, sessionName); err != nil {
		f.t.Fatal(err)
	} else if ok {
		rec.Branch = f.seatFields.Branch
		if err := session.WriteSandboxRecord(f.town, rec); err != nil {
			f.t.Fatal(err)
		}
	}
	desc := seatAgentDescription(f.agentBead, f.seatFields)
	if err := f.agentDB.Update(f.agentBead, beads.UpdateOptions{Description: &desc}); err != nil {
		f.t.Fatal(err)
	}
}

// seedKeptRecord writes the kept record an earlier pass of the end left, so a
// row can assert that this pass removes it.
func (f *seatEndFake) seedKeptRecord() {
	f.t.Helper()
	rec := keptSandboxSeatRecord{
		Bead:    endBead,
		Reason:  "the seat works polecat/agate/gt-other+x1, not the landed " + endBranch,
		Since:   time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC),
		Landing: &sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true},
	}
	if err := writeKeptSandboxSeat(f.town, endRig, endPolecat, rec); err != nil {
		f.t.Fatal(err)
	}
}

// retire records the seat as submitted for landing and then retired to stop,
// the state gt done and the landing leave behind.
func (f *seatEndFake) retire(desired intent.Desired) {
	f.t.Helper()
	seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	if err := intent.MarkSubmitted(f.town, seat, endBead, "gt done", now); err != nil {
		f.t.Fatal(err)
	}
	if desired == intent.DesiredStop {
		if _, err := intent.ClearLanded(f.town, seat, endBead, "landing worker", now); err != nil {
			f.t.Fatal(err)
		}
	}
}

// seedRecordWorkBead records workBead as the work bead the seat's intent record
// names, so a harness that retired the seat can still hand its end a hook.
func seedRecordWorkBead(t *testing.T, town, workBead string) {
	t.Helper()
	seedRecordWorkBeadFor(t, town, endPolecat, workBead)
}

// seedRecordWorkBeadFor records workBead as the work bead the named seat's
// intent record names: the record alone answers the seat's hook, so a test that
// once seeded the agent bead's hook seeds the record instead (gt-3wo8n6).
func seedRecordWorkBeadFor(t *testing.T, town, name, workBead string) {
	t.Helper()
	seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: name}
	if _, err := intent.Update(town, seat, func(r *intent.Record) error {
		// A work bead still set is not a finished turn: the seat keeps it.
		r.TurnState = ""
		r.WorkBead = workBead
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// park records the operator's hold on the seat.
func (f *seatEndFake) park() {
	f.t.Helper()
	seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
	if _, err := intent.Update(f.town, seat, func(r *intent.Record) error {
		r.Desired = intent.DesiredPark
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

// seatDirs creates the host directories a sandbox seat leaves, at the paths
// the spawn and teardown code give them (the layout the bead's survey lists),
// spelled out here rather than taken from the code under test.
func (f *seatEndFake) seatDirs() polecat.SandboxSeatHostDirs {
	f.t.Helper()
	rigPath := filepath.Join(f.town, endRig)
	dirs := polecat.SandboxSeatHostDirs{
		PolecatDir: filepath.Join(rigPath, "polecats", endPolecat),
		ClonePath:  filepath.Join(rigPath, "polecats", endPolecat, endRig),
		PromptFile: filepath.Join(rigPath, "polecats", ".claude", "sandbox", "system-prompt-"+endPolecat+".md"),
	}
	for _, path := range []string{filepath.Join(dirs.ClonePath, "CLAUDE.md"), dirs.PromptFile} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	return dirs
}

// seedSandboxBranch writes the seat's sandbox registry record with its branch,
// the record the end reads the branch from now that no agent bead answers it.
func (f *seatEndFake) seedSandboxBranch() {
	f.t.Helper()
	rec := session.SandboxRecord{
		Session: f.host.sessionName(endRig, endPolecat),
		Rig:     endRig, Polecat: endPolecat, Gateway: "gw1",
		Branch: f.seatFields.Branch,
	}
	if err := session.WriteSandboxRecord(f.town, rec); err != nil {
		f.t.Fatal(err)
	}
}

// privateLandingsDir is a directory a landings file accepts. Its writer refuses
// one another account could write to, and t.TempDir's numbered directory is made
// 0777 less the umask, so under the gate's permissive umask (000) it is
// world-writable. This one is made 0700 below it, a mode the umask can only
// take bits from; the writer's check is left as it is.
func privateLandingsDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "landings")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func dirExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err == nil {
		return true
	}
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	t.Fatalf("stat %s: %v", path, err)
	return false
}

// A town that is not an existing directory fails the calling test with the
// path, so a fake is never built on a town it would then read as empty. The
// fake target stops the check where a real Fatalf would, and the test reads
// what it reported; a *testing.T cannot be failed and then keep running.
type seatEndFailFake struct{ msg string }

var seatEndFailSentinel = errors.New("checkSeatEndTown called Fatalf")

func (f *seatEndFailFake) Helper() {}

func (f *seatEndFailFake) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
	panic(seatEndFailSentinel)
}

func TestSeatEndTownCheckNamesTheTownItRefuses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "town-file")
	if err := os.WriteFile(file, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "no-such-town")
	tests := []struct {
		name     string
		town     string
		wantFail bool
	}{
		{name: "an existing directory passes", town: dir},
		{name: "a missing path is refused with its name", town: missing, wantFail: true},
		{name: "a file is refused with its name", town: file, wantFail: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &seatEndFailFake{}
			func() {
				defer func() {
					r := recover()
					if !tt.wantFail {
						if r != nil {
							t.Fatalf("checkSeatEndTown(%s) failed the test: %v", tt.town, r)
						}
						return
					}
					if r != seatEndFailSentinel {
						t.Fatalf("checkSeatEndTown(%s) passed a town it must refuse: %v", tt.town, r)
					}
				}()
				checkSeatEndTown(f, tt.town)
			}()
			if !tt.wantFail {
				if f.msg != "" {
					t.Fatalf("checkSeatEndTown(%s) reported %q, want no failure", tt.town, f.msg)
				}
				return
			}
			if !strings.Contains(f.msg, tt.town) {
				t.Fatalf("failure message %q does not name the town path %q", f.msg, tt.town)
			}
		})
	}
}

// TestEndFinishedSandboxSeat is the seat's end: the host directories go when
// every fact says the seat is finished, and any one fact that says work may
// still be at risk keeps them all.
func TestEndFinishedSandboxSeat(t *testing.T) {
	t.Parallel()
	finished := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	keptRecordWritten, keptRecordAbsent := true, false
	tests := []struct {
		name        string
		fields      func(*beads.AgentFields)
		exists      bool
		existsErr   error
		desired     intent.Desired
		parked      bool
		landing     sandboxSeatLanding
		removeErr   error
		wantRemoved bool
		wantAsked   bool
		// phase is the sandbox's gateway phase when it exists; phaseErr is the
		// gateway's failure to say. deleteErr fails the delete of an errored
		// sandbox, and wantDeleted is whether one was attempted.
		phase       string
		phaseErr    error
		deleteErr   error
		wantDeleted bool
		// noRecord leaves the sandbox at the gateway with no registry record.
		noRecord bool
		// recordWorkBead seeds the work bead the seat's intent record names, after
		// the record's own state, so a row can test the hook the record holds.
		recordWorkBead string
		// wantKeptRecord asserts whether a kept record was written; nil does
		// not check it.
		wantKeptRecord *bool
		// wantLog asserts a substring of the end's log; "" does not check it.
		wantLog string
		// seedKeptRecord writes the kept record an earlier pass of the end
		// left, so a row can assert this pass removes it or says it stays.
		seedKeptRecord bool
		// removeKeptErr makes the removal of the kept record fail.
		removeKeptErr error
	}{
		{
			name: "a finished seat goes", landing: finished, desired: intent.DesiredStop,
			wantRemoved: true, wantAsked: true,
		},
		{
			name: "an errored sandbox of a finished seat is deleted and the seat goes", exists: true, phase: "Error",
			landing: finished, desired: intent.DesiredStop,
			wantRemoved: true, wantAsked: true, wantDeleted: true,
		},
		{
			// The sandbox record names no branch, so the landed branch stands in
			// because the intent record names the landed bead as its last work
			// bead (gt-42okop).
			name: "an errored sandbox with no record is deleted by its seat's gateway and the seat goes", exists: true, phase: "Error",
			noRecord: true, fields: func(f *beads.AgentFields) { f.LastSourceIssue = endBead },
			landing: finished, desired: intent.DesiredStop,
			wantRemoved: true, wantAsked: true, wantDeleted: true,
		},
		{
			// The intent record names another bead, so no landed branch stands in
			// for the missing sandbox record: the seat moved on, and is kept with
			// the reason the moved-on patrol drops by (gt-42okop).
			name: "an errored sandbox with no record whose intent record names another bead keeps the seat as moved on", exists: true, phase: "Error",
			noRecord: true, fields: func(f *beads.AgentFields) { f.LastSourceIssue = "gt-other1" },
			landing: finished, desired: intent.DesiredStop,
			wantAsked: true,
			wantLog:   "kept: the seat works gt-other1, not the landed bead",
		},
		{
			// The intent record names no bead at all, so nothing says which work the
			// seat holds and the missing branch keeps it.
			name: "an errored sandbox with no record whose intent record names no bead keeps the seat for its missing branch", exists: true, phase: "Error",
			noRecord: true, fields: func(f *beads.AgentFields) { f.LastSourceIssue = "" },
			landing: finished, desired: intent.DesiredStop,
			wantAsked: true,
			wantLog:   "kept: branch=<missing>",
		},
		{
			name: "an errored sandbox of an unlanded seat is kept and not deleted", exists: true, phase: "Error",
			landing: sandboxSeatLanding{BeadID: endBead, Branch: endBranch}, desired: intent.DesiredStop,
			wantAsked: true,
		},
		{
			name: "a failed delete of an errored sandbox keeps the seat", exists: true, phase: "Failed",
			deleteErr: errors.New("gateway unreachable"),
			landing:   finished, desired: intent.DesiredStop, wantAsked: true, wantDeleted: true,
		},
		{
			name: "a stopped sandbox is not an errored one and keeps the seat", exists: true, phase: "Stopped",
			landing: finished, desired: intent.DesiredStop, wantAsked: true,
		},
		{
			name: "a gateway that cannot give the sandbox's phase keeps it", exists: true, phaseErr: errors.New("gateway down"),
			landing: finished, desired: intent.DesiredStop, wantAsked: true,
		},
		{
			name:    "unlanded work keeps it",
			landing: sandboxSeatLanding{BeadID: endBead, Branch: endBranch}, desired: intent.DesiredStop,
			wantAsked: true,
		},
		{
			name:    "a branch that never reached origin keeps it",
			fields:  func(f *beads.AgentFields) { f.CleanupStatus = string(polecat.CleanupUnpushed) },
			landing: finished, desired: intent.DesiredStop, wantAsked: true,
		},
		{
			name:    "a missing cleanup status keeps it",
			fields:  func(f *beads.AgentFields) { f.CleanupStatus = "" },
			landing: finished, desired: intent.DesiredStop, wantAsked: true,
		},
		{
			name: "a sandbox still there keeps it", exists: true,
			landing: finished, desired: intent.DesiredStop, wantAsked: true,
		},
		{
			name: "a gateway that cannot answer keeps it", existsErr: errors.New("gateway down"),
			landing: finished, desired: intent.DesiredStop, wantAsked: true,
		},
		{
			name: "a hook still set keeps it", recordWorkBead: endBead,
			landing: finished, desired: intent.DesiredStop, wantAsked: true,
		},
		{
			name:    "another branch keeps it",
			fields:  func(f *beads.AgentFields) { f.Branch = "polecat/agate/gt-other+x1" },
			landing: finished, desired: intent.DesiredStop, wantAsked: true,
		},
		{
			// A takeover: the agent bead's branch names the bead that landed
			// through another branch, so the seat's own work never landed and
			// its keep still records (gt-qrzhot).
			name:           "a takeover keeps it and records the keep",
			fields:         func(f *beads.AgentFields) { f.Branch = "polecat/agate/gt-n4xq8+x2" },
			landing:        finished,
			desired:        intent.DesiredStop,
			wantAsked:      true,
			wantKeptRecord: &keptRecordWritten,
		},
		{
			// The seat was slung to another bead before this landing's end ran,
			// so its keep can never be satisfied: the record an earlier pass
			// left goes and this pass leaves none (gt-qrzhot).
			name:           "a branch naming another bead keeps it and drops the record of an earlier pass",
			fields:         func(f *beads.AgentFields) { f.Branch = "polecat/agate/gt-other+x1" },
			landing:        finished,
			desired:        intent.DesiredStop,
			wantAsked:      true,
			seedKeptRecord: true,
			wantKeptRecord: &keptRecordAbsent,
			wantLog:        "(the seat has moved on to another bead; no record is kept)",
		},
		{
			// The clear of a moved-on seat whose record cannot be removed keeps
			// the record and says so, rather than claiming none is kept
			// (gt-qrzhot).
			name:           "a moved-on seat whose kept record cannot be removed logs that it stays",
			fields:         func(f *beads.AgentFields) { f.Branch = "polecat/agate/gt-other+x1" },
			landing:        finished,
			desired:        intent.DesiredStop,
			wantAsked:      true,
			seedKeptRecord: true,
			removeKeptErr:  errors.New("record is not removable"),
			wantKeptRecord: &keptRecordWritten,
			wantLog:        "its kept record could not be removed",
		},
		{
			name:    "a seat something still wants keeps it",
			landing: finished, desired: intent.DesiredRun, wantAsked: true,
		},
		{
			name:    "a parked seat keeps it",
			landing: finished, parked: true, wantAsked: true,
		},
		{
			name:    "a tmux seat keeps its worktree",
			fields:  func(f *beads.AgentFields) { f.Agent = endHostAgent },
			landing: finished, desired: intent.DesiredStop,
		},
		{
			name:    "a failed removal keeps it",
			landing: finished, desired: intent.DesiredStop, removeErr: errors.New("disk is read-only"),
			wantAsked: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			if tt.fields != nil {
				tt.fields(&f.seatFields)
			}
			f.seedAgent()
			f.host.sandboxExists = func(gateway, name string) (bool, error) {
				f.gwAsked = append(f.gwAsked, gateway+"|"+name)
				return tt.exists, tt.existsErr
			}
			f.host.sandboxStatus = func(gateway, name string) (sandbox.Status, error) {
				return sandbox.Status{Name: name, Phase: tt.phase}, tt.phaseErr
			}
			f.host.sandboxDeleter = func(_ string, rec session.SandboxRecord) error {
				f.deleted = append(f.deleted, rec.Session)
				return tt.deleteErr
			}
			if !tt.noRecord {
				// The registry record outlives the sandbox it names, and its
				// branch is what the end reads now that no agent bead answers
				// one, whether or not the gateway still has the sandbox.
				if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
					Session: f.host.sessionName(endRig, endPolecat), Rig: endRig, Polecat: endPolecat, Gateway: "k8s",
					Branch: f.seatFields.Branch,
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tt.parked {
				f.park()
			} else if tt.desired != "" {
				f.retire(tt.desired)
			}
			if tt.recordWorkBead != "" {
				seedRecordWorkBead(t, f.town, tt.recordWorkBead)
			}
			f.removeErr = tt.removeErr
			if tt.seedKeptRecord {
				f.seedKeptRecord()
			}
			if tt.removeKeptErr != nil {
				f.host.removeKeptSeat = func(string, string, string) error { return tt.removeKeptErr }
			}
			dirs := f.seatDirs()

			removed := f.host.endFinishedSandboxSeat(endRig, endPolecat, tt.landing)

			if removed != tt.wantRemoved {
				t.Errorf("removed = %v, want %v", removed, tt.wantRemoved)
			}
			if got := dirExists(t, dirs.PolecatDir); got == tt.wantRemoved {
				t.Errorf("seat directory exists = %v, want %v", got, !tt.wantRemoved)
			}
			if got := dirExists(t, dirs.PromptFile); got == tt.wantRemoved {
				t.Errorf("prompt file exists = %v, want %v", got, !tt.wantRemoved)
			}
			if asked := len(f.gwAsked) > 0; asked != tt.wantAsked {
				t.Errorf("gateway asked = %v, want %v (%v)", asked, tt.wantAsked, f.gwAsked)
			}
			if deleted := len(f.deleted) > 0; deleted != tt.wantDeleted {
				t.Errorf("sandbox deleted = %v, want %v (%v)", deleted, tt.wantDeleted, f.deleted)
			}
			if tt.wantDeleted {
				if want := f.host.sessionName(endRig, endPolecat); len(f.deleted) != 1 || f.deleted[0] != want {
					t.Errorf("deleted %v, want exactly the seat's sandbox %s", f.deleted, want)
				}
			}
			if tt.wantKeptRecord != nil {
				path, err := keptSandboxSeatPath(f.town, endRig, endPolecat)
				if err != nil {
					t.Fatalf("kept record path: %v", err)
				}
				rec, err := readKeptSandboxSeatRecord(path)
				switch {
				case *tt.wantKeptRecord && err != nil:
					t.Errorf("no kept record written, want one: %v", err)
				case !*tt.wantKeptRecord && err == nil:
					t.Errorf("kept record %+v written, want none", rec)
				case !*tt.wantKeptRecord && !errors.Is(err, os.ErrNotExist):
					t.Errorf("reading the kept record: %v", err)
				}
			}
			if tt.wantLog != "" && !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log %q does not name %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// TestEndFinishedSandboxSeatRecordsALandedFileSeatsTurn: a file-mode gt done returns before done.Run, so the landing records its turn end (gt-a58nn4).
func TestEndFinishedSandboxSeatRecordsALandedFileSeatsTurn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		landedTurnEnd func(string, intent.Seat, string, time.Time) error
		wantRemoved   bool
		wantLog       string
	}{
		{"a landed file seat with no turn facts is ended and its record reads clean", nil, true,
			"removed its host directories: the seat is finished"},
		{"a record that cannot be written keeps the seat",
			func(string, intent.Seat, string, time.Time) error { return errors.New("not writable") }, false,
			"cannot record its landed turn end: not writable"},
		{"a record the recorder leaves unreadable keeps the seat",
			func(townRoot string, seat intent.Seat, _ string, _ time.Time) error {
				return os.WriteFile(seat.Path(townRoot), []byte("{not json"), 0o600)
			}, false, "cannot read its intent record"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
			if _, err := intent.Update(f.town, seat, func(r *intent.Record) error {
				r.Agent, r.Desired = endSandboxIn, intent.DesiredStop
				r.SlungBead, r.SlungAt = endBead, testEpoch
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			f.host.landedTurnEnd = tt.landedTurnEnd
			landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
			if removed := f.host.endFinishedSandboxSeat(endRig, endPolecat, landed); removed != tt.wantRemoved {
				t.Errorf("removed = %v, want %v: %s", removed, tt.wantRemoved, logs.String())
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log = %s, want it to carry %q", logs.String(), tt.wantLog)
			}
			if !tt.wantRemoved {
				return // a kept seat's record may be the one the recorder left unreadable
			}
			rec, err := intent.Read(f.town, seat)
			if err != nil {
				t.Fatal(err)
			}
			if rec.CleanupStatus != string(polecat.CleanupClean) || rec.TurnState != string(beads.AgentStateDone) {
				t.Errorf("record reads %q/%q, want clean/done", rec.CleanupStatus, rec.TurnState)
			}
		})
	}
}

// A landed seat whose gateway still holds its sandbox, with the ended marker
// set, is ended at the landing (gt-0vb2fy). The seat end is the one the
// after-landing hook runs. It calls the record deleter once with the seat's
// record, drops the record, and removes the host directories, in that one call
// and with no patrol pass.
func TestSeatEndAtLandingDeletesTheSandboxWhenTheMarkerIsSet(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	sessionName := f.host.sessionName(endRig, endPolecat)
	if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
		Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "k8s",
		Branch: f.seatFields.Branch,
	}); err != nil {
		t.Fatal(err)
	}
	f.host.sandboxExists = func(string, string) (bool, error) { return true, nil }
	var asked []string
	f.host.sandboxEndedMarker = func(gateway, name string) (bool, error) {
		asked = append(asked, gateway+"|"+name)
		return true, nil
	}
	var deleted []session.SandboxRecord
	f.host.sandboxDeleter = func(_ string, rec session.SandboxRecord) error {
		deleted = append(deleted, rec)
		return nil
	}
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}

	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish the seat whose sandbox its marker released")
	}
	if want := "deleted its held sandbox at the landing"; !strings.Contains(logs.String(), want) {
		t.Errorf("log %q does not say the landing deleted the sandbox (%q)", logs.String(), want)
	}
	if want := []string{"k8s|" + sessionName}; len(asked) != 1 || asked[0] != want[0] {
		t.Errorf("ended marker asked %v, want %v", asked, want)
	}
	if len(deleted) != 1 || deleted[0].Session != sessionName || deleted[0].Gateway != "k8s" {
		t.Errorf("record deleter called with %+v, want once with the seat's record %s", deleted, sessionName)
	}
	if _, ok, err := session.ReadSandboxRecord(f.town, sessionName); err != nil || ok {
		t.Errorf("record after the seat end: present=%v err=%v, want dropped", ok, err)
	}
	if dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory is still there after the seat end")
	}
}

// Every answer short of a set marker, and every failure on the way, leaves the
// held sandbox and its record in place for the patrol. The seat is kept with the
// reason that condition produced, and the landing is not failed (gt-0vb2fy).
func TestSeatEndAtLandingLeavesTheSandboxToThePatrolOtherwise(t *testing.T) {
	t.Parallel()
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	tests := []struct {
		name        string
		landing     sandboxSeatLanding
		marker      bool
		markerErr   error
		deleteErr   error
		noRecord    bool
		corruptRec  bool
		liveSession bool
		tmuxErr     bool
		gone        bool
		// otherBead records the seat's finished turn as ended on a bead other than
		// the landed one.
		otherBead   bool
		wantAsked   bool
		wantDeleted bool
		wantReason  string
	}{
		{
			name: "a marker that is not set keeps the sandbox", landing: landed,
			wantAsked: true, wantReason: "its ended marker is not set",
		},
		{
			name: "a marker that cannot be read keeps the sandbox", landing: landed,
			markerErr: errors.New("exec failed"), wantAsked: true,
			wantReason: "cannot ask its sandbox for its ended marker: exec failed",
		},
		{
			name: "a live session keeps the sandbox", landing: landed, marker: true, liveSession: true,
			wantReason: sandboxSessionLiveReason,
		},
		{
			// A probe that errors is no proof the session is not live, so the
			// landing keeps the sandbox and asks its marker nothing.
			name: "a tmux error keeps the sandbox", landing: landed, marker: true, tmuxErr: true,
			wantReason: "cannot ask tmux whether its session is live, so the sandbox is left for the patrol: tmux: server timed out",
		},
		{
			// keepReason asks the sandbox first, so unlanded work behind a held
			// sandbox keeps the seat for the sandbox's own fact, and the landing
			// asks its marker nothing.
			name: "unlanded work keeps a held sandbox", marker: true,
			landing:    sandboxSeatLanding{BeadID: endBead, Branch: endBranch},
			wantReason: sandboxNotGoneReason,
		},
		{
			// Once the gateway has confirmed the sandbox gone, the unlanded work is
			// the reason the seat is kept, and the landing takes no held path.
			name: "unlanded work keeps a gone sandbox for its own reason", gone: true,
			landing:    sandboxSeatLanding{BeadID: endBead, Branch: endBranch},
			wantReason: "no landing record proves its work landed (unlanded)",
		},
		{
			name: "a deleter that fails keeps the sandbox", landing: landed, marker: true,
			deleteErr: errors.New("gateway unreachable"), wantAsked: true, wantDeleted: true,
			wantReason: "its ended sandbox could not be deleted: gateway unreachable",
		},
		{
			// With no sandbox record the landed branch stands in, because the
			// seat's intent record names the landed bead; the seat is then kept
			// for the missing record's deleter, not for a missing branch.
			name: "a sandbox with no record takes the landed branch when its record names the landed bead", landing: landed, marker: true,
			noRecord:   true,
			wantReason: "its sandbox record is absent, so no deleter names its sandbox",
		},
		{
			name: "a sandbox with no record and a seat record naming another bead keeps the seat as moved on", landing: landed, marker: true,
			noRecord: true, otherBead: true, gone: true,
			wantReason: "the seat works gt-other, not the landed bead",
		},
		{
			// The seat end reads the branch from the record, so a record it
			// cannot read keeps the seat before any outbox copy.
			name: "an unreadable record keeps the seat", landing: landed, marker: true,
			corruptRec: true,
			wantReason: "cannot read its sandbox record",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seedAgent()
			f.retire(intent.DesiredStop)
			dirs := f.seatDirs()
			sessionName := f.host.sessionName(endRig, endPolecat)
			if tt.liveSession {
				f.host.d.tmux.(*fakeTmux).addSession(sessionName, "claude", testEpoch)
			}
			if tt.tmuxErr {
				f.host.d.tmux.(*fakeTmux).hasErr = errors.New("tmux: server timed out")
			}
			switch {
			case tt.corruptRec:
				path := filepath.Join(session.SandboxRegistryDir(f.town), sessionName+".json")
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
					t.Fatal(err)
				}
			case !tt.noRecord:
				if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
					Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "k8s",
					Branch: f.seatFields.Branch,
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tt.otherBead {
				if _, err := intent.Update(f.town, endRecordSeat, func(r *intent.Record) error {
					r.LastWorkBead = "gt-other"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			f.host.sandboxExists = func(string, string) (bool, error) { return !tt.gone, nil }
			var asked, deleted int
			f.host.sandboxEndedMarker = func(string, string) (bool, error) {
				asked++
				return tt.marker, tt.markerErr
			}
			f.host.sandboxDeleter = func(_ string, _ session.SandboxRecord) error {
				deleted++
				return tt.deleteErr
			}

			if f.host.endFinishedSandboxSeat(endRig, endPolecat, tt.landing) {
				t.Error("the seat end removed a seat whose sandbox is still held")
			}
			if got := asked > 0; got != tt.wantAsked {
				t.Errorf("ended marker asked = %v, want %v", got, tt.wantAsked)
			}
			if got := deleted > 0; got != tt.wantDeleted {
				t.Errorf("record deleter called = %v, want %v", got, tt.wantDeleted)
			}
			if !tt.noRecord && !tt.corruptRec {
				if _, ok, err := session.ReadSandboxRecord(f.town, sessionName); err != nil || !ok {
					t.Errorf("record after the seat end: present=%v err=%v, want left for the patrol", ok, err)
				}
			}
			if !dirExists(t, dirs.PolecatDir) {
				t.Error("the seat directory was removed, want it kept")
			}
			if want := "kept: " + tt.wantReason; !strings.Contains(logs.String(), want) {
				t.Errorf("log %q does not name the reason %q", logs.String(), want)
			}
		})
	}
}

// A sandbox the landing deleted whose record cannot be dropped keeps the seat:
// the record is the patrol's only handle on the sandbox, so the seat stays kept
// until the patrol removes it (gt-0vb2fy).
func TestSeatEndAtLandingKeepsTheSeatWhenItsRecordCannotBeRemoved(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
		Session: f.host.sessionName(endRig, endPolecat), Rig: endRig, Polecat: endPolecat, Gateway: "k8s",
		Branch: f.seatFields.Branch,
	}); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.sandboxExists = func(string, string) (bool, error) { return true, nil }
	f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
	f.host.removeSandboxRecord = func(string, string) error { return errors.New("registry is read-only") }
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}

	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end removed a seat whose record it could not drop")
	}
	if len(f.deleted) != 1 {
		t.Errorf("record deleter called %d times, want once", len(f.deleted))
	}
	if !dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory was removed, want it kept")
	}
	if want := "kept: its sandbox is deleted but its record could not be removed: registry is read-only"; !strings.Contains(logs.String(), want) {
		t.Errorf("log %q does not name %q", logs.String(), want)
	}
}

// An intent record that cannot be read is not "no facts": the seat is kept
// with the read's error and nothing is measured or removed.
func TestEndFinishedSandboxSeatKeepsASeatWithAnUnreadableSeatRecord(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.brokenRecord()
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	dirs := f.seatDirs()
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}) {
		t.Error("a seat whose intent record cannot be read was ended")
	}
	if !dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory was removed")
	}
	if len(f.gwAsked) != 0 {
		t.Errorf("gateway asked %v; want nothing asked", f.gwAsked)
	}
	if want := "kept: cannot read its intent record"; !strings.Contains(logs.String(), want) {
		t.Errorf("log %q does not name the read's error (%q)", logs.String(), want)
	}
}

// A polecat with a silent intent record is not a seat this town tracks:
// nothing is read from the gateway, nothing is removed, and the keep is logged.
func TestEndFinishedSandboxSeatWithASilentRecord(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	dirs := f.seatDirs()
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}) {
		t.Error("a seat with a silent record was ended")
	}
	if !dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory was removed")
	}
	if len(f.gwAsked) != 0 {
		t.Errorf("gateway asked %v; want nothing asked", f.gwAsked)
	}
	if !strings.Contains(logs.String(), "kept: its seat record is silent") {
		t.Errorf("log %q does not say the seat was kept", logs.String())
	}
}

// An unsafe rig or polecat name is refused before anything is read under it:
// no agent bead is read and no gateway is asked.
func TestEndFinishedSandboxSeatRefusesUnsafeNamesBeforeReading(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.host.openRecoveryBeads = func([]string) beads.Client {
		t.Error("an agent bead was read for an unsafe name")
		return f.agentDB
	}
	f.host.sandboxExists = func(gateway, name string) (bool, error) {
		t.Error("the gateway was asked for an unsafe name")
		return false, nil
	}
	finished := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	for _, name := range []string{"../agate", "a/agate", "", "."} {
		if f.host.endFinishedSandboxSeat(endRig, name, finished) {
			t.Errorf("a seat named %q was ended", name)
		}
	}
}

// The gateway's answer is measured under the seat's lock: while the question is
// asked, a sling's lock on the polecat is held, so the answer cannot go stale
// before the removal that acts on it.
func TestEndFinishedSandboxSeatMeasuresTheGatewayUnderTheSeatLock(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.seedSandboxBranch()
	lockPath := filepath.Join(f.town, endRig, ".runtime", "locks", "polecat-"+endPolecat+".lock")
	asked := 0
	f.host.sandboxExists = func(gateway, name string) (bool, error) {
		asked++
		other := flock.New(lockPath)
		locked, err := other.TryLock()
		if err != nil {
			t.Errorf("probing the seat lock: %v", err)
		}
		if locked {
			_ = other.Unlock()
			t.Error("the gateway was asked while the seat lock was free")
		}
		return false, nil
	}
	finished := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, finished) {
		t.Fatal("a finished seat was kept")
	}
	if asked != 1 {
		t.Fatalf("the gateway was asked %d times, want once", asked)
	}
}

// runSandboxSeatEnd turns the landing's record into the seat's end: the record
// for the landed head proves the landing, its absence is unlanded work, and a
// landing with no seat or no readable record ends nothing.
func TestRunSandboxSeatEndReadsTheLandingRecord(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	tests := []struct {
		name        string
		work        land.Work
		landings    func(t *testing.T) *land.LandingsFile
		wantCalled  bool
		wantLanded  bool
		wantLandedB string
	}{
		{
			name: "a recorded landing ends the seat",
			work: land.Work{BeadID: endBead, Head: head, Branch: endBranch, Worker: endPolecat},
			landings: func(t *testing.T) *land.LandingsFile {
				t.Helper()
				f := &land.LandingsFile{Path: filepath.Join(privateLandingsDir(t), "landings.jsonl")}
				if err := f.Append(land.LandingRecord{BeadID: endBead, Head: head, Branch: endBranch}); err != nil {
					t.Fatal(err)
				}
				return f
			},
			wantCalled: true, wantLanded: true, wantLandedB: endBranch,
		},
		{
			name: "a landing with no record is unlanded",
			work: land.Work{BeadID: endBead, Head: head, Branch: endBranch, Worker: endPolecat},
			landings: func(t *testing.T) *land.LandingsFile {
				t.Helper()
				return &land.LandingsFile{Path: filepath.Join(privateLandingsDir(t), "landings.jsonl")}
			},
			wantCalled: true, wantLanded: false, wantLandedB: endBranch,
		},
		{
			// The landing worker appends while the seat's end reads: a torn
			// line beside w's record must not hide the record.
			name: "a torn line beside the record still finds it",
			work: land.Work{BeadID: endBead, Head: head, Branch: endBranch, Worker: endPolecat},
			landings: func(t *testing.T) *land.LandingsFile {
				t.Helper()
				f := &land.LandingsFile{Path: filepath.Join(privateLandingsDir(t), "landings.jsonl")}
				if err := f.Append(land.LandingRecord{BeadID: endBead, Head: head, Branch: endBranch}); err != nil {
					t.Fatal(err)
				}
				tail, err := os.OpenFile(f.Path, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tail.Close() }()
				if _, err := tail.WriteString(`{"bead_id":"gt-other`); err != nil {
					t.Fatal(err)
				}
				return f
			},
			wantCalled: true, wantLanded: true, wantLandedB: endBranch,
		},
		{
			// No Worker is not a seat name, so the bead is asked for one. The
			// bead exists and its assignee is the crew actor, which names no
			// polecat seat: the landing ends nothing.
			name: "a landing whose bead names no seat",
			work: land.Work{BeadID: endBead, Head: head, Branch: endBranch},
			landings: func(t *testing.T) *land.LandingsFile {
				t.Helper()
				return &land.LandingsFile{Path: filepath.Join(privateLandingsDir(t), "landings.jsonl")}
			},
		},
		{
			name: "no landings file ends nothing",
			work: land.Work{BeadID: endBead, Head: head, Branch: endBranch, Worker: endPolecat},
		},
		{
			name: "a record that cannot be read ends nothing",
			work: land.Work{BeadID: endBead, Head: head, Branch: endBranch, Worker: endPolecat},
			landings: func(t *testing.T) *land.LandingsFile {
				t.Helper()
				return &land.LandingsFile{Path: privateLandingsDir(t)}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			type ended struct {
				rig, name string
				landing   sandboxSeatLanding
			}
			var got []ended
			var logs strings.Builder
			d := &Daemon{
				config: &Config{TownRoot: t.TempDir()},
				logger: log.New(&logs, "", 0),
				// The seatless landing's bead exists: its assignee is the crew
				// actor and its notes name no polecat branch, so it names no
				// seat.
				openWorkBeads: func([]string, time.Duration) workBeadReader {
					return workBeadStore{endBead: &beads.Issue{ID: endBead, Assignee: "town/crew/overseer"}}
				},
				endSandboxSeat: func(rig, name string, landing sandboxSeatLanding) bool {
					got = append(got, ended{rig, name, landing})
					return true
				},
			}
			var landings *land.LandingsFile
			if tt.landings != nil {
				landings = tt.landings(t)
			}
			d.runSandboxSeatEnd(endRig, landings, tt.work)

			if called := len(got) > 0; called != tt.wantCalled {
				t.Fatalf("seat end called = %v, want %v (%v)", called, tt.wantCalled, got)
			}
			// A bead id or a crew actor is never printed in the seat-name slot.
			for _, subject := range []string{endRig + "/" + endBead, endRig + "/town/crew/overseer"} {
				if strings.Contains(logs.String(), "sandbox seat end "+subject) {
					t.Errorf("log names %q as a seat: %q", subject, logs.String())
				}
			}
			if !tt.wantCalled {
				return
			}
			if got[0].rig != endRig || got[0].name != endPolecat {
				t.Errorf("ended %s/%s, want %s/%s", got[0].rig, got[0].name, endRig, endPolecat)
			}
			if got[0].landing.Landed != tt.wantLanded {
				t.Errorf("landed = %v, want %v", got[0].landing.Landed, tt.wantLanded)
			}
			if got[0].landing.Branch != tt.wantLandedB {
				t.Errorf("landing branch = %q, want %q", got[0].landing.Branch, tt.wantLandedB)
			}
			if got[0].landing.BeadID != tt.work.BeadID {
				t.Errorf("landing bead = %q, want %q", got[0].landing.BeadID, tt.work.BeadID)
			}
		})
	}
}

// seatEndCall is one seat the end was offered.
type seatEndCall struct {
	rig, name string
	landing   sandboxSeatLanding
}

// seatEndCalls returns a daemon that records every seat end it is offered and
// serves bead to the seat-end read, plus the call log it fills and the agent
// bead store an assignee-only seat is resolved from.
func seatEndCalls(t *testing.T, bead *beads.Issue, logs io.Writer) (*Daemon, *[]seatEndCall, *beadsfake.Fake) {
	t.Helper()
	var got []seatEndCall
	agents := beadsfake.New()
	d := &Daemon{
		config: &Config{TownRoot: t.TempDir()},
		logger: log.New(logs, "", 0),
		openWorkBeads: func([]string, time.Duration) workBeadReader {
			return workBeadStore{bead.ID: bead}
		},
		openRecoveryBeads: func([]string) beads.Client { return agents },
		endSandboxSeat: func(rig, name string, landing sandboxSeatLanding) bool {
			got = append(got, seatEndCall{rig, name, landing})
			return true
		},
	}
	return d, &got, agents
}

// seedSeatAgent writes seat name's intent record and agent bead, so a landing
// that names the seat only by the bead's assignee can resolve its branch.
func seedSeatAgent(t *testing.T, d *Daemon, agents *beadsfake.Fake, name string, fields beads.AgentFields) {
	t.Helper()
	id := beads.AgentBeadIDFor(constants.RolePolecat, endRig, name, d.config.TownRoot)
	if id == "" {
		t.Fatalf("no agent bead id for %s/%s", endRig, name)
	}
	fields.RoleType = constants.RolePolecat
	fields.Rig = endRig
	writeSeatRecord(t, d.config.TownRoot, name, fields)
	// The offer reads the hook from the intent record and the branch from the
	// sandbox record now, so it seeds both.
	if err := session.WriteSandboxRecord(d.config.TownRoot, session.SandboxRecord{
		Session: session.PolecatSessionName(session.DefaultPrefix, name),
		Rig:     endRig, Polecat: name, Gateway: "gw1", Branch: fields.Branch,
	}); err != nil {
		t.Fatal(err)
	}
	if fields.HookBead != "" {
		seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: name}
		if _, err := intent.Update(d.config.TownRoot, seat, func(r *intent.Record) error {
			r.WorkBead = fields.HookBead
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := agents.Create(beads.CreateOptions{
		ID: id, Title: id, Labels: []string{"gt:agent"}, Priority: -1,
		Description: seatAgentDescription(id, fields),
	}); err != nil {
		t.Fatal(err)
	}
}

// landingRecord writes one landing record for endBead and returns the file.
func landingRecord(t *testing.T, head, branch string) *land.LandingsFile {
	t.Helper()
	f := &land.LandingsFile{Path: filepath.Join(privateLandingsDir(t), "landings.jsonl")}
	if err := f.Append(land.LandingRecord{BeadID: endBead, Head: head, Branch: branch}); err != nil {
		t.Fatal(err)
	}
	return f
}

// A takeover lands crew/overseer/<bead>, so the landing's Worker is the crew
// actor and not a seat. The bead the takeover built names the seat that must
// be offered the end, and the crew actor is never named as one (gt-m1qf31).
func TestTakeoverSeatEndEndsTheBeadsSeatNotTheCrewActor(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const branch = "crew/overseer/" + endBead
	bead := &beads.Issue{ID: endBead, Assignee: endRig + "/polecats/ace",
		Notes: land.FormatReadyNote(land.Work{Branch: branch, Head: head, Target: "main", Worker: "town/crew/overseer"})}
	d, got, agents := seatEndCalls(t, bead, io.Discard)
	// The bead names ace only by its assignee, so the seat's own branch comes
	// from its agent bead: the crew branch would keep it forever.
	const aceBranch = "polecat/ace/" + endBead + "+x1"
	seedSeatAgent(t, d, agents, "ace", beads.AgentFields{HookBead: endBead, Branch: aceBranch})
	seedRecordWorkBeadFor(t, d.config.TownRoot, "ace", endBead)

	d.runSandboxSeatEnd(endRig, landingRecord(t, head, branch),
		land.Work{BeadID: endBead, Head: head, Branch: branch, Worker: "town/crew/overseer"})

	if len(*got) != 1 {
		t.Fatalf("seat ends offered = %+v, want only the bead's seat", *got)
	}
	if call := (*got)[0]; call.name != "ace" || call.rig != endRig {
		t.Errorf("ended %s/%s, want %s/ace", call.rig, call.name, endRig)
	}
	if call := (*got)[0]; call.landing.Branch != aceBranch {
		t.Errorf("ended ace on branch %q, want its own %q, never the crew branch", call.landing.Branch, aceBranch)
	}
	if call := (*got)[0]; call.landing.BeadID != endBead || !call.landing.Landed {
		t.Errorf("landing facts = %+v, want the bead's landed record", call.landing)
	}
}

// A crew submission that claims a polecat's bead writes the seat it took the
// bead from as a holder note, so the landed bead names that seat even though
// its assignee is now the crew actor. The seat is offered the end with the
// branch its agent bead records, just as the assignee would have been
// (gt-oiu5f7).
func TestTakeoverSeatEndOffersTheHolderNoteSeat(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const branch = "crew/owl/" + endBead
	const cheedoBranch = "polecat/cheedo/" + endBead + "+x1"
	bead := &beads.Issue{
		ID:       endBead,
		Assignee: "town/crew/owl",
		Notes: strings.Join([]string{
			land.FormatReadyNote(land.Work{Branch: branch, Head: head, Target: "main", Worker: "town/crew/owl"}),
			land.FormatHolderSeatNote(endRig + "/polecats/cheedo"),
		}, "\n\n"),
	}
	d, got, agents := seatEndCalls(t, bead, io.Discard)
	seedSeatAgent(t, d, agents, "cheedo", beads.AgentFields{HookBead: endBead, Branch: cheedoBranch})
	seedRecordWorkBeadFor(t, d.config.TownRoot, "cheedo", endBead)

	d.runSandboxSeatEnd(endRig, landingRecord(t, head, branch),
		land.Work{BeadID: endBead, Head: head, Branch: branch, Worker: "town/crew/owl"})

	if len(*got) != 1 {
		t.Fatalf("seat ends offered = %+v, want only the holder note's seat", *got)
	}
	call := (*got)[0]
	if call.name != "cheedo" || call.rig != endRig {
		t.Errorf("ended %s/%s, want %s/cheedo", call.rig, call.name, endRig)
	}
	if call.landing.Branch != cheedoBranch {
		t.Errorf("ended cheedo on branch %q, want the branch its agent bead records %q", call.landing.Branch, cheedoBranch)
	}
	if call.landing.BeadID != endBead || !call.landing.Landed {
		t.Errorf("landing facts = %+v, want the bead's landed record", call.landing)
	}
	if call.landing.AgentNotDone {
		t.Errorf("landing AgentNotDone = true, want false for a seat that still hooks the landed bead")
	}
}

// A holder note only names the address a seat assignment would name, so the
// seat it points at is offered the end only when that address is this rig's
// and its agent bead still names the landed bead: another rig's note names no
// seat here, and a re-hooked or unreadable agent bead is refused with the
// reason it gave (gt-bpwn45).
func TestTakeoverSeatEndDoesNotOfferAnUnfitHolder(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const branch = "crew/owl/" + endBead
	const cheedoBranch = "polecat/cheedo/" + endBead + "+x1"
	tests := []struct {
		name    string
		holder  string
		seed    func(t *testing.T, d *Daemon, agents *beadsfake.Fake)
		wantLog string
	}{
		// The note names another rig's seat whose name also resolves in this
		// rig, so only the note's rig keeps that seat from being offered.
		{"a holder of another rig", "otherrig/polecats/cheedo", func(t *testing.T, d *Daemon, agents *beadsfake.Fake) {
			seedSeatAgent(t, d, agents, "cheedo", beads.AgentFields{HookBead: endBead, Branch: cheedoBranch})
		}, "name no polecat seat"},
		{"a holder whose record hooks other work", endRig + "/polecats/cheedo", func(t *testing.T, d *Daemon, agents *beadsfake.Fake) {
			seedSeatAgent(t, d, agents, "cheedo", beads.AgentFields{HookBead: "gt-other1", Branch: "polecat/cheedo/gt-other1+x1"})
			seedRecordWorkBeadFor(t, d.config.TownRoot, "cheedo", "gt-other1")
		}, `its seat record hooks "gt-other1"`},
		{"a holder whose seat record cannot be read", endRig + "/polecats/cheedo", func(t *testing.T, d *Daemon, _ *beadsfake.Fake) {
			path := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: "cheedo"}.Path(d.config.TownRoot)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "cannot read its intent record"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			bead := &beads.Issue{
				ID:       endBead,
				Assignee: "town/crew/owl",
				Notes: strings.Join([]string{
					land.FormatReadyNote(land.Work{Branch: branch, Head: head, Target: "main", Worker: "town/crew/owl"}),
					land.FormatHolderSeatNote(tt.holder),
				}, "\n\n"),
			}
			d, got, agents := seatEndCalls(t, bead, &logs)
			tt.seed(t, d, agents)

			d.runSandboxSeatEnd(endRig, landingRecord(t, head, branch),
				land.Work{BeadID: endBead, Head: head, Branch: branch, Worker: "town/crew/owl"})

			if len(*got) != 0 {
				t.Errorf("a holder note naming %s was offered the end: %+v", tt.holder, *got)
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log = %q, want one line naming why the holder is not offered: %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// A seat that ran gt done has its hook cleared and its last source issue left
// behind, so an assignee-only name is also the seat that built the landed bead
// when the hook is empty and the last source issue is the bead. Any other
// empty-hook record names no seat of this bead, and the line says which fact
// refused it (gt-xb20n9).
func TestTakeoverSeatEndOffersASeatWhoseHookWasCleared(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const branch = "crew/overseer/" + endBead
	const aceBranch = "polecat/ace/" + endBead + "+x1"
	tests := []struct {
		name        string
		fields      beads.AgentFields
		wantOffered bool
		wantLog     string
		notDone     bool
		// recordWorkBead seeds the work bead the seat's record names, so a row
		// can test a hook the record still holds (gt-3wo8n6).
		recordWorkBead string
	}{
		{"a done seat with an empty hook is offered", beads.AgentFields{
			LastSourceIssue: endBead, AgentState: string(beads.AgentStateDone), Branch: aceBranch,
		}, true, "", false, ""},
		{"an empty hook on another bead's seat is not offered", beads.AgentFields{
			LastSourceIssue: "gt-other1", AgentState: string(beads.AgentStateDone), Branch: aceBranch,
		}, false, `last source issue is "gt-other1", not the landed bead`, false, ""},
		// The offer does not ask the gateway: a seat the bead has not marked
		// done is offered, flagged, and the end decides on its sandbox.
		{"an empty hook on a seat that is not done is still offered", beads.AgentFields{
			LastSourceIssue: endBead, AgentState: string(beads.AgentStateWorking), Branch: aceBranch,
		}, true, "", true, ""},
		{"a seat whose record still names the landed bead is offered as before", beads.AgentFields{
			HookBead: endBead, Branch: aceBranch,
		}, true, "", false, endBead},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			d, got, agents := seatEndCalls(t, &beads.Issue{ID: endBead, Assignee: endRig + "/polecats/ace"}, &logs)
			seedSeatAgent(t, d, agents, "ace", tt.fields)
			if tt.recordWorkBead != "" {
				seedRecordWorkBeadFor(t, d.config.TownRoot, "ace", tt.recordWorkBead)
			}

			d.runSandboxSeatEnd(endRig, landingRecord(t, head, branch),
				land.Work{BeadID: endBead, Head: head, Branch: branch, Worker: "town/crew/overseer"})

			if offered := len(*got) > 0; offered != tt.wantOffered {
				t.Fatalf("seat end offered = %v, want %v (%+v)", offered, tt.wantOffered, *got)
			}
			if !tt.wantOffered {
				if !strings.Contains(logs.String(), "not offered: ") || !strings.Contains(logs.String(), tt.wantLog) {
					t.Errorf("log = %q, want one line saying the seat is not offered, naming %q", logs.String(), tt.wantLog)
				}
				return
			}
			if call := (*got)[0]; call.name != "ace" || call.landing.Branch != aceBranch {
				t.Errorf("offered %s on branch %q, want ace on its own %q", call.name, call.landing.Branch, aceBranch)
			}
			if call := (*got)[0]; call.landing.AgentNotDone != tt.notDone {
				t.Errorf("landing AgentNotDone = %v, want %v: the end must know the offer rests on a sandbox marker", call.landing.AgentNotDone, tt.notDone)
			}
			if call := (*got)[0]; call.landing.BeadID != endBead || !call.landing.Landed {
				t.Errorf("landing facts = %+v, want the bead's landed record", call.landing)
			}
		})
	}
}

// An assignee-only seat is resolved from its agent bead, and only while that
// bead still hooks the landed bead: a seat re-slung to other work has a branch
// that is not this bead's work, so it is not offered the end (gt-m1qf31).
func TestTakeoverSeatEndDoesNotOfferASeatOnOtherWork(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const branch = "crew/overseer/" + endBead
	bead := &beads.Issue{ID: endBead, Assignee: endRig + "/polecats/ace"}
	d, got, agents := seatEndCalls(t, bead, io.Discard)
	seedSeatAgent(t, d, agents, "ace", beads.AgentFields{HookBead: "gt-other1", Branch: "polecat/ace/gt-other1+x1"})
	seedRecordWorkBeadFor(t, d.config.TownRoot, "ace", "gt-other1")

	d.runSandboxSeatEnd(endRig, landingRecord(t, head, branch),
		land.Work{BeadID: endBead, Head: head, Branch: branch, Worker: "town/crew/overseer"})

	if len(*got) != 0 {
		t.Errorf("a seat hooked to other work was offered the end: %+v", *got)
	}
}

// A landing with no bead cannot name a seat: the resolution ends nothing and
// says so once, instead of reading a bead it was never given (gt-m1qf31).
func TestTakeoverSeatEndWithoutABeadOffersNothing(t *testing.T) {
	t.Parallel()
	var logs strings.Builder
	reads := 0
	d := &Daemon{
		config: &Config{TownRoot: t.TempDir()},
		logger: log.New(&logs, "", 0),
		openWorkBeads: func([]string, time.Duration) workBeadReader {
			reads++
			return workBeadStore{}
		},
		endSandboxSeat: func(string, string, sandboxSeatLanding) bool {
			t.Error("a landing with no bead offered a seat end")
			return false
		},
	}
	d.runSandboxSeatEnd(endRig, nil, land.Work{Head: "head", Branch: "crew/overseer/" + endBead, Worker: "town/crew/overseer"})

	if reads != 0 {
		t.Errorf("the bead was read %d times for a landing with no bead", reads)
	}
	if !strings.Contains(logs.String(), "the landing names no bead") {
		t.Errorf("log = %q, want one line saying the landing names no bead", logs.String())
	}
}

// An assignee-only seat whose intent record or sandbox record cannot show its
// own branch is not offered, and the line says which read or which fact refused
// it (gt-m1qf31).
func TestTakeoverSeatEndDoesNotOfferWhatItsSeatCannotShow(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const branch = "crew/overseer/" + endBead
	tests := []struct {
		name    string
		seed    func(t *testing.T, d *Daemon, agents *beadsfake.Fake)
		wantLog string
	}{
		{"unreadable seat record", func(t *testing.T, d *Daemon, _ *beadsfake.Fake) {
			path := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: "ace"}.Path(d.config.TownRoot)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "cannot read its intent record"},
		{"a silent record", func(*testing.T, *Daemon, *beadsfake.Fake) {}, "its seat record is silent"},
		{"a sandbox record that names no branch", func(t *testing.T, d *Daemon, agents *beadsfake.Fake) {
			seedSeatAgent(t, d, agents, "ace", beads.AgentFields{HookBead: endBead})
			seedRecordWorkBeadFor(t, d.config.TownRoot, "ace", endBead)
		}, "records no branch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			d, got, agents := seatEndCalls(t, &beads.Issue{ID: endBead, Assignee: endRig + "/polecats/ace"}, &logs)
			tt.seed(t, d, agents)

			d.runSandboxSeatEnd(endRig, landingRecord(t, head, branch),
				land.Work{BeadID: endBead, Head: head, Branch: branch, Worker: "town/crew/overseer"})

			if len(*got) != 0 {
				t.Errorf("a seat its agent bead cannot show was offered the end: %+v", *got)
			}
			if !strings.Contains(logs.String(), "not offered: ") || !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log = %q, want one line saying the seat is not offered, naming %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// Every polecat branch a rework's READY TO LAND blocks name is a seat the
// landing built on, and a name that is not one path segment is skipped. A bead
// that names no seat ends nothing and says so once (gt-m1qf31).
func TestTakeoverSeatEndOffersEveryNoteSeat(t *testing.T) {
	t.Parallel()
	const branch = "crew/overseer/" + endBead
	ready := func(b, head string) string {
		return land.FormatReadyNote(land.Work{Branch: b, Head: head, Target: "main", Worker: "town/crew/overseer"})
	}
	notes := strings.Join([]string{
		ready("polecat/ace/"+endBead, "aaa"),
		ready("polecat/dementus/"+endBead, "bbb"),
		ready("polecat/../"+endBead, "ccc"),
	}, "\n\n")
	bead := &beads.Issue{ID: endBead, Assignee: "town/crew/overseer", Notes: notes}
	d, got, _ := seatEndCalls(t, bead, io.Discard)

	d.runSandboxSeatEnd(endRig, landingRecord(t, "head", branch),
		land.Work{BeadID: endBead, Head: "head", Branch: branch, Worker: "town/crew/overseer"})

	want := map[string]string{
		"ace":      "polecat/ace/" + endBead,
		"dementus": "polecat/dementus/" + endBead,
	}
	if len(*got) != len(want) {
		t.Fatalf("seat ends offered = %+v, want %v", *got, want)
	}
	for _, call := range *got {
		if call.landing.Branch != want[call.name] {
			t.Errorf("%s ended with branch %q, want %q", call.name, call.landing.Branch, want[call.name])
		}
	}

	var logs strings.Builder
	d, got, _ = seatEndCalls(t, &beads.Issue{ID: endBead, Notes: ready(branch, "head")}, &logs)
	d.runSandboxSeatEnd(endRig, landingRecord(t, "head", branch),
		land.Work{BeadID: endBead, Head: "head", Branch: branch, Worker: "town/crew/overseer"})
	if len(*got) != 0 {
		t.Errorf("a bead naming no seat ended %+v", *got)
	}
	log := strings.TrimSpace(logs.String())
	if lines := strings.Count(log, "\n") + 1; log == "" || !strings.Contains(log, "kept: ") || lines != 1 {
		t.Errorf("log = %q, want one line saying the bead names no seat", logs.String())
	}
}

// A polecat's own landing ends that seat as before, without reading the bead,
// and no line names the crew actor as a polecat (gt-m1qf31).
func TestTakeoverSeatEndLeavesAPolecatLandingUnchanged(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const branch = "polecat/agate/" + endBead
	var logs strings.Builder
	reads := 0
	d := &Daemon{
		config: &Config{TownRoot: t.TempDir()},
		logger: log.New(&logs, "", 0),
		openWorkBeads: func([]string, time.Duration) workBeadReader {
			reads++
			return workBeadStore{}
		},
	}
	var got []seatEndCall
	d.endSandboxSeat = func(rig, name string, landing sandboxSeatLanding) bool {
		got = append(got, seatEndCall{rig, name, landing})
		return true
	}
	d.runSandboxSeatEnd(endRig, landingRecord(t, head, branch),
		land.Work{BeadID: endBead, Head: head, Branch: branch, Worker: endPolecat})

	if reads != 0 {
		t.Errorf("the bead was read %d times for a polecat landing, want none", reads)
	}
	if len(got) != 1 || got[0].name != endPolecat || got[0].landing.Branch != branch {
		t.Errorf("seat ends offered = %+v, want only %s on %s", got, endPolecat, branch)
	}
	if strings.Contains(logs.String(), "town/crew/overseer") || strings.Contains(logs.String(), "not a single path segment") {
		t.Errorf("log names a crew actor as a polecat: %q", logs.String())
	}
}

// A takeover's seats are ended only on facts the end can read: a bead or
// landing record it cannot read, and a bead that names no seat, end nothing and
// say why in one line (gt-m1qf31).
func TestTakeoverSeatEndEndsNothingItCannotProve(t *testing.T) {
	t.Parallel()
	const branch = "crew/overseer/" + endBead
	seated := &beads.Issue{ID: endBead, Assignee: endRig + "/polecats/ace"}
	tests := []struct {
		name     string
		reader   workBeadReader
		landings *land.LandingsFile
		wantLog  string
	}{
		{"no bead reader", nil, nil, "no bead reader is wired"},
		{"unreadable bead", unreadableBeads{}, nil, "reading the bead"},
		{"bead not found", quietReader{}, nil, "is not found"},
		{"no landing record", workBeadStore{endBead: seated}, nil, "no landing record to read"},
		{"unreadable landing record", workBeadStore{endBead: seated},
			&land.LandingsFile{Path: privateLandingsDir(t)}, "cannot read the landing record"},
		{"bead names no seat", workBeadStore{}, landingRecord(t, "head", branch), "name no polecat seat"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			var got []seatEndCall
			d := &Daemon{
				config: &Config{TownRoot: t.TempDir()},
				logger: log.New(&logs, "", 0),
				openWorkBeads: func([]string, time.Duration) workBeadReader {
					return tt.reader
				},
				endSandboxSeat: func(rig, name string, landing sandboxSeatLanding) bool {
					got = append(got, seatEndCall{rig, name, landing})
					return true
				},
			}
			d.runSandboxSeatEnd(endRig, tt.landings,
				land.Work{BeadID: endBead, Head: "head", Branch: branch, Worker: "town/crew/overseer"})
			if len(got) != 0 {
				t.Errorf("a refusal ended %+v", got)
			}
			if !strings.Contains(logs.String(), "kept: ") || !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log = %q, want one kept line naming %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// landingSeats tells its caller which refusal it gave: a bead that names no
// polecat seat is its own error type, so a bead read that failed is never read
// as a bead with no seat (gt-6h7gft).
func TestLandingSeatsTellsNoSeatFromAFailedRead(t *testing.T) {
	t.Parallel()
	const noSeatText = `its assignee "town/crew/owl", its READY TO LAND blocks and its holder notes name no polecat seat`
	seated := &beads.Issue{ID: endBead, Assignee: "town/crew/owl"}
	tests := []struct {
		name       string
		reader     workBeadReader
		wantNoSeat bool
	}{
		{"bead names no seat", workBeadStore{endBead: seated}, true},
		{"reader error", unreadableBeads{}, false},
		{"bead not found", quietReader{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := landingSeats(tt.reader, endRig, endBead)
			if err == nil {
				t.Fatalf("landingSeats returned no error")
			}
			var noSeat noLandingSeatError
			if got := errors.As(err, &noSeat); got != tt.wantNoSeat {
				t.Fatalf("errors.As(err, *noLandingSeatError) = %v, want %v (err: %v)", got, tt.wantNoSeat, err)
			}
			if tt.wantNoSeat && err.Error() != noSeatText {
				t.Errorf("error = %q, want the text it had before: %q", err.Error(), noSeatText)
			}
		})
	}
}

// The branch-mismatch keep reason has one named prefix: keepReason builds it
// from seatWorksKeepPrefix rather than a copy of the text, and the text stays
// what the kept records already hold (gt-3ynei5).
func TestKeepReasonBranchMismatchUsesTheSeatWorksPrefix(t *testing.T) {
	t.Parallel()
	end := sandboxSeatEnd{
		SandboxSeat: true, SandboxGone: true, Landed: true, Retired: true,
		Branch:        "polecat/capable/gt-new1+m1",
		LandedBranch:  "polecat/capable/gt-old1+m2",
		CleanupStatus: polecat.CleanupClean,
	}
	const want = "the seat works polecat/capable/gt-new1+m1, not the landed polecat/capable/gt-old1+m2"
	why := end.keepReason()
	if why != want {
		t.Fatalf("keepReason = %q, want %q", why, want)
	}
	if !strings.HasPrefix(why, seatWorksKeepPrefix) {
		t.Errorf("keepReason = %q, want it to start with seatWorksKeepPrefix %q", why, seatWorksKeepPrefix)
	}
}

// The reasons below are pinned: each one names the fact that kept the seat, so
// an operator reading the daemon log knows which measurement to look at.
func TestSandboxSeatEndKeepReasons(t *testing.T) {
	t.Parallel()
	finished := sandboxSeatEnd{
		SandboxSeat: true, SandboxGone: true, Landed: true, Retired: true,
		Branch: endBranch, LandedBranch: endBranch, CleanupStatus: polecat.CleanupClean,
	}
	if why := finished.keepReason(); why != "" {
		t.Fatalf("a finished seat was kept: %s", why)
	}
	tests := []struct {
		name  string
		mut   func(*sandboxSeatEnd)
		want  string
		empty bool
	}{
		{"host seat", func(e *sandboxSeatEnd) { e.SandboxSeat = false }, "not a sandbox seat", false},
		{"sandbox live", func(e *sandboxSeatEnd) { e.SandboxGone = false }, "the gateway has not confirmed", false},
		{"unlanded", func(e *sandboxSeatEnd) { e.Landed = false }, "unlanded", false},
		{"unpushed", func(e *sandboxSeatEnd) { e.CleanupStatus = polecat.CleanupUnpushed }, "has_unpushed", false},
		{"uncommitted", func(e *sandboxSeatEnd) { e.CleanupStatus = polecat.CleanupUncommitted }, "has_uncommitted", false},
		{"missing status", func(e *sandboxSeatEnd) { e.CleanupStatus = "" }, "<missing>", false},
		{"rules ask pending", func(e *sandboxSeatEnd) { e.RulesPending = true }, "jev_rules has not yet asked about this submission", false},
		// The may-go baseline beside it: the seat is landed, clean and retired,
		// and only an outstanding rules ask holds it.
		{"the rules ask answered, so the seat may go", func(e *sandboxSeatEnd) { e.RulesPending = false }, "", true},
		{"unlanded with the rules ask pending", func(e *sandboxSeatEnd) { e.Landed = false; e.RulesPending = true }, "unlanded", false},
		{"unpushed with the rules ask pending", func(e *sandboxSeatEnd) { e.CleanupStatus = polecat.CleanupUnpushed; e.RulesPending = true }, "has_unpushed", false},
		{"hook set", func(e *sandboxSeatEnd) { e.HookBead = endBead }, "hook_bead=" + endBead, false},
		{"another branch", func(e *sandboxSeatEnd) { e.Branch = "polecat/agate/gt-other+x1" }, "not the landed", false},
		{"seat branch unrecorded", func(e *sandboxSeatEnd) { e.Branch = "" }, "branch=<missing>", false},
		{"landed branch unrecorded", func(e *sandboxSeatEnd) { e.LandedBranch = "  " }, "landed_branch=<missing>", false},
		{"still wanted", func(e *sandboxSeatEnd) { e.Retired = false }, "does not say stop", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := finished
			tt.mut(&e)
			why := e.keepReason()
			if tt.empty {
				if why != "" {
					t.Errorf("keepReason = %q, want the seat to go", why)
				}
				return
			}
			if !strings.Contains(why, tt.want) {
				t.Errorf("keepReason = %q, want it to name %q", why, tt.want)
			}
		})
	}
}

// The rules ask is measured: the seat keeps its host directories while the
// jev_rules patrol is on, the submission is inside the one-hour window, and the
// battery's cursor has not reached that submission. Every way of not knowing —
// the patrol off, no cursor, an unreadable cursor, no submission stamp —
// leaves the seat to the other facts (gt-381oj). The cursor is read through
// the daemon's seam, so the unreadable path is one a test can drive, and it
// must say so: an unreadable cursor never looks like a clean one.
func TestSandboxSeatEndRulesPending(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	submitted := now.Add(-10 * time.Minute)
	at := func(t time.Time) (time.Time, bool, error) { return t, true, nil }
	tests := []struct {
		name        string
		patrol      bool
		submitted   time.Time
		cursor      func() (time.Time, bool, error)
		wantPending bool
		// wantLog is the one line an unreadable cursor must leave; empty means
		// the measurement must say nothing at all.
		wantLog string
	}{
		{
			name: "a cursor before the submission is pending", patrol: true, submitted: submitted,
			cursor: func() (time.Time, bool, error) { return at(submitted.Add(-5 * time.Minute)) }, wantPending: true,
		},
		{
			name: "a cursor past the submission is not pending", patrol: true, submitted: submitted,
			cursor: func() (time.Time, bool, error) { return at(submitted.Add(time.Minute)) },
		},
		{
			name: "a submission past the window is not pending", patrol: true,
			submitted: now.Add(-rulesPendingWindow - time.Minute),
			cursor:    func() (time.Time, bool, error) { return at(now.Add(-rulesPendingWindow - 5*time.Minute)) },
		},
		{
			name: "a future submission is clamped to now and is pending", patrol: true,
			submitted:   now.Add(2 * time.Hour),
			cursor:      func() (time.Time, bool, error) { return at(now.Add(-5 * time.Minute)) },
			wantPending: true,
		},
		{
			name: "a town with the patrol off is not pending", submitted: submitted,
			cursor: func() (time.Time, bool, error) { return at(submitted.Add(-5 * time.Minute)) },
		},
		{
			name: "a cursor that cannot be read is not pending and says so", patrol: true, submitted: submitted,
			cursor: func() (time.Time, bool, error) {
				return time.Time{}, false, errors.New("jev_rules cursor: bad checksum")
			},
			wantLog: "jev_rules cursor unreadable: jev_rules cursor: bad checksum; the seat is not held for rules",
		},
		{
			name: "a cursor never written is not pending and says nothing", patrol: true, submitted: submitted,
			cursor: func() (time.Time, bool, error) { return time.Time{}, false, nil },
		},
		{
			name: "a submission with no stamp is not pending", patrol: true,
			cursor: func() (time.Time, bool, error) { return at(submitted.Add(-5 * time.Minute)) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seedAgent()
			f.retire(intent.DesiredStop)
			f.agentDB.Seed(beads.Issue{ID: endBead, Title: "seat"})
			var logs strings.Builder
			d := f.host.d
			d.logger = log.New(&logs, "", 0)
			d.clock = clockwork.NewFakeClockAt(now)
			if tt.patrol {
				d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					JevRules: &JevRulesConfig{Enabled: true},
				}}
			}
			d.rulesCursorAt = func(path string) (time.Time, bool, error) {
				if want := jevrules.CursorPath(f.town); path != want {
					t.Errorf("cursor read at %q, want the rules battery's %q", path, want)
				}
				return tt.cursor()
			}
			landing := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Submitted: tt.submitted, Landed: true}

			end, unmeasured := f.host.measureSandboxSeatEnd(endRig, endPolecat, landing)

			if unmeasured != "" {
				t.Fatalf("the seat was left unmeasured: %s", unmeasured)
			}
			if end.RulesPending != tt.wantPending {
				t.Errorf("RulesPending = %v, want %v", end.RulesPending, tt.wantPending)
			}
			if tt.wantLog != "" {
				if got := logs.String(); !strings.Contains(got, endRig+"/"+endPolecat) || !strings.Contains(got, tt.wantLog) {
					t.Errorf("log %q does not carry the seat and %q", got, tt.wantLog)
				}
				return
			}
			if got := logs.String(); got != "" {
				t.Errorf("log = %q, want nothing said", got)
			}
		})
	}
}

// A removal that deleted some of the seat's directories and then failed is not
// a kept seat: the log says the removal was partial, so an operator is not sent
// looking for a seat that is half gone.
func TestEndFinishedSandboxSeatLogsAPartialRemovalAsSuch(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.seedSandboxBranch()
	f.removeErr = errors.New("removing /town/gastown/polecats/agate: permission denied")
	f.removeDeleted = true

	finished := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, finished) {
		t.Error("a removal that failed was reported as a finished seat")
	}
	got := logs.String()
	if !strings.Contains(got, "partly removed") {
		t.Errorf("log %q does not say the removal was partial", got)
	}
	if strings.Contains(got, "kept:") {
		t.Errorf("log %q calls a seat whose directories were partly deleted kept", got)
	}
}

// The seat's end the daemon builds for itself, with no injected end, is the
// production path: the facts come from the seat's agent bead and the gateway
// seam, and the removal is polecat's own. Nothing here replaces the step.
func TestSandboxSeatEnderDefaultPathEndsTheSeat(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	f.seedSandboxBranch()
	const head = "0123456789abcdef"
	landings := &land.LandingsFile{Path: filepath.Join(privateLandingsDir(t), "landings.jsonl")}
	if err := landings.Append(land.LandingRecord{BeadID: endBead, Head: head, Branch: endBranch}); err != nil {
		t.Fatal(err)
	}

	d := f.host.d
	d.sandboxExists = f.host.sandboxExists
	d.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
	d.endSandboxSeat = nil
	d.runSandboxSeatEnd(endRig, landings, land.Work{BeadID: endBead, Head: head, Branch: endBranch, Worker: endPolecat})

	if dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory the daemon's own end removes is still there")
	}
	if dirExists(t, dirs.PromptFile) {
		t.Error("the prompt file the daemon's own end removes is still there")
	}
	if len(f.gwAsked) != 1 {
		t.Errorf("gateway asked %v, want one question", f.gwAsked)
	}
}

// A takeover lands a crew branch, and the seat that built the bead has run gt
// done: its hook is cleared and its last source issue is the landed bead, so no
// READY TO LAND block of its own names it. The bead's assignee is the only name
// it has left, and the end must take it through the real keepReason to the
// removal of its host directories - whether the agent bead reached "done" or
// its sandbox reports its ended marker, which the end reads itself. The other
// facts keepReason and the end read still keep a seat that is not finished
// (gt-xb20n9).
func TestTakeoverSeatEndEndsADoneSeatWithNoReadyBlock(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const branch = "crew/overseer/" + endBead
	work := land.Work{BeadID: endBead, Head: head, Branch: branch, Worker: "town/crew/overseer"}
	tests := []struct {
		name       string
		state      string
		hook       string
		lastSource string
		held       bool
		errored    bool
		marker     bool
		wantGone   bool
		wantLog    string
		// recordWorkBead seeds the work bead the seat's intent record names, so a
		// row can test the hook the record holds.
		recordWorkBead string
		// recordTurn seeds the turn state the seat's intent record holds.
		recordTurn string
	}{
		{
			name:  "a done seat with no READY block is ended",
			state: string(beads.AgentStateDone), lastSource: endBead,
			wantGone: true, wantLog: "removed its host directories: the seat is finished",
		},
		{
			// The ended-marker branch of the rule: the agent bead has not
			// reached "done", but its sandbox reports that its seat ended.
			name:  "a seat whose sandbox reports ended with the agent bead not yet done is ended",
			state: string(beads.AgentStateWorking), lastSource: endBead,
			held: true, marker: true,
			wantGone: true, wantLog: "deleted its held sandbox at the landing, not at the next patrol tick",
		},
		{
			// The offer lets a not-done seat through, and the end's own marker
			// read is what keeps one whose sandbox has not ended.
			name:  "a seat whose sandbox has not ended is kept",
			state: string(beads.AgentStateWorking), lastSource: endBead,
			held:    true,
			wantLog: "kept: its ended marker is not set",
		},
		{
			// The offer lets a not-done seat through, and only a held sandbox's
			// ended marker shows it finished: with no sandbox, or one in a
			// terminal failure, nothing does, and the seat is kept.
			name:  "a working seat whose sandbox the gateway no longer has is kept",
			state: string(beads.AgentStateWorking), lastSource: endBead,
			wantLog: "kept: its seat record is not done",
		},
		{
			name:  "a working seat whose sandbox is in a terminal failure is kept",
			state: string(beads.AgentStateWorking), lastSource: endBead,
			held: true, errored: true,
			wantLog: "kept: its seat record is not done",
		},
		{
			// Offered as before, and kept by keepReason's own hook rule: an
			// offer is not a removal. The record names the hook; the agent bead
			// only names the seat the offer resolves.
			name:  "a seat that still hooks the landed bead is offered and kept by the hook",
			state: string(beads.AgentStateWorking), hook: endBead, recordWorkBead: endBead,
			recordTurn: string(beads.AgentStateStuck),
			wantLog:    "kept: hook_bead=" + endBead + " is still set",
		},
		{
			name:  "a seat whose record hooks another bead is not offered",
			state: string(beads.AgentStateDone), hook: "gt-other1", lastSource: endBead,
			recordWorkBead: "gt-other1",
			wantLog:        `not offered: its seat record hooks "gt-other1"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seatFields.AgentState = tt.state
			f.seatFields.HookBead = tt.hook
			f.seatFields.LastSourceIssue = tt.lastSource
			f.seedAgent()
			f.retire(intent.DesiredStop)
			if tt.recordWorkBead != "" {
				seedRecordWorkBead(t, f.town, tt.recordWorkBead)
			}
			if tt.recordTurn != "" {
				writeSeatRecordFacts(t, f.town, endRig, endPolecat, f.seatFields, tt.recordTurn)
			}
			dirs := f.seatDirs()
			f.seedSandboxBranch()
			if tt.held {
				sessionName := f.host.sessionName(endRig, endPolecat)
				if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
					Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "k8s",
					Branch: f.seatFields.Branch,
				}); err != nil {
					t.Fatal(err)
				}
				f.host.sandboxExists = func(string, string) (bool, error) { return true, nil }
			}
			f.host.sandboxEndedMarker = func(string, string) (bool, error) { return tt.marker, nil }
			if tt.errored {
				f.host.sandboxStatus = func(_, name string) (sandbox.Status, error) {
					return sandbox.Status{Name: name, Phase: "Error"}, nil
				}
			}
			var logs strings.Builder
			d := f.host.d
			d.logger = log.New(&logs, "", 0)
			d.openWorkBeads = func([]string, time.Duration) workBeadReader {
				// The seat's own notes carry no READY TO LAND block: only the
				// bead's assignee names it.
				return workBeadStore{endBead: &beads.Issue{ID: endBead, Assignee: endRig + "/polecats/" + endPolecat}}
			}
			d.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
			// The production end step over the harness's agent-bead and gateway
			// seams: the harness answers the ended marker, which a unit test
			// must not put to a real gateway.
			d.endSandboxSeat = f.host.endFinishedSandboxSeat

			d.runSandboxSeatEnd(endRig, landingRecord(t, head, branch), work)

			if gone := !dirExists(t, dirs.PolecatDir); gone != tt.wantGone {
				t.Errorf("seat directory removed = %v, want %v\nlog:\n%s", gone, tt.wantGone, logs.String())
			}
			if gone := !dirExists(t, dirs.PromptFile); gone != tt.wantGone {
				t.Errorf("prompt file removed = %v, want %v", gone, tt.wantGone)
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log =\n%s\nwant it to carry %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// A seat the landed bead names can hold another bead by the time the takeover
// lands: the polecat name was re-slung after it submitted this bead, so its
// agent bead hooks another open bead and records that bead's branch. Its own
// READY block still names it, so the landing offers it the end, and the real
// keepReason must keep it - hook_bead is still set - leaving its host
// directories where they are and the sandbox that holds the only copy of its
// outbox undeleted. The control row is the same seat clean and done with its
// hook cleared by gt done: the same landing offers it and the end removes it
// (gt-1a1vbu).
func TestTakeoverSeatEndKeepsAReusedSeat(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const branch = "crew/overseer/" + endBead
	const otherBranch = "polecat/" + endPolecat + "/gt-other1+x1"
	tests := []struct {
		name     string
		seat     func(*seatEndFake)
		wantGone bool
		wantLog  string
		// wantCopied is how often the seat's outbox is copied out before the
		// end decides: a moved-on seat's outbox belongs to its new run and is
		// left alone (gt-wipy7q).
		wantCopied int
		// recordWorkBead seeds the work bead the seat's intent record names, so
		// the end's hook keep comes from the record, as it does for a re-slung
		// seat whose record names the new sling.
		recordWorkBead string
	}{
		{
			name: "a seat re-slung to another bead keeps its dirs and outbox",
			seat: func(f *seatEndFake) {
				f.seatFields.HookBead = "gt-other1"
				f.seatFields.Branch = otherBranch
				f.seatFields.AgentState = string(beads.AgentStateWorking)
			},
			recordWorkBead: "gt-other1",
			wantLog:        "kept: hook_bead=gt-other1 is still set",
			// Its outbox belongs to the run that works gt-other1, so this
			// landing neither copies nor applies it (gt-wipy7q).
			wantCopied: 0,
		},
		{
			name: "the same seat clean and done with no hook is removed",
			seat: func(f *seatEndFake) {
				f.seatFields.LastSourceIssue = endBead
				f.seatFields.AgentState = string(beads.AgentStateDone)
			},
			wantGone:   true,
			wantLog:    "removed its host directories: the seat is finished",
			wantCopied: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			tt.seat(f)
			f.seedAgent()
			f.retire(intent.DesiredStop)
			if tt.recordWorkBead != "" {
				seedRecordWorkBead(t, f.town, tt.recordWorkBead)
			}
			dirs := f.seatDirs()
			// The seat's sandbox is still there, holding the only copy of what
			// it wrote, and is in a terminal failure the end deletes only once
			// every guard lets the seat go.
			sessionName := f.host.sessionName(endRig, endPolecat)
			if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
				Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "gw1",
				Branch: f.seatFields.Branch,
			}); err != nil {
				t.Fatal(err)
			}
			f.host.sandboxExists = func(string, string) (bool, error) { return true, nil }
			f.host.sandboxStatus = func(_, name string) (sandbox.Status, error) {
				return sandbox.Status{Name: name, Phase: "Error"}, nil
			}
			copied := 0
			f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error {
				copied++
				return nil
			}
			var logs strings.Builder
			d := f.host.d
			d.logger = log.New(&logs, "", 0)
			d.openWorkBeads = func([]string, time.Duration) workBeadReader {
				// The seat's own submission left this READY block on the bead
				// before the re-sling, so the offer names the seat even though
				// its agent bead now hooks other work.
				return workBeadStore{endBead: &beads.Issue{
					ID: endBead, Assignee: endRig + "/polecats/" + endPolecat,
					Notes: land.FormatReadyNote(land.Work{
						Branch: endBranch, Head: head, Target: "main", Worker: endRig + "/polecats/" + endPolecat,
					}),
				}}
			}
			d.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
			// The production end step over the harness's agent-bead and gateway
			// seams: the offer runs into the real keepReason.
			d.endSandboxSeat = f.host.endFinishedSandboxSeat

			d.runSandboxSeatEnd(endRig, landingRecord(t, head, branch),
				land.Work{BeadID: endBead, Head: head, Branch: branch, Worker: "town/crew/overseer"})

			if copied != tt.wantCopied {
				t.Errorf("its outbox was copied out %d times, want %d: %s", copied, tt.wantCopied, logs.String())
			}
			if gone := !dirExists(t, dirs.PolecatDir); gone != tt.wantGone {
				t.Errorf("seat directory removed = %v, want %v\nlog:\n%s", gone, tt.wantGone, logs.String())
			}
			if gone := !dirExists(t, dirs.PromptFile); gone != tt.wantGone {
				t.Errorf("prompt file removed = %v, want %v", gone, tt.wantGone)
			}
			if !tt.wantGone && len(f.deleted) != 0 {
				t.Errorf("its sandbox, where its outbox lives, was deleted %v, want it kept", f.deleted)
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log =\n%s\nwant it to carry %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// A seat that ran gt done on the bead the takeover lands did not always leave
// its work safe: its agent bead is done, its hook is empty and its last source
// issue is the landed bead, but its cleanup status says the worktree still
// holds uncommitted or unpushed work. The landing offers it through the bead's
// assignee, and the real keepReason must keep it with the cleanup_status
// reason, leaving its host directories - the only host copy of that work -
// where they are (gt-123qat).
func TestTakeoverSeatEndKeepsAnUncommittedOrUnpushedDoneSeat(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const branch = "crew/overseer/" + endBead
	tests := []struct {
		name    string
		cleanup polecat.CleanupStatus
		wantLog string
	}{
		{
			name:    "a done seat with uncommitted work keeps its dirs",
			cleanup: polecat.CleanupUncommitted,
			wantLog: "kept: cleanup_status=has_uncommitted",
		},
		{
			name:    "a done seat with unpushed work keeps its dirs",
			cleanup: polecat.CleanupUnpushed,
			wantLog: "kept: cleanup_status=has_unpushed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			// gt done left the hook empty and the landed bead as the seat's last
			// source issue; the cleanup status is the one fact that still says
			// its work is not safe to drop from the host.
			f.seatFields.AgentState = string(beads.AgentStateDone)
			f.seatFields.LastSourceIssue = endBead
			f.seatFields.CleanupStatus = string(tt.cleanup)
			f.seedAgent()
			f.seedSandboxBranch()
			f.retire(intent.DesiredStop)
			dirs := f.seatDirs()
			var logs strings.Builder
			d := f.host.d
			d.logger = log.New(&logs, "", 0)
			d.openWorkBeads = func([]string, time.Duration) workBeadReader {
				return workBeadStore{endBead: &beads.Issue{ID: endBead, Assignee: endRig + "/polecats/" + endPolecat}}
			}
			d.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
			// The production end step over the harness's agent-bead and gateway
			// seams: the offer runs into the real keepReason.
			d.endSandboxSeat = f.host.endFinishedSandboxSeat

			d.runSandboxSeatEnd(endRig, landingRecord(t, head, branch),
				land.Work{BeadID: endBead, Head: head, Branch: branch, Worker: "town/crew/overseer"})

			if !dirExists(t, dirs.PolecatDir) {
				t.Errorf("seat directory removed, want it kept\nlog:\n%s", logs.String())
			}
			if !dirExists(t, dirs.PromptFile) {
				t.Error("prompt file removed, want it kept")
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log =\n%s\nwant it to carry %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// A landed, clean seat whose agent bead says push_failed is removed: the seat
// end no longer reads that field (gt-rko6l6).
func TestAgentBeadRetireSeatEndIgnoresPushFailed(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seatFields.PushFailed = true
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.seedSandboxBranch()

	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, keptSeatLanding()) {
		t.Fatal("a landed, clean seat whose bead says push_failed was kept")
	}
}

// TestSandboxSeatEndHostWiresTheUsageRecordStore: the host the daemon's own
// seat end runs on carries the town's usage_records store, so a seat's record
// is filed as a row beside its file and never as a file alone.
func TestSandboxSeatEndHostWiresTheUsageRecordStore(t *testing.T) {
	t.Parallel()
	store := beadsfake.New()
	d := &Daemon{
		config:           &Config{TownRoot: t.TempDir()},
		logger:           log.New(io.Discard, "", 0),
		openUsageRecords: func() usageRecordStore { return store },
	}
	if got := d.sandboxSeatEndHost().seatUsage.store; got != store {
		t.Errorf("the seat-end host's usage_records store = %v, want the daemon's store %v", got, store)
	}
}

// A seat the daemon ends through its own path keeps its host directories while
// the rules battery has not asked about its submission, and the same seat goes
// once the cursor has passed that submission (gt-381oj).
func TestSandboxSeatEnderDefaultPathKeepsASeatUntilTheRulesAsk(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	f.seedSandboxBranch()
	const head = "0123456789abcdef"
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	submitted := now.Add(-10 * time.Minute)

	d := f.host.d
	d.clock = clockwork.NewFakeClockAt(now)
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		JevRules: &JevRulesConfig{Enabled: true},
	}}
	d.sandboxExists = f.host.sandboxExists
	d.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
	// The production cursor reader, reading the battery's file as it does in
	// the town; the other rules tests drive the daemon's seam instead.
	d.rulesCursorAt = nil
	d.endSandboxSeat = nil
	landings := &land.LandingsFile{Path: filepath.Join(privateLandingsDir(t), "landings.jsonl")}
	if err := landings.Append(land.LandingRecord{BeadID: endBead, Head: head, Branch: endBranch}); err != nil {
		t.Fatal(err)
	}
	cursorPath := jevrules.CursorPath(f.town)
	if err := battery.WriteCursor(cursorPath, battery.Cursor{Time: submitted.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	work := land.Work{BeadID: endBead, Head: head, Branch: endBranch, Worker: endPolecat, Submitted: submitted}

	d.runSandboxSeatEnd(endRig, landings, work)

	if !dirExists(t, dirs.PolecatDir) || !dirExists(t, dirs.PromptFile) {
		t.Fatal("the seat went before the rules battery asked about its submission")
	}
	if got := logs.String(); !strings.Contains(got, "kept: jev_rules has not yet asked about this submission") {
		t.Errorf("log %q does not name the rules ask as the reason the seat stayed", got)
	}

	if err := battery.WriteCursor(cursorPath, battery.Cursor{Time: submitted.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	d.runSandboxSeatEnd(endRig, landings, work)

	if dirExists(t, dirs.PolecatDir) || dirExists(t, dirs.PromptFile) {
		t.Error("the seat stayed after the cursor passed its submission")
	}
}

// jevRulesOnly is a patrol config with the rules battery enabled and nothing
// else said.
func jevRulesOnly() *DaemonPatrolConfig {
	return &DaemonPatrolConfig{Patrols: &PatrolsConfig{JevRules: &JevRulesConfig{Enabled: true}}}
}

// seatEndWaitingForRules prepares a finished sandbox seat whose rules ask is
// outstanding and runs the landing's own pass: the seat is kept and recorded,
// and the test drives what happens on later passes.
func seatEndWaitingForRules(t *testing.T, now time.Time) (*seatEndFake, *clockwork.FakeClock, sandboxSeatLanding) {
	t.Helper()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.seedSandboxBranch()
	clk := clockwork.NewFakeClockAt(now)
	f.host.d.clock = clk
	f.host.d.patrolConfig = jevRulesOnly()
	// A later pass builds its own end over the daemon's seams, not the host's.
	f.host.d.sandboxExists = f.host.sandboxExists
	f.host.d.openRecoveryBeads = f.host.openRecoveryBeads
	submitted := now.Add(-10 * time.Minute)
	f.cursorAt = submitted.Add(-time.Minute)
	landing := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Submitted: submitted, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landing) {
		t.Fatal("the landing's pass removed a seat whose rules ask was outstanding")
	}
	return f, clk, landing
}

// A seat kept for the rules ask is recorded with its landing facts: the
// landing's own run of the end is spent, and the record is what offers the seat
// to a later pass (gt-381oj).
func TestEndFinishedSandboxSeatRecordsAPendingSeatEnd(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	f, _, landing := seatEndWaitingForRules(t, now)

	if !dirExists(t, filepath.Join(f.town, endRig, "polecats", endPolecat)) {
		t.Fatal("a kept seat lost its host directory")
	}
	records, bad, err := readPendingSandboxSeatEnds(f.town)
	if err != nil {
		t.Fatalf("reading the pending ends: %v", err)
	}
	if len(bad) != 0 {
		t.Fatalf("unreadable pending ends = %v", bad)
	}
	want := pendingSandboxSeatEnd{Rig: endRig, Name: endPolecat, Landing: landing}
	if len(records) != 1 || records[0] != want {
		t.Fatalf("pending ends = %+v, want just %+v", records, want)
	}
}

// A record that cannot be written is a seat nothing will offer again, so the
// failure is said once and the seat is kept: it must not look like a recorded
// seat, and a lost record must never cost the seat its directories (gt-381oj).
func TestEndFinishedSandboxSeatKeepsASeatWhoseRecordCannotBeWritten(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	f := newSeatEndFake(t)
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	f.host.d.clock = clockwork.NewFakeClockAt(now)
	f.host.d.patrolConfig = jevRulesOnly()
	f.cursorAt = now.Add(-11 * time.Minute)
	f.host.writePendingSeatEnd = func(string, string, string, sandboxSeatLanding) error {
		return errors.New("writing the pending seat end: no space left on device")
	}

	landing := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Submitted: now.Add(-10 * time.Minute), Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landing) {
		t.Fatal("a seat whose pending record could not be written was removed")
	}
	if !dirExists(t, dirs.PolecatDir) {
		t.Error("a seat kept for the rules ask lost its host directory")
	}
	want := "cannot record the seat for a later rules pass: writing the pending seat end: no space left on device"
	if got := strings.Count(logs.String(), want); got != 1 {
		t.Errorf("log says %q %d times, want once: %q", want, got, logs.String())
	}
}

// The pending record is written under the seat lock the decision is made
// under, so a heartbeat never lists a record this end has not finished
// deciding on (gt-381oj).
func TestEndFinishedSandboxSeatRecordsThePendingSeatUnderTheSeatLock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.host.d.clock = clockwork.NewFakeClockAt(now)
	f.host.d.patrolConfig = jevRulesOnly()
	f.cursorAt = now.Add(-11 * time.Minute)
	// The lock file the seat's end takes, spelled out here rather than taken
	// from the code under test.
	lockPath := filepath.Join(f.town, endRig, ".runtime", "locks", "polecat-"+endPolecat+".lock")
	var wrote, lockedWhileWriting bool
	f.host.writePendingSeatEnd = func(townRoot, rig, name string, landing sandboxSeatLanding) error {
		probe := flock.New(lockPath)
		held, err := probe.TryLock()
		if err != nil {
			t.Fatalf("probing the seat lock: %v", err)
		}
		if held {
			_ = probe.Unlock()
		}
		wrote, lockedWhileWriting = true, !held
		return writePendingSandboxSeatEnd(townRoot, rig, name, landing)
	}

	landing := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Submitted: now.Add(-10 * time.Minute), Landed: true}
	f.host.endFinishedSandboxSeat(endRig, endPolecat, landing)

	if !wrote {
		t.Fatal("the seat kept for the rules ask was not recorded")
	}
	if !lockedWhileWriting {
		t.Error("the pending record was written with the seat lock not held")
	}
	if records, _, err := readPendingSandboxSeatEnds(f.town); err != nil || len(records) != 1 {
		t.Fatalf("pending ends = %+v, %v; want the one record", records, err)
	}
}

// An end that measured nothing keeps the seat but does not leave its record for
// ever: past the one-hour window no ask can be pending, so the record goes,
// while one still inside its window stays for the next heartbeat to retry
// (gt-381oj).
func TestEndFinishedSandboxSeatExpiresAStalePendingRecord(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	// unreadableRecord, unreadableGateway and lockedOut are the three ways a pass
	// measures nothing: before the lock, inside it, and unable to take it.
	unreadableRecord := func(f *seatEndFake) {
		f.brokenRecord()
	}
	unreadableGateway := func(f *seatEndFake) {
		f.host.sandboxExists = func(string, string) (bool, error) {
			return false, errors.New("gateway unreachable")
		}
	}
	lockedOut := func(f *seatEndFake) {
		// The lock's directory is a file, so the lock cannot be taken at all.
		lockDir := filepath.Join(f.town, endRig, ".runtime", "locks")
		if err := os.RemoveAll(lockDir); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(lockDir, []byte("x"), 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	tests := []struct {
		name       string
		advance    time.Duration
		change     func(f *seatEndFake)
		wantRecord bool
	}{
		// The recorded submission is ten minutes before now, so the window
		// closes fifty minutes after now.
		{name: "inside the window the record stays", advance: 30 * time.Minute, change: unreadableRecord, wantRecord: true},
		{name: "past the window the record goes", advance: 50 * time.Minute, change: unreadableRecord},
		{name: "an unreadable gateway inside the lock expires too", advance: 50 * time.Minute, change: unreadableGateway},
		{name: "a lock that cannot be taken expires too", advance: 50 * time.Minute, change: lockedOut},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, clk, _ := seatEndWaitingForRules(t, now)
			clk.Advance(tt.advance)
			tt.change(f)

			landing := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Submitted: now.Add(-10 * time.Minute), Landed: true}
			if f.host.endFinishedSandboxSeat(endRig, endPolecat, landing) {
				t.Fatal("a seat whose facts could not be read was removed")
			}
			records, _, err := readPendingSandboxSeatEnds(f.town)
			if err != nil {
				t.Fatalf("reading the pending ends: %v", err)
			}
			if got := len(records) > 0; got != tt.wantRecord {
				t.Errorf("a pending end is recorded = %v, want %v (%+v)", got, tt.wantRecord, records)
			}
		})
	}
}

// A recorded seat is offered to the end again on every pass: once the rules ask
// has happened, or the window has closed, the seat goes; while the ask is
// outstanding it stays; and a seat another fact now decides is dropped from the
// store instead of offered for ever (gt-381oj).
func TestRetryPendingSandboxSeatEnds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	submitted := now.Add(-10 * time.Minute)
	tests := []struct {
		name string
		// landingStamp is what the landing's own pass hands the end; zero is
		// submitted.
		landingStamp time.Time
		// change is the world between the two passes.
		change      func(f *seatEndFake, clk *clockwork.FakeClock)
		wantRemoved bool
		wantRecord  bool
		wantAsked   bool
	}{
		{
			name: "the cursor reached the submission",
			change: func(f *seatEndFake, _ *clockwork.FakeClock) {
				f.cursorAt = submitted.Add(time.Minute)
			},
			wantRemoved: true, wantAsked: true,
		},
		{
			name: "the window closed with the cursor behind",
			change: func(_ *seatEndFake, clk *clockwork.FakeClock) {
				clk.Advance(rulesPendingWindow + time.Minute)
			},
			wantRemoved: true, wantAsked: true,
		},
		{
			name:         "a stamp in the future waits only the window from now",
			landingStamp: now.Add(2 * time.Hour),
			change: func(_ *seatEndFake, clk *clockwork.FakeClock) {
				clk.Advance(rulesPendingWindow + time.Minute)
			},
			wantRemoved: true, wantAsked: true,
		},
		{
			name:       "the ask is still outstanding, so the seat waits",
			change:     func(*seatEndFake, *clockwork.FakeClock) {},
			wantRecord: true, wantAsked: true,
		},
		{
			name: "another fact now keeps the seat",
			change: func(f *seatEndFake, _ *clockwork.FakeClock) {
				f.cursorAt = submitted.Add(time.Minute)
				f.seatFields.CleanupStatus = string(polecat.CleanupUnpushed)
				f.setAgent()
			},
			wantAsked: true,
		},
		{
			name: "the seat record is silent",
			change: func(f *seatEndFake, _ *clockwork.FakeClock) {
				if err := intent.Remove(f.town, endRecordSeat); err != nil {
					f.t.Fatal(err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, clk, _ := seatEndWaitingForRules(t, now)
			if !tt.landingStamp.IsZero() {
				// The landing's own pass again with the future stamp: the
				// record it leaves counts from the clamp, not the stamp.
				if f.host.endFinishedSandboxSeat(endRig, endPolecat, sandboxSeatLanding{
					BeadID: endBead, Branch: endBranch, Submitted: tt.landingStamp, Landed: true,
				}) {
					t.Fatal("a seat with a future stamp was removed")
				}
			}
			tt.change(f, clk)
			dirs := f.seatDirs()
			f.gwAsked = nil // the landing's own pass asked; count the retry's

			f.host.d.retryPendingSandboxSeatEnds()
			waitSeatEndCycles(t, f.host.d)

			if got := dirExists(t, dirs.PolecatDir); got == tt.wantRemoved {
				t.Errorf("seat directory exists = %v, want removed = %v", got, tt.wantRemoved)
			}
			records, bad, err := readPendingSandboxSeatEnds(f.town)
			if err != nil || len(bad) != 0 {
				t.Fatalf("reading the pending ends: %v, %v", err, bad)
			}
			if got := len(records) > 0; got != tt.wantRecord {
				t.Errorf("a pending end is recorded = %v, want %v (%+v)", got, tt.wantRecord, records)
			}
			if asked := len(f.gwAsked) > 0; asked != tt.wantAsked {
				t.Errorf("gateway asked = %v, want %v (%v)", asked, tt.wantAsked, f.gwAsked)
			}
		})
	}
}

// The heartbeat's step is what re-runs a kept seat (gt-381oj): the step the
// daemon schedules is the retry, and a seat whose cursor has passed is gone by
// the time the step returns.
func TestHeartbeatRetriesPendingSandboxSeatEnds(t *testing.T) {
	t.Parallel()
	var step *heartbeatStep
	for i := range heartbeatSteps {
		if heartbeatSteps[i].name == "sandbox-seat-ends" {
			step = &heartbeatSteps[i]
		}
	}
	if step == nil {
		t.Fatal("the heartbeat has no sandbox-seat-ends step")
	}
	if step.lifecycle {
		t.Error("sandbox-seat-ends must not be a lifecycle step: an E-stopped town still wants the seat gone")
	}
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	f, _, _ := seatEndWaitingForRules(t, now)
	f.cursorAt = now
	dirs := f.seatDirs()

	step.run(f.host.d)
	waitSeatEndCycles(t, f.host.d)

	if dirExists(t, dirs.PolecatDir) {
		t.Error("the heartbeat's seat-end step left a seat whose rules ask had happened")
	}
}

// The production cursor reader hands an unreadable cursor file back as an
// error, which the end logs and reads as not pending; the daemon's seam is
// only for tests (gt-381oj).
func TestReadRulesCursorReportsAnUnreadableFile(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)}
	path := jevrules.CursorPath(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not a cursor"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.readRulesCursor(); err == nil || ok {
		t.Errorf("readRulesCursor = ok %v, err %v; want the parse error", ok, err)
	}
}

// A cursor never written is no ask yet, not an unreadable cursor: the
// production reader says so with no error, and the end reads it as not pending
// without a line (gt-381oj).
func TestReadRulesCursorReportsAMissingCursor(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)}
	if at, ok, err := d.readRulesCursor(); ok || err != nil {
		t.Errorf("readRulesCursor = (%v, %v, %v); want no cursor and no error", at, ok, err)
	}
}

// The pending store refuses a rig or polecat name a path cannot hold, on every
// one of its writes, and a store that cannot be listed is an error rather than
// an empty set of records (gt-381oj).
func TestPendingSandboxSeatEndStoreReportsFailures(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	for _, bad := range []struct{ rig, name string }{
		{"../gastown", endPolecat},
		{endRig, "a/agate"},
	} {
		if _, err := pendingSandboxSeatEndPath(town, bad.rig, bad.name); err == nil {
			t.Errorf("a path was made for rig %q name %q", bad.rig, bad.name)
		}
		if err := writePendingSandboxSeatEnd(town, bad.rig, bad.name, sandboxSeatLanding{}); err == nil {
			t.Errorf("a record was written for rig %q name %q", bad.rig, bad.name)
		}
		if err := removePendingSandboxSeatEnd(town, bad.rig, bad.name); err == nil {
			t.Errorf("a record was removed for rig %q name %q", bad.rig, bad.name)
		}
	}
	// A store path that is a file cannot be listed: the pass must fail, not
	// read it as a store with no records.
	dir := pendingSandboxSeatEndsDir(town)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readPendingSandboxSeatEnds(town); err == nil {
		t.Error("a store that is a file was read as an empty store")
	}
}

// A record that cannot be removed is reported rather than read as already
// gone: the next pass retries the end either way, so a stale record costs one
// extra run, never a wrong one (gt-381oj).
func TestRemovePendingSandboxSeatEndReportsAFailure(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// The rig's directory position is a file, so the record under it cannot be
	// removed and the error is not the "no such record" that means success.
	rigFile := filepath.Join(pendingSandboxSeatEndsDir(town), endRig)
	if err := os.MkdirAll(filepath.Dir(rigFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rigFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removePendingSandboxSeatEnd(town, endRig, endPolecat); err == nil {
		t.Error("removing a record under a file was reported as success")
	}
}

// A record that cannot be read is reported, and the records beside it are still
// offered: one corrupt file does not stop the pass or pass silently.
func TestRetryPendingSandboxSeatEndsReportsUnreadableRecords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	f, _, _ := seatEndWaitingForRules(t, now)
	f.cursorAt = now
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	broken := filepath.Join(pendingSandboxSeatEndsDir(f.town), endRig, "broken.json")
	if err := os.WriteFile(broken, []byte("{not a record"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirs := f.seatDirs()

	f.host.d.retryPendingSandboxSeatEnds()
	waitSeatEndCycles(t, f.host.d)

	if dirExists(t, dirs.PolecatDir) {
		t.Error("the readable record beside the broken one was not offered")
	}
	if got := logs.String(); !strings.Contains(got, "cannot read the record "+broken) {
		t.Errorf("log %q does not report the unreadable record", got)
	}
}

// The landing worker's after-landing hook is the production path to a seat's
// end: the hook the rig's worker is built with reads the rig's landing record,
// so a landing the record does not yet prove keeps the seat and the one it
// proves ends it.
func TestLandingWorkerAfterLandedEndsTheSeat(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "promote-"+endRig+".key")
	promoteRigConfig(t, townRoot, endRig, keyFile)
	writeRigsJSON(t, townRoot, []string{endRig})
	d := newForgejoPromoteDaemon(t, townRoot, endRig)
	var ended []sandboxSeatLanding
	d.endSandboxSeat = func(rig, name string, landing sandboxSeatLanding) bool {
		ended = append(ended, landing)
		return true
	}
	w, err := d.newRigLandingWorker(endRig)
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if w.AfterLanded == nil {
		t.Fatal("the rig's landing worker has no after-landing hook")
	}
	const head = "0123456789abcdef"
	work := land.Work{BeadID: endBead, Head: head, Branch: endBranch, Worker: endPolecat}

	w.AfterLanded(work)
	waitSeatEndCycles(t, d)
	if len(ended) != 1 || ended[0].Landed {
		t.Fatalf("with no landing record: ended %+v; want one end that is unlanded", ended)
	}

	landings, err := land.RigLandingsFile(townRoot, endRig)
	if err != nil {
		t.Fatal(err)
	}
	if err := landings.Append(land.LandingRecord{BeadID: endBead, Head: head, Branch: endBranch}); err != nil {
		t.Fatal(err)
	}
	w.AfterLanded(work)
	waitSeatEndCycles(t, d)
	if len(ended) != 2 || !ended[1].Landed || ended[1].BeadID != endBead {
		t.Fatalf("with the landing record: ended %+v; want a second end that is landed", ended)
	}
}

// The landing worker's after-rejection hook is the production path to a
// rejected seat's end: the hook the rig's worker is built with starts the
// daemon's rejected-sandbox end with the rig, the worker and the branch, off
// the landing's goroutine (gt-az86rc).
func TestLandingWorkerAfterRejectedEndsTheSeatsSandbox(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "promote-"+endRig+".key")
	promoteRigConfig(t, townRoot, endRig, keyFile)
	writeRigsJSON(t, townRoot, []string{endRig})
	d := newForgejoPromoteDaemon(t, townRoot, endRig)
	var calls []string
	d.endRejectedSandbox = func(rig, name, branch, bead string) {
		calls = append(calls, rig+"|"+name+"|"+branch)
	}
	w, err := d.newRigLandingWorker(endRig)
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if w.AfterRejected == nil {
		t.Fatal("the rig's landing worker has no after-rejection hook")
	}
	work := land.Work{BeadID: endBead, Head: "0123456789abcdef", Branch: endBranch, Worker: endPolecat}

	w.AfterRejected(work)
	waitSeatEndCycles(t, d)
	if want := endRig + "|" + endPolecat + "|" + endBranch; len(calls) != 1 || calls[0] != want {
		t.Fatalf("the after-rejection hook called the end %v, want once with %q", calls, want)
	}
}

// A daemon that is stopping starts no seat end, so the seat keeps its
// directories and no goroutine is left behind to race the shutdown.
func TestStartSandboxSeatEndDoesNotStartWhileStopping(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.ctx = ctx
	asked := false
	d.endSandboxSeat = func(string, string, sandboxSeatLanding) bool {
		asked = true
		return true
	}
	d.startSandboxSeatEnd(endRig, nil, land.Work{BeadID: endBead, Head: "h", Worker: endPolecat})
	waitSeatEndCycles(t, d)
	if asked {
		t.Error("a seat end started while the daemon was stopping")
	}
}

// A stop closes the door before it waits: a seat end started after the stop is
// refused, and the wait does not return until the ends already in flight have.
func TestStopSandboxSeatEndsRefusesNewEndsAndWaitsForTheOnesInFlight(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0)}
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	d.endSandboxSeat = func(string, string, sandboxSeatLanding) bool {
		close(started)
		<-release
		close(finished)
		return true
	}
	landings := &land.LandingsFile{Path: filepath.Join(privateLandingsDir(t), "landings.jsonl")}
	if err := landings.Append(land.LandingRecord{BeadID: endBead, Head: "h"}); err != nil {
		t.Fatal(err)
	}
	work := land.Work{BeadID: endBead, Head: "h", Worker: endPolecat}
	d.startSandboxSeatEnd(endRig, landings, work)
	waitClosed(t, started, "the seat end to start")

	d.beginSandboxSeatEndStop()
	asked := make(chan struct{}, 1)
	d.endSandboxSeat = func(string, string, sandboxSeatLanding) bool {
		asked <- struct{}{}
		return false
	}
	d.startSandboxSeatEnd(endRig, landings, work)

	waited := make(chan struct{})
	go func() {
		d.waitForSandboxSeatEnds()
		close(waited)
	}()
	select {
	case <-waited:
		t.Fatal("the wait returned while a seat end was still running")
	default:
	}
	close(release)
	waitClosed(t, waited, "the stop wait to return")
	select {
	case <-finished:
	default:
		t.Error("the wait returned before the seat end in flight finished")
	}
	select {
	case <-asked:
		t.Error("a seat end started after the stop had closed the door")
	default:
	}
}

// seatEndTestBound is how long a test waits on a seat end before it fails. It is
// a backstop that turns a hang into a failure with a message, never a delay a
// test relies on: every wait below returns the moment the thing it waits for
// happens.
const seatEndTestBound = 30 * time.Second

// waitClosed fails the test, instead of hanging it, when ch is not closed
// within seatEndTestBound.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), seatEndTestBound)
	defer cancel()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatalf("waiting for %s: still blocked after %s", what, seatEndTestBound)
	}
}

// waitSeatEndCycles waits for the seat ends d started, bounded the same way.
func waitSeatEndCycles(t *testing.T, d *Daemon) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		d.sandboxSeatEndCycles.Wait()
		close(done)
	}()
	waitClosed(t, done, "the seat-end cycles")
}
