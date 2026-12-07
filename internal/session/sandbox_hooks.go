package session

import (
	"context"
	"errors"
	"fmt"

	"github.com/steveyegge/gastown/internal/liveness"
	"github.com/steveyegge/gastown/internal/sandbox"
)

// ErrNothingToPush is what a SandboxPusher returns when the sandbox is already
// gone: no commits remain to push, which is not the same as a push that ran.
var ErrNothingToPush = errors.New("sandbox already gone: nothing to push")

// ErrNoSandboxGitExec is the refusal a caller gets when no in-sandbox git
// runner is linked into this binary. A caller must not fall back to the host
// worktree for a sandbox seat: that worktree is a stub holding none of the
// seat's work.
var ErrNoSandboxGitExec = errors.New("no sandbox git runner is linked into this binary")

// The openshell implementation sets these hooks when it is linked in.
// They are package variables rather than an injected object because the
// implementation is an optional link-time dependency of this package's
// callers (the daemon, gt sling, gt polecat), the same way NewOpenShellBackend
// is: every entry point that needs them takes an explicit function too
// (CleanupSandboxWith, ResolveWith), and tests inject through those.
var (
	// SandboxDeleter deletes the sandbox a record describes. Nil means the
	// record is removed but the sandbox is left for the operator.
	SandboxDeleter func(townRoot string, rec SandboxRecord) error
	// SandboxDeleterStoppingOnCopyFailure deletes the sandbox a record
	// describes as SandboxDeleter does, but a seat's transcripts that cannot be
	// copied out return an error and keep the sandbox. Nil means no such
	// deleter is linked.
	SandboxDeleterStoppingOnCopyFailure func(townRoot string, rec SandboxRecord) error
	// SandboxPusher pushes the commits a sandbox's clone holds to origin, so a
	// stop can delete the sandbox without losing them (gt-hwpfq). Nil means
	// nothing can be pushed, and the caller keeps the sandbox.
	SandboxPusher func(townRoot string, rec SandboxRecord) error
	// SandboxLiveness assesses a sandboxed session where it lives (the
	// transcript is inside the sandbox). Nil leaves a sandboxed session's
	// verdict Unknown: the host probe's transcript read would not see it.
	SandboxLiveness func(townRoot string, rec SandboxRecord, in liveness.Input) liveness.Result
	// SandboxGitExec builds a runner that executes git inside rec's sandbox,
	// in the clone directory it is given, and returns what git wrote to
	// stdout. A sandbox that is already gone returns ErrNothingToPush. Nil
	// means no runner can save a sandbox seat's work, so SandboxGitRunner
	// refuses rather than read the host stub.
	SandboxGitExec func(townRoot string, rec SandboxRecord) func(dir string, args ...string) ([]byte, error)
)

// SandboxGitRunner is the in-sandbox git runner for rec: through the linked
// SandboxGitExec, or ErrNoSandboxGitExec when no runner is linked or the link
// builds none. The runner runs one git command per call in dir inside the
// sandbox; its refusal rules are the implementation's.
func SandboxGitRunner(townRoot string, rec SandboxRecord) (func(dir string, args ...string) ([]byte, error), error) {
	return sandboxGitRunner(SandboxGitExec, townRoot, rec)
}

func sandboxGitRunner(linked func(townRoot string, rec SandboxRecord) func(dir string, args ...string) ([]byte, error), townRoot string, rec SandboxRecord) (func(dir string, args ...string) ([]byte, error), error) {
	if linked == nil {
		return nil, ErrNoSandboxGitExec
	}
	runner := linked(townRoot, rec)
	if runner == nil {
		return nil, ErrNoSandboxGitExec
	}
	return runner, nil
}

// CleanupSandboxWith removes what a sandboxed session left: the sandbox
// itself through deleter, then its registry record and routed client. A
// session without a record is a host session and nothing happens. Callers
// run it after the session's processes were killed (the kill is routed), and
// pass SandboxDeleter unless they have a deleter of their own; nil leaves the
// sandbox and drops the record.
func CleanupSandboxWith(deleter func(townRoot string, rec SandboxRecord) error, townRoot, session string) error {
	rec, ok, err := ReadSandboxRecord(townRoot, session)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return CleanupSandboxWithRecord(deleter, townRoot, session, rec)
}

// CleanupSandboxWithRecord is CleanupSandboxWith for a caller that already read
// the record: the same deletion over rec, without reading it again, so the
// sandbox removed is the one the caller saw.
func CleanupSandboxWithRecord(deleter func(townRoot string, rec SandboxRecord) error, townRoot, session string, rec SandboxRecord) error {
	if deleter != nil {
		if err := deleter(townRoot, rec); err != nil {
			return fmt.Errorf("deleting sandbox %s: %w", session, err)
		}
	}
	routing.forget(session)
	return RemoveSandboxRecord(townRoot, session)
}

// CleanupErroredSandbox is CleanupSandboxWith for a seat whose session is already
// gone, when its sandbox may have failed under it (gt-jhoi1). The record's sandbox
// is deleted, and its record dropped, only when the gateway reports that sandbox
// in a terminal failure phase, so the seat name is free for the next dispatch.
// Any other phase and a session with no record leave the record alone. A sandbox
// the gateway no longer has, and a gateway that cannot answer, are errors, never
// a phase: a stale record is named, so the caller can report it, and the record
// itself stays for the patrol to drop. The bool reports whether the record was
// removed.
func CleanupErroredSandbox(status func(gateway, name string) (sandbox.Status, error), deleter func(townRoot string, rec SandboxRecord) error, townRoot, session string) (bool, error) {
	rec, ok, err := ReadSandboxRecord(townRoot, session)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return CleanupErroredSandboxWithRecord(status, deleter, townRoot, session, rec)
}

// CleanupErroredSandboxWithRecord is CleanupErroredSandbox over a record the
// caller already read, or built for a seat whose record is gone. It asks
// rec.Gateway for session's sandbox and deletes it only in a terminal failure
// phase, as CleanupErroredSandbox does (gt-jhoi1).
func CleanupErroredSandboxWithRecord(status func(gateway, name string) (sandbox.Status, error), deleter func(townRoot string, rec SandboxRecord) error, townRoot, session string, rec SandboxRecord) (bool, error) {
	st, err := status(rec.Gateway, session)
	if isSandboxNotFound(err) {
		return false, fmt.Errorf("gateway %q has no sandbox %s: any record of it is left for the patrol to drop", rec.Gateway, session)
	}
	if err != nil {
		return false, fmt.Errorf("asking gateway %q for sandbox %s: %w", rec.Gateway, session, err)
	}
	if !sandboxPhaseTerminal(st.Phase) {
		return false, nil
	}
	// A nil deleter would drop the record and leave the failed sandbox behind, so
	// it is a refusal rather than a cleanup.
	if deleter == nil {
		return false, fmt.Errorf("sandbox %s is in phase %s, but no sandbox deleter is linked", session, st.Phase)
	}
	if err := CleanupSandboxWithRecord(deleter, townRoot, session, rec); err != nil {
		return false, err
	}
	return true, nil
}

// GatewaySandboxPhase asks gateway ("" is the default gateway) for the sandbox
// called name, bounded by sandboxPhaseTimeout so a hung gateway cannot hold a
// stop or a seat end. Callers pass it as CleanupErroredSandbox's status.
func GatewaySandboxPhase(gateway, name string) (sandbox.Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sandboxPhaseTimeout)
	defer cancel()
	return (&sandbox.CLI{Gateway: gateway}).Get(ctx, name)
}

// SandboxPhaseFailed reports whether a gateway phase is a terminal failure that
// the sandbox does not leave on its own (see sandboxPhaseTerminal).
func SandboxPhaseFailed(phase string) bool {
	return sandboxPhaseTerminal(phase)
}

// IsSandboxed reports whether session's record exists; a registry that
// cannot be read is an error, not "no".
func IsSandboxed(townRoot, session string) (bool, error) {
	_, ok, err := ReadSandboxRecord(townRoot, session)
	return ok, err
}

// AssessWhereItLives runs the liveness assessment for in.Session: through
// SandboxLiveness when the session is sandboxed and the hook is set, else
// through host (whose tmux probes route to the sandbox on their own).
func AssessWhereItLives(townRoot string, host liveness.Probe, in liveness.Input) liveness.Result {
	return assessWhereItLivesWith(SandboxLiveness, townRoot, host, in)
}

func assessWhereItLivesWith(sandboxed func(string, SandboxRecord, liveness.Input) liveness.Result, townRoot string, host liveness.Probe, in liveness.Input) liveness.Result {
	rec, ok, err := ReadSandboxRecord(townRoot, in.Session)
	if err != nil {
		// Not answered: a registry that cannot be read must not turn into a
		// host verdict on a session that may live in a sandbox.
		return liveness.Result{Verdict: liveness.Unknown, Reason: "sandbox registry unreadable", Err: err}
	}
	if ok {
		if sandboxed == nil {
			return liveness.Result{Verdict: liveness.Unknown, Reason: "sandboxed session, no sandbox liveness linked"}
		}
		return sandboxed(townRoot, rec, in)
	}
	return liveness.Assess(host, in)
}
