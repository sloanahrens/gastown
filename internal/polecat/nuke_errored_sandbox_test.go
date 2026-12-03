package polecat

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// nukeSandboxSettings is a town whose seat "polecat-sandbox" runs in the openshell
// sandbox profile "polecat-default", which names the gateway k8s.
const nukeSandboxSettings = `{"type":"town-settings","version":1,
"agents":{"polecat-sandbox":{"command":"claude"}},
"sandboxes":{"polecat-default":{"gateway":"k8s","image":"gastown-polecat:dev","policy":"deploy/polecat/policy.yaml"}},
"polecat_pool":{"seats":{"polecat-sandbox":{"cap":1,"backend":"openshell","sandbox":"polecat-default"}}}}`

// nukeHostSettings is a town whose only seat is a host seat, with no sandbox.
const nukeHostSettings = `{"type":"town-settings","version":1,
"agents":{"claude-host":{"command":"claude"}},
"polecat_pool":{"seats":{"claude-host":{"cap":1}}}}`

// sandboxSeat is the intent record facts of a seat in nukeSandboxSettings, with
// the facts f names.
func sandboxSeat(f seatrecord.Fields) *seatrecord.Fields {
	f.Agent = "polecat-sandbox"
	return &f
}

// erroringProbe is a fake tmux whose routed probe fails, as it does when a
// sandbox has no pod: the exec into the sandbox errors instead of answering no
// session.
type erroringProbe struct {
	*fakeSessionTmux
	err error
}

func (e erroringProbe) HasSession(string) (bool, error) { return false, e.err }

// nukeStopCase is one way a sandboxed seat's session can be gone when nuke stops
// it: how the probe answers, the gateway's phase for the sandbox, and whether
// the gateway or the delete fails.
type nukeStopCase struct {
	probeErr  error
	phase     string
	statusErr error
	deleteErr error
	// seat is the seat's intent record facts; nil is a finished seat whose gt done
	// recorded a clean cleanup status. silent leaves the record out, and seatErr
	// writes one that cannot be parsed.
	seat    *seatrecord.Fields
	silent  bool
	seatErr bool
	// noRecord leaves the seat's registry record out, as a record that is gone
	// looks; settings, when set, is the town settings file the seat config reads.
	noRecord bool
	settings string
	// polecat is the seat nuke stops; "" is Toast.
	polecat string
}

// finishedSeat is the intent record facts of a seat whose work reached origin.
var finishedSeat = seatrecord.Fields{AgentState: "done", CleanupStatus: "clean"}

// nukeStopResult is what one nuke-style Stop did: its error, the sandboxes the
// deleter was asked to remove, whether the record survived, and the warnings
// logged.
type nukeStopResult struct {
	err      error
	deleted  []string
	recorded bool
	warnings []string
}

// runNukeStop drives SessionManager.Stop the way gt polecat nuke does for a
// sandboxed seat with no tmux session: a record for the seat's sandbox, a gateway
// that reports phase, and a probe that finds no session (or fails).
func runNukeStop(t *testing.T, c nukeStopCase) nukeStopResult {
	t.Helper()
	town := t.TempDir()
	base := newFakeSessionTmux()
	var tm sessionTmux = base
	if c.probeErr != nil {
		tm = erroringProbe{fakeSessionTmux: base, err: c.probeErr}
	}
	polecat := "Toast"
	if c.polecat != "" {
		polecat = c.polecat
	}
	m := &SessionManager{tmux: tm, rig: &rig.Rig{Name: "test-rig", Path: filepath.Join(town, "test-rig"), Polecats: []string{polecat}}, gits: newWorld().opener()}
	sess := m.SessionName(polecat)
	if !c.noRecord {
		if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: sess, Rig: "test-rig", Polecat: polecat, Gateway: "k8s"}); err != nil {
			t.Fatal(err)
		}
	}
	if c.settings != "" {
		path := config.TownSettingsPath(town)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(c.settings), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var res nukeStopResult
	m.sandboxStatus = func(gateway, name string) (sandbox.Status, error) {
		if gateway != "k8s" || name != sess {
			t.Errorf("gateway status asked of (%q, %q), want (k8s, %s)", gateway, name, sess)
		}
		if c.statusErr != nil {
			return sandbox.Status{}, c.statusErr
		}
		return sandbox.Status{Name: sess, Phase: c.phase}, nil
	}
	m.sandboxDeleter = func(_ string, rec session.SandboxRecord) error {
		res.deleted = append(res.deleted, rec.Session)
		return c.deleteErr
	}
	m.sandboxPusher = func(string, session.SandboxRecord) error { return nil }
	// The seat's intent record is read through seatfacts, so the production read
	// runs. No agent bead is read: the seam stays empty so a stray read never
	// reaches bd.
	seat := finishedSeat
	if c.seat != nil {
		seat = *c.seat
	}
	seatFile := intent.Seat{Rig: "test-rig", Role: "polecat", Name: polecat}.Path(town)
	switch {
	case c.silent:
		// No record: the seat's facts are silent.
	case c.seatErr:
		if err := os.MkdirAll(filepath.Dir(seatFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(seatFile, []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
	default:
		seatrecord.Write(t, town, "test-rig", polecat, seat)
	}
	m.beadsAt = func(string) beads.Client { return beadsfake.New() }
	m.warn = func(format string, args ...any) {
		res.warnings = append(res.warnings, fmt.Sprintf(format, args...))
	}

	res.err = m.Stop(polecat, true)
	_, recorded, err := session.ReadSandboxRecord(town, sess)
	if err != nil {
		t.Fatalf("reading the record after Stop: %v", err)
	}
	res.recorded = recorded
	return res
}

// TestNukeErroredSandboxDeletesRecord: nuking a seat whose sandbox the gateway
// reports in the Error phase deletes that sandbox and its record, so the seat
// name is free for the dispatcher (gt-jhoi1). The probe either answers no session
// or fails, as it does with no pod.
func TestNukeErroredSandboxDeletesRecord(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		probe error
	}{
		{name: "probe_finds_no_session"},
		{name: "probe_fails_for_want_of_a_pod", probe: errors.New("exec into sandbox: pod not found")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := runNukeStop(t, nukeStopCase{probeErr: tt.probe, phase: "Error"})

			if len(res.deleted) != 1 {
				t.Fatalf("deleted %v, want the errored sandbox deleted once", res.deleted)
			}
			if res.recorded {
				t.Errorf("record survived; the seat name would stay occupied")
			}
		})
	}
}

// TestNukeErroredSandboxLeavesOtherPhases: a record whose sandbox is not in a
// terminal failure phase keeps its current handling: this path deletes nothing
// and the record survives. A Ready sandbox whose probe errors transiently is the
// case that must not be deleted.
func TestNukeErroredSandboxLeavesOtherPhases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		phase string
		probe error
	}{
		{name: "ready_no_session", phase: "Ready"},
		{name: "ready_probe_fails_transiently", phase: "Ready", probe: errors.New("exec into sandbox: timeout")},
		{name: "stopped", phase: "Stopped"},
		{name: "provisioning", phase: "Provisioning"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := runNukeStop(t, nukeStopCase{probeErr: tt.probe, phase: tt.phase})

			if len(res.deleted) != 0 {
				t.Errorf("deleted %v in phase %s, want nothing deleted", res.deleted, tt.phase)
			}
			if !res.recorded {
				t.Errorf("record was removed in phase %s, want it kept", tt.phase)
			}
		})
	}
}

// TestNukeErroredSandboxDeleteFailureDoesNotFailNuke: a failed delete is logged,
// and the stop still answers what it answered before: ErrSessionNotFound for a
// session that was not running, so nuke carries on. It is never reported as an
// unremoved sandbox that fails the nuke, and the record survives for a retry.
func TestNukeErroredSandboxDeleteFailureDoesNotFailNuke(t *testing.T) {
	t.Parallel()
	res := runNukeStop(t, nukeStopCase{phase: "Error", deleteErr: errors.New("gateway unreachable")})

	if !errors.Is(res.err, ErrSessionNotFound) {
		t.Fatalf("Stop = %v, want ErrSessionNotFound: the delete failure must not fail the stop", res.err)
	}
	if errors.Is(res.err, ErrSandboxNotRemoved) {
		t.Errorf("Stop = %v: a failed delete is logged, not reported as an unremoved sandbox", res.err)
	}
	if !res.recorded {
		t.Errorf("record was removed after a failed delete, want it kept for a retry")
	}
	if !anyContains(res.warnings, "gateway unreachable") {
		t.Errorf("warnings %q do not name the failed delete", res.warnings)
	}
}

// TestNukeErroredSandboxKeepsRecordOnUnansweredGateway: when the gateway cannot
// say what phase the sandbox is in, nothing is deleted and the failure is logged
// rather than read as a phase, so an outage never removes a live sandbox.
func TestNukeErroredSandboxKeepsRecordOnUnansweredGateway(t *testing.T) {
	t.Parallel()
	res := runNukeStop(t, nukeStopCase{phase: "Error", statusErr: errors.New("gateway timed out")})

	if len(res.deleted) != 0 {
		t.Errorf("deleted %v while the gateway could not answer, want nothing deleted", res.deleted)
	}
	if !res.recorded {
		t.Errorf("record was removed while the gateway could not answer, want it kept")
	}
	if !anyContains(res.warnings, "gateway timed out") {
		t.Errorf("warnings %q do not name the unanswered gateway", res.warnings)
	}
}

// TestNukeErroredSandboxKeepsUnprovenWork: an errored sandbox may hold commits
// that never reached origin, and with no pod nothing can push them. A stop
// deletes it only when the seat's intent record proves the work landed on origin,
// so every other recorded state keeps the sandbox and its record, and the stop
// still answers ErrSessionNotFound, as nuke expects.
func TestNukeErroredSandboxKeepsUnprovenWork(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		seat    *seatrecord.Fields
		silent  bool
		seatErr bool
		reason  string
	}{
		{name: "unpushed_commits", seat: &seatrecord.Fields{AgentState: "done", CleanupStatus: "has_unpushed"}, reason: "cleanup_status=has_unpushed"},
		{name: "uncommitted_work", seat: &seatrecord.Fields{AgentState: "done", CleanupStatus: "has_uncommitted"}, reason: "cleanup_status=has_uncommitted"},
		{name: "status_unknown", seat: &seatrecord.Fields{AgentState: "done", CleanupStatus: "unknown"}, reason: "cleanup_status=unknown"},
		{name: "status_never_recorded", seat: &seatrecord.Fields{AgentState: "working", HookBead: "gt-work"}, reason: "cleanup_status=<missing>"},
		{name: "seat_record_silent", silent: true, reason: "its seat record is silent"},
		{name: "seat_record_unreadable", seatErr: true, reason: "its seat record cannot be read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := runNukeStop(t, nukeStopCase{phase: "Error", seat: tt.seat, silent: tt.silent, seatErr: tt.seatErr})

			if len(res.deleted) != 0 {
				t.Errorf("deleted %v while its work is not proven on origin, want nothing deleted", res.deleted)
			}
			if !res.recorded {
				t.Errorf("record was removed while its work is not proven on origin, want it kept")
			}
			if !errors.Is(res.err, ErrSessionNotFound) {
				t.Errorf("Stop = %v, want ErrSessionNotFound: a kept sandbox must not fail the stop", res.err)
			}
			if !anyContains(res.warnings, tt.reason) {
				t.Errorf("warnings %q do not name why the sandbox is kept (%s)", res.warnings, tt.reason)
			}
		})
	}
}

// TestNukeErroredSandboxNoRecordDeletesByGateway: nuking a seat whose errored
// sandbox has no registry record deletes it through the gateway the seat config
// names for its agent, by the seat's own sandbox name, so the seat name is free
// (gt-gqiew). The gateway status closure asserts the gateway and the name.
func TestNukeErroredSandboxNoRecordDeletesByGateway(t *testing.T) {
	t.Parallel()
	res := runNukeStop(t, nukeStopCase{
		phase:    "Error",
		seat:     sandboxSeat(finishedSeat),
		noRecord: true,
		settings: nukeSandboxSettings,
	})

	if len(res.deleted) != 1 {
		t.Fatalf("deleted %v, want the errored sandbox deleted once through gateway k8s", res.deleted)
	}
	if !errors.Is(res.err, ErrSessionNotFound) {
		t.Errorf("Stop = %v, want ErrSessionNotFound", res.err)
	}
}

// TestNukeErroredSandboxNoRecordKeepsUnprovenWork: with no record, an errored
// sandbox whose seat record does not prove its work reached origin is still kept
// by the same gate as a recorded one: nothing is deleted and the reason is logged.
func TestNukeErroredSandboxNoRecordKeepsUnprovenWork(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		seat   *seatrecord.Fields
		reason string
	}{
		{name: "unpushed_commits", seat: sandboxSeat(seatrecord.Fields{AgentState: "done", CleanupStatus: "has_unpushed"}), reason: "cleanup_status=has_unpushed"},
		{name: "status_never_recorded", seat: sandboxSeat(seatrecord.Fields{AgentState: "working", HookBead: "gt-work"}), reason: "cleanup_status=<missing>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := runNukeStop(t, nukeStopCase{phase: "Error", seat: tt.seat, noRecord: true, settings: nukeSandboxSettings})

			if len(res.deleted) != 0 {
				t.Errorf("deleted %v while its work is not proven on origin, want nothing deleted", res.deleted)
			}
			if !errors.Is(res.err, ErrSessionNotFound) {
				t.Errorf("Stop = %v, want ErrSessionNotFound: a kept sandbox must not fail the stop", res.err)
			}
			if !anyContains(res.warnings, tt.reason) {
				t.Errorf("warnings %q do not name why the sandbox is kept (%s)", res.warnings, tt.reason)
			}
		})
	}
}

// TestNukeErroredSandboxNoRecordNoGatewayLogsAndKeeps: with no record, a seat
// whose intent record is silent names no seat to delete, so every gateway the
// seat config names is asked what it holds and the answer is logged; a seat
// config that cannot be read names no gateway at all and logs that. Either way
// nothing is deleted (gt-xo4p78).
func TestNukeErroredSandboxNoRecordNoGatewayLogsAndKeeps(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		silent   bool
		settings string
		reason   string
	}{
		{name: "seat_record_silent", silent: true, settings: nukeSandboxSettings, reason: `gateway "k8s" holds sandbox`},
		{name: "settings_unreadable", settings: "{", reason: "no gateway is named, the town settings cannot be read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := runNukeStop(t, nukeStopCase{phase: "Error", silent: tt.silent, noRecord: true, settings: tt.settings})

			if len(res.deleted) != 0 {
				t.Errorf("deleted %v with no gateway named, want nothing deleted", res.deleted)
			}
			if !errors.Is(res.err, ErrSessionNotFound) {
				t.Errorf("Stop = %v, want ErrSessionNotFound", res.err)
			}
			if !anyContains(res.warnings, tt.reason) {
				t.Errorf("warnings %q do not name why no gateway was named (%s)", res.warnings, tt.reason)
			}
		})
	}
}

// TestNukeErroredSandboxNoRecordRefusesUnsafeName: a seat whose session name is
// not a sandbox name is refused before any gateway is named or asked, so a value
// that is not a sandbox name never reaches the deleter, even in a town with a
// sandbox seat.
func TestNukeErroredSandboxNoRecordRefusesUnsafeName(t *testing.T) {
	t.Parallel()
	res := runNukeStop(t, nukeStopCase{
		phase:    "Error",
		polecat:  "To ast",
		silent:   true,
		noRecord: true,
		settings: nukeSandboxSettings,
	})

	if len(res.deleted) != 0 {
		t.Errorf("deleted %v for an unsafe sandbox name, want nothing deleted", res.deleted)
	}
	if !errors.Is(res.err, ErrSessionNotFound) {
		t.Errorf("Stop = %v, want ErrSessionNotFound", res.err)
	}
	if !anyContains(res.warnings, "is not a sandbox name") {
		t.Errorf("warnings %q do not name the unsafe sandbox name", res.warnings)
	}
}

// TestNukeErroredSandboxNoRecordHostSeatIsSilent: a host seat with no record has
// no sandbox, so a stop deletes nothing and logs nothing, as before.
func TestNukeErroredSandboxNoRecordHostSeatIsSilent(t *testing.T) {
	t.Parallel()
	res := runNukeStop(t, nukeStopCase{
		phase:    "Error",
		seat:     &seatrecord.Fields{Agent: "claude-host", AgentState: "done", CleanupStatus: "clean"},
		noRecord: true,
		settings: nukeHostSettings,
	})

	if len(res.deleted) != 0 {
		t.Errorf("deleted %v for a host seat, want nothing deleted", res.deleted)
	}
	if len(res.warnings) != 0 {
		t.Errorf("warnings %q for a host seat, want none", res.warnings)
	}
}

func anyContains(lines []string, sub string) bool {
	for _, l := range lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}
