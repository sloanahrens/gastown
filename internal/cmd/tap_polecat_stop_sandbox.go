package cmd

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// sandboxEndDelay is how long after the Stop hook the agent's tmux session is
// killed: long enough for the hook to return and the agent to print its summary.
const sandboxEndDelay = 10 * time.Second

// sandboxSessionEnd is what ending a finished sandbox polecat's session reads
// and does. The zero value is the real process.
type sandboxSessionEnd struct {
	// fields reads the polecat's seat fields from its intent record; nil is
	// readSeatAgentFields.
	fields func(townRoot, rig, polecat string) (*beads.AgentFields, error)
	// schedule kills the agent's tmux session after delay, detached from the
	// hook; nil starts a detached shell.
	schedule func(sessionName string, delay time.Duration) error
	// log receives the one line saying what happened; nil is stderr.
	log io.Writer
	// fileSeat answers the file-mode seat root and its worktree HEAD; nil is
	// fileSeatFrom(os.Getwd, git.NewGit(dir).Rev("HEAD")).
	fileSeat func() (root, head string, err error)
}

// logf writes one polecat-stop-check line to e.log.
func (e sandboxSessionEnd) logf(format string, args ...any) {
	w := e.log
	if w == nil {
		w = os.Stderr
	}
	fmt.Fprintf(w, "polecat-stop-check: "+format+"\n", args...)
}

// endSandboxSessionIfDone ends the agent's tmux session in a sandbox once gt done
// completed cleanly, so the sandbox's main process, which waits on that session,
// exits and the gateway deletes the sandbox. It reports whether it scheduled the
// end. A host session, a polecat that has not finished, or one that still holds
// unpushed work, is left alone: the sandbox clone holds the only copy of that
// work. A file-mode seat has no agent fields to say it finished, so when they do
// not say so, its own outbox showing its work submitted at its HEAD, or its
// outbox result deferred with no submission head, ends it instead. A sandbox
// session it leaves is logged with the reason, so a sandbox that stays up can be
// explained.
func endSandboxSessionIfDone(e sandboxSessionEnd, getenv func(string) string, townRoot, rig, polecatName, sessionName string) bool {
	if getenv("GT_SESSION_BACKEND") != session.BackendOpenShell {
		return false
	}
	read := e.fields
	if read == nil {
		read = readSeatAgentFields
	}
	schedule := e.schedule
	if schedule == nil {
		schedule = scheduleSandboxSessionKill
	}
	// endSession is the one path to the kill, for the field answer and the
	// file-mode answer alike: only the line it logs differs.
	endSession := func(format string, args ...any) bool {
		if err := schedule(sessionName, sandboxEndDelay); err != nil {
			e.logf("could not schedule the end of session %s: %v", sessionName, err)
			return false
		}
		e.logf(format, args...)
		return true
	}
	fields, err := read(townRoot, rig, polecatName)
	var left string // why the fields do not end the session, or "" when they do
	if err != nil {
		left = fmt.Sprintf("could not read the seat fields of %s/%s: %v", rig, polecatName, err)
	} else {
		left = sandboxPolecatNotFinished(fields)
	}
	if left == "" {
		return endSession("gt done completed and the branch is pushed; ending session %s in %s so the sandbox can be deleted", sessionName, sandboxEndDelay)
	}
	if head, submitted := e.fileSeatSubmitted(); submitted {
		return endSession("file-mode seat submitted at %s; ending session %s in %s so the sandbox can be deleted", head, sessionName, sandboxEndDelay)
	}
	if e.fileSeatDeferred() {
		return endSession("file-mode seat deferred; ending session %s in %s so its outbox result can be applied", sessionName, sandboxEndDelay)
	}
	e.logf("leaving session %s: %s", sessionName, left)
	return false
}

// finalStuckExit reports whether f is the record gt done writes for a final
// DEFERRED or ESCALATED exit. The work bead stays hooked for the resume, so the
// daemon never deletes the sandbox; ending the session is what frees the seat
// (gt-e0pq6).
func finalStuckExit(f *beads.AgentFields) bool {
	return f.AgentState == string(beads.AgentStateStuck) && (f.ExitType == "DEFERRED" || f.ExitType == "ESCALATED")
}

// sandboxPolecatNotFinished returns why a polecat's session may not end, or ""
// when it may: its gt done finished (completed, or a final DEFERRED or ESCALATED
// exit) with no work bead still hooked and the cleanup report clean.
func sandboxPolecatNotFinished(f *beads.AgentFields) string {
	switch {
	case f == nil:
		return "no seat record"
	case f.AgentState != string(beads.AgentStateDone) && !finalStuckExit(f):
		return fmt.Sprintf("agent_state is %q, not done", f.AgentState)
	case f.HookBead != "":
		return fmt.Sprintf("hook_bead %s is still set", f.HookBead)
	case f.CleanupStatus != string(polecat.CleanupClean):
		return fmt.Sprintf("cleanup_status is %q, not clean, and the sandbox clone may hold the only copy of the work", f.CleanupStatus)
	case !finalStuckExit(f) && f.ExitType != "" && f.ExitType != "COMPLETED":
		return fmt.Sprintf("exit_type is %s, not COMPLETED", f.ExitType)
	}
	return ""
}

// readSeatAgentFields answers the polecat's seat fields from its intent record
// alone; a silent record is a seat with no fields.
func readSeatAgentFields(townRoot, rig, polecatName string) (*beads.AgentFields, error) {
	return seatFieldsFromRecord(townRoot, rig, polecatName, nil, nil)
}

// seatFieldsFromRecord answers the polecat's fields from its intent record when
// it answers, else from the agent bead with its read error. A finished seat's
// answer carries no hook bead: its record names its submitted work (gt-92wsly).
func seatFieldsFromRecord(townRoot, rig, polecatName string, beadFields *beads.AgentFields, beadErr error) (*beads.AgentFields, error) {
	// The record's facts say whether it answers; when they do not, the bead's
	// fields and its read error are the answer.
	facts, err := seatfacts.Read(townRoot, supervisor.IntentSeat(supervisor.SeatFor(rig, constants.RolePolecat, polecatName)))
	if err != nil {
		return nil, err
	}
	fields, err := townSeatAgentFields(townRoot, rig, polecatName, beadFields)
	if err != nil {
		return nil, err
	}
	if _, answered := polecat.AgentFieldsFromFacts(facts); !answered { // silent: the bead answers, with its read error
		return beadFields, beadErr
	}
	if fields.AgentState == string(beads.AgentStateDone) || finalStuckExit(fields) {
		fields.HookBead = ""
	}
	return fields, nil
}

// sandboxKillScript waits "$2" seconds, then kills session "$1" in the sandbox's
// tmux server. Both are positional arguments, never spliced into the script.
const sandboxKillScript = `sleep "$2"; tmux -L ` + session.SandboxTmuxSocket + ` kill-session -t "$1"`

// sandboxKillCommand is the shell that ends sessionName after delay.
func sandboxKillCommand(sessionName string, delay time.Duration) *exec.Cmd {
	secs := strconv.FormatFloat(delay.Seconds(), 'f', -1, 64)
	cmd := exec.Command("sh", "-c", sandboxKillScript, "sh", sessionName, secs) //nolint:gosec // G204: fixed script, values passed as arguments
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}                        // its own session, so the hook's exit does not take it down
	return cmd
}

// scheduleSandboxSessionKill starts that shell detached from this hook and does
// not wait for it.
func scheduleSandboxSessionKill(sessionName string, delay time.Duration) error {
	cmd := sandboxKillCommand(sessionName, delay)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
