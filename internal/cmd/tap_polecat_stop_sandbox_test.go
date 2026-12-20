package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
)

func stopEnv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// sandboxStopRun is one call of endSandboxSessionIfDone with its reads and kill
// recorded.
type sandboxStopRun struct {
	ended     bool
	reads     int
	scheduled []string
	delay     time.Duration
	logged    string
}

func runSandboxStop(backend string, fields *beads.AgentFields, readErr error) sandboxStopRun {
	var r sandboxStopRun
	var logged bytes.Buffer
	e := sandboxSessionEnd{
		fields: func(_, _, _ string) (*beads.AgentFields, error) { r.reads++; return fields, readErr },
		schedule: func(s string, d time.Duration) error {
			r.scheduled = append(r.scheduled, s)
			r.delay = d
			return nil
		},
		log: &logged,
		// No file-mode seat: a row whose fields do not say finished must not read
		// this process's directory and git HEAD, so the answer never depends on
		// where the test runs.
		fileSeat: func() (string, string, error) { return "", "", nil },
	}
	r.ended = endSandboxSessionIfDone(e, stopEnv(map[string]string{"GT_SESSION_BACKEND": backend}), "/town", "gastown", "capable", "gt-capable")
	r.logged = logged.String()
	return r
}

// A sandbox polecat's session is ended only after a clean, pushed completion;
// everything else keeps it, because the sandbox clone holds the only copy of
// work that is not on origin. Every backend meets every agent bead state, and
// only openshell with a clean completion ends the session, once.
func TestEndSandboxSessionIfDone(t *testing.T) {
	t.Parallel()
	clean := beads.AgentFields{AgentState: "done", CleanupStatus: "clean", ExitType: "COMPLETED"}
	with := func(edit func(*beads.AgentFields)) *beads.AgentFields {
		f := clean
		edit(&f)
		return &f
	}
	states := []struct {
		name    string
		fields  *beads.AgentFields
		readErr error
		ends    bool
		logPart string // what the log says when the session is left
	}{
		{"done_clean", &clean, nil, true, ""},
		{"no_exit_type", with(func(f *beads.AgentFields) { f.ExitType = "" }), nil, true, ""},
		{"working", with(func(f *beads.AgentFields) { f.AgentState = "working" }), nil, false, `agent_state is "working"`},
		{"stuck_escalated", with(func(f *beads.AgentFields) { f.AgentState = "stuck"; f.ExitType = "ESCALATED" }), nil, true, ""},
		{"stuck_deferred", with(func(f *beads.AgentFields) { f.AgentState = "stuck"; f.ExitType = "DEFERRED" }), nil, true, ""},
		{"stuck_deferred_unpushed", with(func(f *beads.AgentFields) {
			f.AgentState = "stuck"
			f.ExitType = "DEFERRED"
			f.CleanupStatus = "has_unpushed"
		}), nil, false, `cleanup_status is "has_unpushed"`},
		{"stuck_deferred_hooked", with(func(f *beads.AgentFields) { f.AgentState = "stuck"; f.ExitType = "DEFERRED"; f.HookBead = "gt-x" }), nil, false, "hook_bead gt-x is still set"},
		{"stuck_no_exit_type", with(func(f *beads.AgentFields) { f.AgentState = "stuck"; f.ExitType = "" }), nil, false, `agent_state is "stuck"`},
		{"done_but_exit_escalated", with(func(f *beads.AgentFields) { f.ExitType = "ESCALATED" }), nil, false, "exit_type is ESCALATED"},
		{"has_unpushed", with(func(f *beads.AgentFields) { f.CleanupStatus = "has_unpushed" }), nil, false, `cleanup_status is "has_unpushed"`},
		{"has_uncommitted", with(func(f *beads.AgentFields) { f.CleanupStatus = "has_uncommitted" }), nil, false, `cleanup_status is "has_uncommitted"`},
		{"has_stash", with(func(f *beads.AgentFields) { f.CleanupStatus = "has_stash" }), nil, false, `cleanup_status is "has_stash"`},
		{"unknown_cleanup", with(func(f *beads.AgentFields) { f.CleanupStatus = "" }), nil, false, `cleanup_status is ""`},
		{"hook_still_set", with(func(f *beads.AgentFields) { f.HookBead = "gt-x" }), nil, false, "hook_bead gt-x is still set"},
		{"missing", nil, nil, false, "no seat record"},
		{"unreadable", nil, errors.New("dolt unreachable"), false, "dolt unreachable"},
	}
	backends := []string{session.BackendOpenShell, session.BackendTmux, ""} // "" is a host session with no backend set
	for _, backend := range backends {
		label := backend
		if label == "" {
			label = "host"
		}
		for _, st := range states {
			t.Run(fmt.Sprintf("%s/%s", label, st.name), func(t *testing.T) {
				t.Parallel()
				want := backend == session.BackendOpenShell && st.ends
				r := runSandboxStop(backend, st.fields, st.readErr)
				if r.ended != want {
					t.Fatalf("endSandboxSessionIfDone = %v, want %v (log %q)", r.ended, want, r.logged)
				}
				// A host session is not a sandbox: it returns before the agent bead
				// is read, which is what keeps the every-Stop call free.
				wantReads := 0
				if backend == session.BackendOpenShell {
					wantReads = 1
				}
				if r.reads != wantReads {
					t.Errorf("agent bead read %d time(s), want %d", r.reads, wantReads)
				}
				switch {
				case want:
					if len(r.scheduled) != 1 || r.scheduled[0] != "gt-capable" || r.delay != sandboxEndDelay {
						t.Errorf("scheduled %v after %s, want [gt-capable] after %s", r.scheduled, r.delay, sandboxEndDelay)
					}
					if !strings.Contains(r.logged, "ending session gt-capable") {
						t.Errorf("no log line naming the session: %q", r.logged)
					}
				case len(r.scheduled) != 0:
					t.Errorf("a session end was scheduled: %v", r.scheduled)
				case backend == session.BackendOpenShell && !strings.Contains(r.logged, st.logPart):
					t.Errorf("a sandbox session was left without saying why (want %q): %q", st.logPart, r.logged)
				case backend != session.BackendOpenShell && r.logged != "":
					t.Errorf("a host session logged: %q", r.logged)
				}
			})
		}
	}
}

// TestAgentBeadRetireStopHookNeedsRecord: a silent intent record refuses the stop without reading an agent bead.
func TestAgentBeadRetireStopHookNeedsRecord(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	e := sandboxSessionEnd{schedule: func(string, time.Duration) error { return nil }, log: &logged, fileSeat: func() (string, string, error) { return "", "", nil }}
	if endSandboxSessionIfDone(e, stopEnv(map[string]string{"GT_SESSION_BACKEND": session.BackendOpenShell}), t.TempDir(), "gastown", "ember", "gt-ember") {
		t.Fatal("a silent record cleared the sandbox stop")
	}
	if !strings.Contains(logged.String(), "no seat record") {
		t.Errorf("log %q, want the no-seat-record refusal", logged.String())
	}
}

// A kill that cannot be scheduled is reported and does not count as ended.
func TestEndSandboxSessionIfDoneReportsAScheduleFailure(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	e := sandboxSessionEnd{
		fields: func(_, _, _ string) (*beads.AgentFields, error) {
			return &beads.AgentFields{AgentState: "done", CleanupStatus: "clean"}, nil
		},
		schedule: func(string, time.Duration) error { return errors.New("fork failed") },
		log:      &logged,
	}
	if endSandboxSessionIfDone(e, stopEnv(map[string]string{"GT_SESSION_BACKEND": "openshell"}), "/town", "gastown", "capable", "gt-capable") {
		t.Fatal("reported ended although the kill could not be scheduled")
	}
	if !strings.Contains(logged.String(), "could not schedule") || !strings.Contains(logged.String(), "fork failed") {
		t.Errorf("failure not reported: %q", logged.String())
	}
}

// The heartbeat says gt done already ran only when it is exiting or idle; a
// working polecat, one with a v1 heartbeat and none at all are not done.
func TestPolecatStopGtDoneRan(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		hb   *polecat.SessionHeartbeat
		done bool
	}{
		{"exiting_after_gt_done", &polecat.SessionHeartbeat{State: polecat.HeartbeatExiting}, true},
		{"idle", &polecat.SessionHeartbeat{State: polecat.HeartbeatIdle}, true},
		{"working", &polecat.SessionHeartbeat{State: polecat.HeartbeatWorking}, false},
		{"v1_heartbeat_without_state", &polecat.SessionHeartbeat{}, false},
		{"no_heartbeat", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := polecatStopGtDoneRan(tc.hb); got != tc.done {
				t.Errorf("polecatStopGtDoneRan = %v, want %v", got, tc.done)
			}
		})
	}
}

// A sandbox polecat that finished cleanly has its session ended even when the
// heartbeat reads working: later tool calls reset the heartbeat after gt done,
// while the agent bead stays done, clean and COMPLETED. When the sandbox end
// declines, the heartbeat decides as before.
func TestPolecatStopFinishedEndsASandboxSessionWhateverTheHeartbeatSays(t *testing.T) {
	t.Parallel()
	working := &polecat.SessionHeartbeat{State: polecat.HeartbeatWorking}
	exiting := &polecat.SessionHeartbeat{State: polecat.HeartbeatExiting}
	cases := []struct {
		name    string
		hb      *polecat.SessionHeartbeat
		ends    bool
		want    bool
		wantEnd int
	}{
		{"sandbox_ends_while_heartbeat_says_working", working, true, true, 1},
		{"sandbox_ends_with_no_heartbeat", nil, true, true, 1},
		{"no_sandbox_end_and_heartbeat_working", working, false, false, 1},
		{"no_sandbox_end_and_heartbeat_exiting", exiting, false, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			got := polecatStopFinished(tc.hb, func() bool { calls++; return tc.ends })
			if got != tc.want || calls != tc.wantEnd {
				t.Errorf("polecatStopFinished = %v after %d end attempts, want %v after %d", got, calls, tc.want, tc.wantEnd)
			}
		})
	}
}

// The Stop hook runs its sandbox end on every Stop invocation. A host session
// reaches the heartbeat without reading the agent bead. A sandbox whose kill
// cannot be scheduled is not reported ended, so the heartbeat decides, as it
// does for a host session.
func TestPolecatStopFinishedSandboxEnd(t *testing.T) {
	t.Parallel()
	clean := &beads.AgentFields{AgentState: "done", CleanupStatus: "clean", ExitType: "COMPLETED"}
	working := &polecat.SessionHeartbeat{State: polecat.HeartbeatWorking}
	exiting := &polecat.SessionHeartbeat{State: polecat.HeartbeatExiting}
	cases := []struct {
		name        string
		backend     string
		scheduleErr error
		hb          *polecat.SessionHeartbeat
		want        bool
		wantReads   int
		wantScheds  int
	}{
		{"host_working_heartbeat", "", nil, working, false, 0, 0},
		{"host_exiting_heartbeat", "", nil, exiting, true, 0, 0},
		{"sandbox_ends_whatever_the_heartbeat_says", session.BackendOpenShell, nil, working, true, 1, 1},
		{"sandbox_schedule_failure_with_working_heartbeat", session.BackendOpenShell, errors.New("fork failed"), working, false, 1, 1},
		{"sandbox_schedule_failure_falls_back_to_the_heartbeat", session.BackendOpenShell, errors.New("fork failed"), exiting, true, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			reads, scheds := 0, 0
			e := sandboxSessionEnd{
				fields: func(_, _, _ string) (*beads.AgentFields, error) {
					reads++
					return clean, nil
				},
				schedule: func(string, time.Duration) error {
					scheds++
					return tc.scheduleErr
				},
				log: &logged,
			}
			end := polecatStopSandboxEnd(e, stopEnv(map[string]string{"GT_SESSION_BACKEND": tc.backend}), "/town", "gastown", "capable", "gt-capable")
			if got := polecatStopFinished(tc.hb, end); got != tc.want {
				t.Errorf("polecatStopFinished = %v, want %v (log %q)", got, tc.want, logged.String())
			}
			if reads != tc.wantReads || scheds != tc.wantScheds {
				t.Errorf("agent bead reads = %d and schedule attempts = %d, want %d and %d", reads, scheds, tc.wantReads, tc.wantScheds)
			}
		})
	}
}

// A fractional delay reaches sleep whole rather than truncated to zero.
func TestSandboxKillCommandKeepsAFractionalDelay(t *testing.T) {
	t.Parallel()
	cmd := sandboxKillCommand("gt-capable", 1500*time.Millisecond)
	if got := cmd.Args[len(cmd.Args)-1]; got != "1.5" {
		t.Errorf("delay argument = %q, want 1.5 (args %q)", got, cmd.Args)
	}
}

// fileSeatStop is one endSandboxSessionIfDone call of a file-mode seat: the agent
// fields it reads and the result.json in its seat root ("" writes none).
type fileSeatStop struct {
	fields  *beads.AgentFields
	readErr error
	result  string
}

// fileSeatStopRun records one fileSeatStop: the ended answer, how often the
// file-mode seam was asked, what was scheduled, and the log.
type fileSeatStopRun struct {
	ended     bool
	seatCalls int
	scheduled []string
	logged    string
}

// runFileSeatStop calls endSandboxSessionIfDone with the file-mode seam answering
// a seat root under t.TempDir() at HEAD abc123.
func runFileSeatStop(t *testing.T, in fileSeatStop) fileSeatStopRun {
	t.Helper()
	root := t.TempDir()
	if in.result != "" {
		dir := filepath.Join(root, outbox.Dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, outbox.ResultFile), []byte(in.result), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var r fileSeatStopRun
	var logged bytes.Buffer
	e := sandboxSessionEnd{
		fields: func(_, _, _ string) (*beads.AgentFields, error) { return in.fields, in.readErr },
		schedule: func(s string, _ time.Duration) error {
			r.scheduled = append(r.scheduled, s)
			return nil
		},
		log: &logged,
		fileSeat: func() (string, string, error) {
			r.seatCalls++
			return root, "abc123", nil
		},
	}
	r.ended = endSandboxSessionIfDone(e, stopEnv(map[string]string{"GT_SESSION_BACKEND": session.BackendOpenShell}), "/town", "gastown", "capable", "gt-capable")
	r.logged = logged.String()
	return r
}

const fileSeatSubmittedResult = `{"status":"done","submission":{"head":"abc123"}}`

// A file-mode seat whose fields do not say finished ends when its outbox shows
// its work submitted at its HEAD, and the log names that HEAD.
func TestEndSandboxSessionIfDoneFileSeatSubmittedAfterFieldReason(t *testing.T) {
	t.Parallel()
	r := runFileSeatStop(t, fileSeatStop{
		fields: &beads.AgentFields{AgentState: "working"},
		result: fileSeatSubmittedResult,
	})
	if !r.ended || r.seatCalls != 1 || len(r.scheduled) != 1 || r.scheduled[0] != "gt-capable" {
		t.Fatalf("ended=%v seatCalls=%d scheduled=%v, want ended once for gt-capable", r.ended, r.seatCalls, r.scheduled)
	}
	want := "polecat-stop-check: file-mode seat submitted at abc123; ending session gt-capable in 10s so the sandbox can be deleted\n"
	if r.logged != want {
		t.Errorf("log = %q, want %q", r.logged, want)
	}
}

// A file-mode seat whose fields cannot be read ends the same way when its outbox
// shows it submitted at its HEAD.
func TestEndSandboxSessionIfDoneFileSeatSubmittedAfterFieldReadError(t *testing.T) {
	t.Parallel()
	r := runFileSeatStop(t, fileSeatStop{
		readErr: errors.New("dolt unreachable"),
		result:  fileSeatSubmittedResult,
	})
	if !r.ended || r.seatCalls != 1 || len(r.scheduled) != 1 {
		t.Fatalf("ended=%v seatCalls=%d scheduled=%v, want ended once", r.ended, r.seatCalls, r.scheduled)
	}
	want := "polecat-stop-check: file-mode seat submitted at abc123; ending session gt-capable in 10s so the sandbox can be deleted\n"
	if r.logged != want {
		t.Errorf("log = %q, want %q", r.logged, want)
	}
}

// Fields that say finished end the session as they always have, and never ask
// the file-mode seam.
func TestEndSandboxSessionIfDoneFileSeatFieldsFinishedGuard(t *testing.T) {
	t.Parallel()
	r := runFileSeatStop(t, fileSeatStop{
		fields: &beads.AgentFields{AgentState: "done", CleanupStatus: "clean", ExitType: "COMPLETED"},
		result: fileSeatSubmittedResult,
	})
	if !r.ended {
		t.Fatalf("ended = false, want true (log %q)", r.logged)
	}
	if r.seatCalls != 0 {
		t.Errorf("file-mode seam asked %d time(s), want 0", r.seatCalls)
	}
	if !strings.Contains(r.logged, "gt done completed and the branch is pushed") {
		t.Errorf("log = %q, want the gt done line", r.logged)
	}
}

// A file-mode seat whose outbox does not show it submitted at its HEAD is left
// with the field reason as its only log line.
func TestEndSandboxSessionIfDoneFileSeatNotSubmitted(t *testing.T) {
	t.Parallel()
	r := runFileSeatStop(t, fileSeatStop{
		fields: &beads.AgentFields{AgentState: "working"},
		result: `{"status":"working","submission":{"head":"abc123"}}`,
	})
	if r.ended || len(r.scheduled) != 0 || r.seatCalls != 2 {
		t.Fatalf("ended=%v scheduled=%v seatCalls=%d, want left alone after two seam calls", r.ended, r.scheduled, r.seatCalls)
	}
	want := "polecat-stop-check: leaving session gt-capable: agent_state is \"working\", not done\n"
	if r.logged != want {
		t.Errorf("log = %q, want %q", r.logged, want)
	}
}

// A file-mode seat that deferred has its session ended so its outbox result can
// be applied; a deferred result holding a submission head leaves it open.
func TestEndSandboxSessionIfDoneFileSeatDeferred(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, result string
		ended        bool
		log          string
	}{
		{"deferred", `{"status":"deferred"}`, true, "polecat-stop-check: file-mode seat deferred; ending session gt-capable in 10s so its outbox result can be applied\n"},
		{"deferred_with_submission_head", `{"status":"deferred","submission":{"head":"abc123"}}`, false, "polecat-stop-check: leaving session gt-capable: agent_state is \"working\", not done\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := runFileSeatStop(t, fileSeatStop{fields: &beads.AgentFields{AgentState: "working"}, result: tc.result})
			if r.ended != tc.ended || r.seatCalls != 2 || (len(r.scheduled) == 1) != tc.ended || (tc.ended && r.scheduled[0] != "gt-capable") {
				t.Fatalf("ended=%v seatCalls=%d scheduled=%v, want ended=%v for gt-capable", r.ended, r.seatCalls, r.scheduled, tc.ended)
			}
			if r.logged != tc.log {
				t.Errorf("log = %q, want %q", r.logged, tc.log)
			}
		})
	}
}
