package daemon

import (
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

const (
	staleHookRig     = "gastown"
	staleHookPolecat = "capable"
	staleHookSession = "gt-capable"
	staleHookWork    = "gt-nad3h"
)

const staleHookSettings = `{"type":"town-settings","version":1,
"agents":{"deepseek-flash":{"command":"claude"},"deepseek-flash-sandbox":{"command":"claude"}},
"sandboxes":{"polecat-default":{"gateway":"gw1","image":"gastown-polecat:dev","policy":"deploy/polecat/policy.yaml"}},
"polecat_pool":{"seats":{
 "deepseek-flash":{"cap":1},
 "deepseek-flash-sandbox":{"cap":1,"backend":"openshell","sandbox":"polecat-default"}}}}`

// staleHook is one reap scenario: the town, the work bead, the agent bead, the
// gateway's answer, and what the reap did.
type staleHook struct {
	t         *testing.T
	town      string
	host      *patrolScanHost
	agentBead string
	agentDB   *beadsfake.Fake
	gateway   []string // the "gateway|sandbox" questions asked
}

type staleHookOpts struct {
	agent        string // the agent the agent bead recorded
	hook         string // the agent bead's hook_bead
	workStatus   string // the work bead's status, "" for no work bead
	workAssignee string
	workReason   string   // the work bead's close reason
	labels       []string // the work bead's labels
	record       bool     // a sandbox registry record exists
	exists       bool     // the gateway has the sandbox
	existsErr    error    // the gateway cannot be asked
	outbox       string   // result.json of the host's outbox copy, "" for none
	unreadable   bool     // the outbox copy's result.json cannot be read
	cleanup      string   // the cleanup status recorded before the reap
}

func newStaleHook(t *testing.T, o staleHookOpts) *staleHook {
	t.Helper()
	town := t.TempDir()
	writeTownFile(t, town, "settings/config.json", staleHookSettings)
	s := &staleHook{t: t, town: town, agentDB: beadsfake.New()}
	s.agentBead = beads.AgentBeadIDFor(constants.RolePolecat, staleHookRig, staleHookPolecat, town)
	fields := beads.AgentFields{RoleType: constants.RolePolecat, Rig: staleHookRig, HookBead: o.hook, Agent: o.agent}
	s.agentDB.Seed(beads.Issue{
		ID: s.agentBead, Title: s.agentBead, Labels: []string{"gt:agent"}, HookBead: o.hook,
		Description: seatAgentDescription(s.agentBead, fields),
	})
	seatrecord.Write(t, town, staleHookRig, staleHookPolecat, seatrecord.Fields{Agent: o.agent})
	if o.hook != "" {
		if err := intent.RecordSlungBead(town, staleHookClaimSeat, o.hook, "gt sling", beadsfake.Epoch); err != nil {
			t.Fatal(err)
		}
		if o.cleanup != "" {
			if err := intent.SetCleanupStatus(town, staleHookClaimSeat, o.cleanup, "test", beadsfake.Epoch); err != nil {
				t.Fatal(err)
			}
		}
	}
	if dir := session.SandboxOutboxCopyDir(town, staleHookRig, staleHookPolecat); o.unreadable {
		// a directory where result.json belongs cannot be read
		if err := os.MkdirAll(filepath.Join(dir, seatOutboxResultFile), 0o700); err != nil {
			t.Fatal(err)
		}
	} else if o.outbox != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, seatOutboxResultFile), []byte(o.outbox), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bd := newWorkBD(t)
	if o.workStatus != "" {
		if _, err := bd.db.Create(beads.CreateOptions{ID: staleHookWork, Title: "work", Priority: 2, Assignee: o.workAssignee, Labels: o.labels}); err != nil {
			t.Fatal(err)
		}
		status := o.workStatus
		if err := bd.db.Update(staleHookWork, beads.UpdateOptions{Status: &status}); err != nil {
			t.Fatal(err)
		}
		if o.workReason != "" {
			if err := bd.db.CloseWithReason(o.workReason, staleHookWork); err != nil {
				t.Fatal(err)
			}
		}
	}
	if o.record {
		if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: staleHookSession, Rig: staleHookRig, Polecat: staleHookPolecat}); err != nil {
			t.Fatal(err)
		}
	}
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0), openWorkBeads: bd.open}
	s.host = &patrolScanHost{
		d:                 d,
		openRecoveryBeads: func([]string) beads.Client { return s.agentDB },
		sandboxExists: func(gateway, name string) (bool, error) {
			s.gateway = append(s.gateway, gateway+"|"+name)
			return o.exists, o.existsErr
		},
	}
	return s
}

func (s *staleHook) reap() bool {
	s.t.Helper()
	return s.host.reapStaleSandboxHook(staleHookRig, staleHookPolecat, staleHookSession, staleHookWork)
}

// agentBeadHook is the hook slot of the seeded agent bead. Production never
// writes that bead, so it must read back what was seeded; the record's own
// work bead is checked through staleHookClaim.
func (s *staleHook) agentBeadHook() string {
	s.t.Helper()
	issue, err := s.agentDB.Show(s.agentBead)
	if err != nil {
		s.t.Fatal(err)
	}
	return issue.HookBead
}

// A sandbox seat whose sandbox and record are gone and whose work was handed
// back (open, unassigned) has its claim on the hooked bead released, and its
// agent bead is never written. Every other state leaves the claim for patrol: a
// host seat (its restart needs the hook), a live sandbox or record, a gateway
// that cannot be asked, work still assigned or finished, and a seat that took
// new work.
func TestReapStaleSandboxHook(t *testing.T) {
	t.Parallel()
	sandboxAgent := "deepseek-flash-sandbox"
	tests := []struct {
		name      string
		opts      staleHookOpts
		wantReap  bool
		wantAsked bool // the gateway is asked about the sandbox
	}{
		{"sandbox_gone_work_handed_back", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "open"}, true, true},
		{"host_seat_is_left", staleHookOpts{agent: "deepseek-flash", hook: staleHookWork, workStatus: "open"}, false, false},
		{"agent_not_recorded_is_left", staleHookOpts{agent: "", hook: staleHookWork, workStatus: "open"}, false, false},
		{"registry_record_present_is_left", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "open", record: true}, false, false},
		{"gateway_has_the_sandbox_is_left", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "open", exists: true}, false, true},
		{"gateway_unreachable_is_left", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "open", existsErr: errors.New("connection refused")}, false, true},
		{"work_still_assigned_is_left", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "in_progress", workAssignee: "gastown/polecats/capable"}, false, false},
		{"open_work_still_this_seats_is_left", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "open", workAssignee: "gastown/polecats/capable"}, false, false},
		{"work_bead_unreadable_is_left", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: ""}, false, false},
		{"seat_took_new_work_is_left", staleHookOpts{agent: sandboxAgent, hook: "gt-newer", workStatus: "open"}, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newStaleHook(t, tt.opts)
			before := staleHookClaim(t, s).SlungBead
			workBefore := staleHookClaim(t, s).WorkBead
			wantAfter := before
			if tt.wantReap {
				wantAfter = ""
			}
			if got := s.reap(); got != tt.wantReap {
				t.Fatalf("reapStaleSandboxHook = %v, want %v", got, tt.wantReap)
			}
			if after := staleHookClaim(t, s).SlungBead; after != wantAfter {
				t.Errorf("claim %q became %q after the reap, want %q", before, after, wantAfter)
			}
			if work := staleHookClaim(t, s).WorkBead; work != workBefore {
				t.Errorf("record work bead %q became %q after the reap, want it untouched", workBefore, work)
			}
			if s.agentBeadHook() != tt.opts.hook {
				t.Errorf("agent bead hook = %q, want %q untouched", s.agentBeadHook(), tt.opts.hook)
			}
			if asked := len(s.gateway) > 0; asked != tt.wantAsked {
				t.Errorf("gateway asked = %v (%v), want %v", asked, s.gateway, tt.wantAsked)
			}
			if tt.wantAsked && len(s.gateway) == 1 && s.gateway[0] != "gw1|"+staleHookSession {
				t.Errorf("gateway question = %q, want the seat profile's gateway and the session's sandbox name", s.gateway[0])
			}
		})
	}
}

// A dead seat whose work bead went to another seat has its claim released too:
// the bead is no longer this seat's to keep. Only the sandbox being gone is
// required, as for a handed-back bead.
func TestReapStaleSandboxHookClearsAHookWhoseBeadWentToAnotherSeat(t *testing.T) {
	t.Parallel()
	s := newStaleHook(t, staleHookOpts{
		agent: "deepseek-flash-sandbox", hook: staleHookWork,
		workStatus: "open", workAssignee: "gastown/polecats/immortan",
	})
	if !s.reap() {
		t.Fatal("reapStaleSandboxHook = false, want the claim released")
	}
	if got := staleHookClaim(t, s).SlungBead; got != "" {
		t.Errorf("claim = %q after the reap, want released", got)
	}
	if len(s.gateway) != 1 || s.gateway[0] != "gw1|"+staleHookSession {
		t.Errorf("gateway asked %v, want the seat profile's gateway and the session's sandbox name", s.gateway)
	}
}

// A dead seat whose work bead is closed has its claim released: nothing is left
// to run. The sandbox-gone check runs first, as it does for a handed-back bead.
func TestReapStaleSandboxHookClearsAHookWhoseBeadIsClosed(t *testing.T) {
	t.Parallel()
	s := newStaleHook(t, staleHookOpts{
		agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "closed",
	})
	if !s.reap() {
		t.Fatal("reapStaleSandboxHook = false, want the claim released")
	}
	if got := staleHookClaim(t, s).SlungBead; got != "" {
		t.Errorf("claim = %q after the reap, want released", got)
	}
	if len(s.gateway) != 1 || s.gateway[0] != "gw1|"+staleHookSession {
		t.Errorf("gateway asked %v, want the seat profile's gateway and the session's sandbox name", s.gateway)
	}
}

// A dead seat that still holds its own open work keeps the hook: the bead is
// this seat's to run, so the reap does not clear it even with the sandbox gone.
func TestReapStaleSandboxHookKeepsAHookThisSeatStillHolds(t *testing.T) {
	t.Parallel()
	s := newStaleHook(t, staleHookOpts{
		agent: "deepseek-flash-sandbox", hook: staleHookWork,
		workStatus: "in_progress", workAssignee: "gastown/polecats/capable",
	})
	if s.reap() {
		t.Fatal("reapStaleSandboxHook = true, want the hook kept for this seat's own work")
	}
	if got := s.agentBeadHook(); got != staleHookWork {
		t.Errorf("agent bead hook = %q, want %q untouched", got, staleHookWork)
	}
}

// An unassigned work bead is handed back only while it is open. One in progress
// or hooked belongs to a seat in the middle of a sling, so the reap keeps the
// hook even with the sandbox gone.
func TestReapStaleSandboxHookKeepsAnUnassignedBeadThatIsNotOpen(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		workStatus string
	}{
		{"in_progress", "in_progress"},
		{"hooked", "hooked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newStaleHook(t, staleHookOpts{
				agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: tt.workStatus,
			})
			if s.reap() {
				t.Fatalf("reapStaleSandboxHook = true for an unassigned %s bead, want the hook kept", tt.workStatus)
			}
			if got := s.agentBeadHook(); got != staleHookWork {
				t.Errorf("agent bead hook = %q, want %q untouched", got, staleHookWork)
			}
		})
	}
}

// A dead seat whose work bead went to another seat keeps its hook while the
// gateway still has the sandbox: the reap waits for the sandbox to be gone.
func TestReapStaleSandboxHookKeepsAHookWhileTheSandboxExists(t *testing.T) {
	t.Parallel()
	s := newStaleHook(t, staleHookOpts{
		agent: "deepseek-flash-sandbox", hook: staleHookWork,
		workStatus: "open", workAssignee: "gastown/polecats/immortan", exists: true,
	})
	if s.reap() {
		t.Fatal("reapStaleSandboxHook = true, want the hook kept while the sandbox exists")
	}
	if got := s.agentBeadHook(); got != staleHookWork {
		t.Errorf("agent bead hook = %q, want %q untouched", got, staleHookWork)
	}
	if len(s.gateway) != 1 || s.gateway[0] != "gw1|"+staleHookSession {
		t.Errorf("gateway asked %v, want the seat profile's gateway and the session's sandbox name", s.gateway)
	}
}

// A registry record that cannot be read reaps nothing and asks the gateway
// nothing: the record cannot say whether the sandbox is orphaned.
func TestReapStaleSandboxHookWithUnreadableRegistryReapsNothing(t *testing.T) {
	t.Parallel()
	s := newStaleHook(t, staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "open"})
	dir := session.SandboxRegistryDir(s.town)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, staleHookSession+".json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s.reap() {
		t.Fatal("reaped with an unreadable registry record")
	}
	if s.agentBeadHook() != staleHookWork {
		t.Errorf("hook = %q, want untouched", s.agentBeadHook())
	}
	if len(s.gateway) != 0 {
		t.Errorf("gateway asked %v, want no question", s.gateway)
	}
}

// crashedSandboxSeat runs the crash path for a dead sandbox seat whose work
// was handed back, through checkPolecatHealth, the daemon's own call site. The
// seat's intent record holds claimBead on the hooked work. It returns the work
// bead the record names, its intent claim, the gateway questions asked, and the log.
func crashedSandboxSeat(t *testing.T, sandboxExists bool, claimBead string) (hook, claim string, asked []string, logged string) {
	t.Helper()
	const rig, name = "myr", "mycat"
	town := t.TempDir()
	writeTownFile(t, town, "settings/config.json", staleHookSettings)

	agentDB := beadsfake.New()
	agentBead := beads.AgentBeadIDFor(constants.RolePolecat, rig, name, town)
	if _, err := agentDB.Create(beads.CreateOptions{
		ID: agentBead, Title: agentBead, Labels: []string{"gt:agent"}, Priority: -1,
		Description: seatAgentDescription(agentBead, beads.AgentFields{
			RoleType: constants.RolePolecat, Rig: rig, AgentState: "working", HookBead: staleHookWork, Agent: "deepseek-flash-sandbox",
		}),
	}); err != nil {
		t.Fatal(err)
	}

	bd := newWorkBD(t)
	bd.db.Seed(beads.Issue{ID: staleHookWork, Status: "open", UpdatedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)})
	writeJSONFile(t, intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name}.Path(town), intent.Record{
		WorkBead: staleHookWork, SlungBead: claimBead, Agent: "deepseek-flash-sandbox",
	})

	var logBuf strings.Builder
	d := &Daemon{
		config:            &Config{TownRoot: town},
		logger:            log.New(&logBuf, "", 0),
		tmux:              newFakeTmux(newFixedClock()),
		notifier:          notifyfake.New(),
		prefixRegistryFn:  myrPrefixes,
		openWorkBeads:     bd.open,
		execCmd:           bd.run,
		openRecoveryBeads: func([]string) beads.Client { return agentDB },
		sandboxExists: func(gateway, sandbox string) (bool, error) {
			asked = append(asked, gateway+"|"+sandbox)
			return sandboxExists, nil
		},
	}
	d.checkPolecatHealth(rig, name)

	rec, err := intent.Read(town, intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return rec.WorkBead, rec.SlungBead, asked, logBuf.String()
}

// A dead sandbox seat whose sandbox is gone and whose work was handed back has
// its claim released by the crash path, and is not sent to the restart that
// would otherwise follow. The work bead its record names is left as it is.
func TestCheckPolecatHealth_ReapsStaleSandboxHook(t *testing.T) {
	t.Parallel()
	hook, claim, asked, logged := crashedSandboxSeat(t, false, staleHookWork)
	if !strings.Contains(logged, "CRASH DETECTED") {
		t.Errorf("expected CRASH DETECTED for the dead seat, got: %q", logged)
	}
	if claim != "" {
		t.Errorf("claim = %q after the crash pass, want released", claim)
	}
	if hook != staleHookWork {
		t.Errorf("record work bead = %q after the crash pass, want untouched", hook)
	}
	if len(asked) != 1 || asked[0] != "gw1|myr-mycat" {
		t.Errorf("gateway asked %v, want the seat profile's gateway and the session's sandbox name", asked)
	}
	if !strings.Contains(logged, "the sandbox is gone and the work was handed back") {
		t.Errorf("expected the reap to be logged, got: %q", logged)
	}
	if strings.Contains(logged, "Crash of myr/mycat") {
		t.Errorf("reaped seat was also sent to restart, got: %q", logged)
	}
}

// When the gateway still has the sandbox, the crash path leaves the hook for
// patrol and falls through to its restart decision.
func TestCheckPolecatHealth_LeavesHookWhenSandboxStillExists(t *testing.T) {
	t.Parallel()
	hook, claim, asked, logged := crashedSandboxSeat(t, true, staleHookWork)
	if hook != staleHookWork {
		t.Errorf("record work bead = %q, want %q untouched", hook, staleHookWork)
	}
	if claim != staleHookWork {
		t.Errorf("claim = %q, want %q untouched", claim, staleHookWork)
	}
	if len(asked) != 1 {
		t.Errorf("gateway asked %v, want one question", asked)
	}
	if !strings.Contains(logged, "Crash of myr/mycat") {
		t.Errorf("expected the crash to fall through to restart handling, got: %q", logged)
	}
}

// A crash of a sandbox seat whose claim names another bead releases nothing:
// the claim clear only gives back a claim on the reaped bead. The crash handler
// therefore falls through to the restart decision instead of returning early,
// and the work bead its record names is left as it is.
func TestCrashStaleHookClaimOtherBeadFallsThrough(t *testing.T) {
	t.Parallel()
	hook, claim, asked, logged := crashedSandboxSeat(t, false, "gt-other")
	if claim != "gt-other" {
		t.Errorf("claim = %q after the crash pass, want the other bead's claim untouched", claim)
	}
	if hook != staleHookWork {
		t.Errorf("record work bead = %q after the crash pass, want %q untouched", hook, staleHookWork)
	}
	if len(asked) != 1 || asked[0] != "gw1|myr-mycat" {
		t.Errorf("gateway asked %v, want one question so the claim clear was reached", asked)
	}
	if !strings.Contains(logged, "Crash of myr/mycat not restarted") &&
		!strings.Contains(logged, "Crash of myr/mycat left to patrol_scan") {
		t.Errorf("claim on another bead did not fall through to the restart decision, got: %q", logged)
	}
}

// A town with no readable settings reaps nothing: which seat is a sandbox seat
// cannot be told.
func TestReapStaleSandboxHookWithoutSettingsReapsNothing(t *testing.T) {
	t.Parallel()
	s := newStaleHook(t, staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "open"})
	if err := os.WriteFile(filepath.Join(s.town, "settings", "config.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s.reap() {
		t.Fatal("reaped with unreadable settings")
	}
	if s.agentBeadHook() != staleHookWork {
		t.Errorf("hook = %q, want untouched", s.agentBeadHook())
	}
}

// A released claim on a rejected bead, one that wears the rework or needs-overseer
// label and is not closed, leaves the seat's cleanup status clean, so the rework
// is not refused its resume (gt-gw4l9o). A released claim on any other bead, and
// a claim the reap does not release, record no status. A closed bead records it
// only when the host's outbox copy shows the seat submitted that bead (gt-qmxmpa).
func TestReapStaleSandboxHookRecordsCleanStatusForRejectedWork(t *testing.T) {
	t.Parallel()
	const sandboxAgent = "deepseek-flash-sandbox"
	const submittedResult = `{"bead_id":"gt-nad3h","status":"done","submission":{"branch":"polecat/capable/gt-nad3h","head":"0123abcd","target":"main"}}`
	tests := []struct {
		name       string
		opts       staleHookOpts
		wantReap   bool
		wantStatus string
	}{
		{"rework_released_is_clean", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "open", labels: []string{land.LabelRework}}, true, string(polecat.CleanupClean)},
		{"needs_overseer_released_is_clean", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "open", labels: []string{land.LabelNeedsOverseer}}, true, string(polecat.CleanupClean)},
		{"unlabelled_released_records_nothing", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "open"}, true, ""},
		{"closed_rework_released_records_nothing", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "closed", labels: []string{land.LabelRework}}, true, ""},
		{"closed_no_changes_released_is_clean", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "closed", workReason: "no-changes: nothing to implement"}, true, string(polecat.CleanupClean)},
		{"closed_another_reason_released_records_nothing", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "closed", workReason: "egret"}, true, ""},
		{"not_released_records_nothing", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "open", labels: []string{land.LabelRework}, exists: true}, false, ""},
		{"closed_submitted_copy_records_clean", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "closed", outbox: submittedResult}, true, string(polecat.CleanupClean)},
		{"closed_no_copy_records_nothing", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "closed"}, true, ""},
		{"closed_copy_without_submission_records_nothing", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "closed", outbox: `{"bead_id":"gt-nad3h","status":"done"}`}, true, ""},
		{"closed_unreadable_copy_records_nothing", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "closed", unreadable: true}, true, ""},
		{"closed_copy_for_another_bead_records_nothing", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "closed", outbox: strings.Replace(submittedResult, staleHookWork, "gt-other", 1)}, true, ""},
		{"closed_recorded_status_is_kept", staleHookOpts{agent: sandboxAgent, hook: staleHookWork, workStatus: "closed", outbox: submittedResult, cleanup: string(polecat.CleanupUncommitted)}, true, string(polecat.CleanupUncommitted)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newStaleHook(t, tt.opts)
			if got := s.reap(); got != tt.wantReap {
				t.Fatalf("reapStaleSandboxHook = %v, want %v", got, tt.wantReap)
			}
			if got := staleHookClaim(t, s).CleanupStatus; got != tt.wantStatus {
				t.Errorf("cleanup status = %q, want %q", got, tt.wantStatus)
			}
		})
	}
}

// A no-changes closed bead frees its seat: outbox copied, sandbox and record
// deleted, hook and claim released, cleanup recorded clean (gt-isz1lu). Any
// other closed bead keeps the sandbox, hook and claim.
func TestNoChangeClosedBeadReleasesTheSeat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		closeReason  string
		wantReleased bool
	}{
		{"no-changes close releases the seat", "no-changes: nothing to implement", true},
		{"another close keeps the seat", "egret", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seatFields.AgentState, f.seatFields.HookBead, f.seatFields.CleanupStatus = "working", endBead, ""
			f.seedAgent()
			f.agentDB.Seed(beads.Issue{ID: endBead, Title: "work", Status: "closed",
				Assignee: endRig + "/polecats/" + endPolecat, CloseReason: tt.closeReason})
			f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
			rec := writeEndListedRecord(t, f)
			f.host.endListedSandbox(rec.Session, rec, f.host.endHeldSandboxCopyingOutbox)
			seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
			record, err := intent.Read(f.town, seat)
			if err != nil {
				t.Fatal(err)
			}
			agent, err := f.host.AgentRecord(endRig, endPolecat)
			if err != nil {
				t.Fatal(err)
			}
			_, recorded, err := session.ReadSandboxRecord(f.town, rec.Session)
			if err != nil {
				t.Fatal(err)
			}
			wantHook, wantClaim, wantCleanup, wantDeleted, wantRecorded := endBead, endBead, "", 0, true
			if tt.wantReleased {
				wantHook, wantClaim, wantCleanup, wantDeleted, wantRecorded = "", "", string(polecat.CleanupClean), 1, false
			}
			if agent.HookBead != wantHook {
				t.Errorf("hook = %q after the pass, want %q", agent.HookBead, wantHook)
			}
			if record.SlungBead != wantClaim {
				t.Errorf("claim = %q after the pass, want %q", record.SlungBead, wantClaim)
			}
			if record.CleanupStatus != wantCleanup {
				t.Errorf("cleanup status = %q after the pass, want %q", record.CleanupStatus, wantCleanup)
			}
			if len(f.deleted) != wantDeleted {
				t.Errorf("sandboxes deleted = %v, want %d deletion(s)", f.deleted, wantDeleted)
			}
			if recorded != wantRecorded {
				t.Errorf("sandbox record present = %v after the pass, want %v", recorded, wantRecorded)
			}
		})
	}
}
