package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/liveness"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/seattoken"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/tmux"
)

func init() {
	SandboxDeleter = deleteSandboxRecord
	SandboxDeleterStoppingOnCopyFailure = deleteSandboxRecordStoppingOnCopyFailure
	SandboxPusher = pushSandboxRecord
	SandboxLiveness = sampleSandboxRecord
	SandboxGitExec = sandboxGitExecRecord
	SandboxTaskRefresher = refreshSandboxTask
}

// deleteSandboxRecord is SandboxDeleter: the sandbox a registry record names,
// deleted from the record alone so cleanup and the daemon need no Prepare. It
// ends the record's seat token as Delete does, so a patrol cleanup revokes too.
func deleteSandboxRecord(townRoot string, rec SandboxRecord) error {
	return recordBackend(townRoot, rec).deleteRecorded(rec)
}

// deleteSandboxRecordStoppingOnCopyFailure is
// SandboxDeleterStoppingOnCopyFailure: deleteSandboxRecord, except that a
// failed transcript copy is returned and keeps the sandbox.
func deleteSandboxRecordStoppingOnCopyFailure(townRoot string, rec SandboxRecord) error {
	return recordBackend(townRoot, rec).deleteRecordedStoppingOnCopyFailure(rec)
}

// pushSandboxRecord is SandboxPusher: the record's clone branch pushed to origin
// from inside its sandbox.
func pushSandboxRecord(townRoot string, rec SandboxRecord) error {
	return recordBackend(townRoot, rec).pushWork(rec)
}

// sandboxGitExecRecord is SandboxGitExec: git in a record's sandbox clone, run
// through the backend the record alone describes.
func sandboxGitExecRecord(townRoot string, rec SandboxRecord) func(dir string, args ...string) ([]byte, error) {
	return recordBackend(townRoot, rec).sandboxGitExec(rec)
}

// sandboxPushTimeout bounds the push a stop makes before it deletes a sandbox.
const sandboxPushTimeout = 2 * time.Minute

// pushWork pushes rec's clone branch from inside its sandbox, where the clone
// and its Forgejo credential helper live. A sandbox that is already gone returns
// ErrNothingToPush. A record written before WorkDir and Branch were recorded
// still locates its clone by the path a polecat worktree takes, and reads the
// branch from that clone, so its sandbox can be stopped (gt-hwpfq).
func (b *openshellBackend) pushWork(rec SandboxRecord) error {
	dir, err := cloneDir(rec)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), sandboxPushTimeout)
	defer cancel()
	branch := rec.Branch
	if branch == "" {
		out, err := b.cloneGit(ctx, rec, dir, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil {
			return err
		}
		branch = strings.TrimSpace(string(out))
	}
	if !ValidCloneBranch(branch) {
		return fmt.Errorf("sandbox %s: clone branch %q is not a branch name, so nothing is pushed", rec.Session, branch)
	}
	if _, err := b.cloneGit(ctx, rec, dir, "push", "origin", branch); err != nil {
		if !isNonFastForwardRejection(err) {
			return fmt.Errorf("pushing %s: %w", branch, err)
		}
		return b.refusedPush(ctx, rec, dir, branch, err)
	}
	return nil
}

// pushEndedSeat pushes the clone branch of the ended sandbox holding the seat
// name, from inside it, before Prepare's host push and replace (gt-sqpy5w). The
// replace deletes only a sandbox whose ended marker is present, so the push runs
// exactly when that delete would follow. Another gateway or sandbox is left to
// replaceEndedSeat's refusal.
func (b *openshellBackend) pushEndedSeat(name string) error {
	rec, ok, err := ReadSandboxRecord(b.townRoot, name)
	// A record that cannot be read is nothing to push here, as a missing one is:
	// replaceEndedSeat reads the same record and refuses to delete a held sandbox
	// it cannot read, so no commit is lost.
	if err != nil || !ok || rec.Gateway != b.profile.Gateway || rec.Session != name {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), sandboxPhaseTimeout)
	defer cancel()
	out, _, err := b.cli.Exec(ctx, name, nil, []string{"sh", "-c", endedMarkerScript}, nil)
	if isSandboxNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("asking the sandbox holding the name for its ended marker before its push: %w", err)
	}
	if strings.TrimSpace(string(out)) != "present" {
		return nil
	}
	if err := b.pushWork(rec); err != nil && !errors.Is(err, ErrNothingToPush) {
		return err
	}
	return nil
}

// refusedPush decides a stop's push of branch that origin refused as
// non-fast-forward. The clone fetches origin's head and classifies it against
// its own (branchRelation). An origin head that holds the clone's commits
// already loses nothing, so the stop goes on. A clone head that is ahead means
// the refusal is stale, so the plain push runs again. A diverged branch whose
// own commits are all on origin under other shas loses nothing, so the stop
// goes on too (gt-625g6c). Any other diverged branch keeps the sandbox, and its
// error names the heads that differ. Nothing is forced (gt-0361s2).
func (b *openshellBackend) refusedPush(ctx context.Context, rec SandboxRecord, dir, branch string, pushErr error) error {
	if _, err := b.cloneGit(ctx, rec, dir, "fetch", "origin", branch); err != nil {
		return fmt.Errorf("pushing %s: %w; fetching origin's head to compare failed: %v", branch, pushErr, err)
	}
	local, err := b.cloneText(ctx, rec, dir, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("pushing %s: %w; reading the clone's head failed: %v", branch, pushErr, err)
	}
	remote, err := b.cloneText(ctx, rec, dir, "rev-parse", "--verify", "FETCH_HEAD")
	if err != nil {
		return fmt.Errorf("pushing %s: %w; reading origin's fetched head failed: %v", branch, pushErr, err)
	}
	rel, err := classifyBranchRelation(local, remote, func(ancestor, descendant string) (bool, error) {
		base, err := b.cloneText(ctx, rec, dir, "merge-base", ancestor, descendant)
		return base == ancestor, err
	})
	if err != nil {
		return fmt.Errorf("pushing %s: %w; comparing it with origin's head failed: %v", branch, pushErr, err)
	}
	switch rel {
	case relationEqual, relationBehind:
		return nil
	case relationAhead:
		if _, err := b.cloneGit(ctx, rec, dir, "push", "origin", branch); err != nil {
			return fmt.Errorf("pushing %s: %w", branch, err)
		}
		return nil
	}
	// A rebased clone holds its own commits under shas origin's branch never
	// saw; when they are all there by patch identity, nothing is lost.
	if b.onOriginByPatch(ctx, rec, dir, local, remote) {
		fmt.Fprintf(os.Stderr, "branch %s: local %s, origin %s: local commits are on origin by patch identity; nothing to push\n", branch, local, remote)
		return nil
	}
	d, err := b.divergenceIn(ctx, rec, dir, branch, local, remote)
	if err != nil {
		return fmt.Errorf("branch %s diverged from origin, and its divergence could not be read (%v); nothing is forced: %s", branch, err, refusalLine(pushErr.Error()))
	}
	diverged := divergedRefusal(d, pushErr)
	diverged.Sandbox = rec.Session
	return diverged
}

// divergenceIn reads the merge-base of a diverged branch in the clone, and the
// commits each side holds that the other lacks.
func (b *openshellBackend) divergenceIn(ctx context.Context, rec SandboxRecord, dir, branch, local, remote string) (divergence, error) {
	base, err := b.cloneText(ctx, rec, dir, "merge-base", local, remote)
	if err != nil {
		return divergence{}, err
	}
	localOnly, err := b.cloneCount(ctx, rec, dir, remote+".."+local)
	if err != nil {
		return divergence{}, err
	}
	remoteOnly, err := b.cloneCount(ctx, rec, dir, local+".."+remote)
	if err != nil {
		return divergence{}, err
	}
	return divergence{Branch: branch, Local: local, Remote: remote, MergeBase: base, LocalOnly: localOnly, RemoteOnly: remoteOnly}, nil
}

// cloneCount is the number of commits in revRange, counted by git in the clone.
func (b *openshellBackend) cloneCount(ctx context.Context, rec SandboxRecord, dir, revRange string) (int, error) {
	out, err := b.cloneText(ctx, rec, dir, "rev-list", "--count", revRange)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(out)
	if err != nil {
		return 0, fmt.Errorf("parsing commit count %q: %w", out, err)
	}
	return n, nil
}

// cloneText is the stdout of a git command in the clone, trimmed.
func (b *openshellBackend) cloneText(ctx context.Context, rec SandboxRecord, dir string, args ...string) (string, error) {
	out, err := b.cloneGit(ctx, rec, dir, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// cloneGit runs git in the clone at dir inside rec's sandbox. A sandbox that is
// already gone maps to ErrNothingToPush; any other failure names the git verb.
// The CLI's error already carries the command's stderr, so the stderr it returns
// is not added again; stdout is, since git can print a refusal there. Both are
// joined on one line, so a multi-line refusal reads whole in the log.
func (b *openshellBackend) cloneGit(ctx context.Context, rec SandboxRecord, dir string, args ...string) ([]byte, error) {
	argv := append([]string{"git", "-C", dir}, args...)
	out, _, err := b.cli.Exec(ctx, rec.Session, nil, argv, nil)
	if isSandboxNotFound(err) {
		return nil, ErrNothingToPush
	}
	if err != nil {
		return nil, fmt.Errorf("git %s in sandbox %s: %s", args[0], rec.Session, refusalLine(err.Error()+"\n"+string(out)))
	}
	return out, nil
}

// sandboxGitExec is the in-sandbox git runner for rec: one git command per
// call in dir, through cloneGit, so the error shape, the not-found mapping and
// the timeout are the pusher's. The runner cannot tell which argument is a
// branch, so sandboxGitRefusal checks the verb and the shape before anything is
// sent to the sandbox.
func (b *openshellBackend) sandboxGitExec(rec SandboxRecord) func(dir string, args ...string) ([]byte, error) {
	return func(dir string, args ...string) ([]byte, error) {
		if err := SandboxGitRefusal(rec, dir, args); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), sandboxPushTimeout)
		defer cancel()
		return b.cloneGit(ctx, rec, dir, args...)
	}
}

// sandboxGitRefusal is the rule sandboxGitExec applies before it sends anything
// to the sandbox. It refuses a clone directory that is empty, relative, or
// holds ".." or a newline, a first argument outside sandboxGitVerbs, and an
// argument that is an option able to change what git runs or that holds a
// newline or NUL. The one exception is the untracked-line count's grep
// (sandboxGitGrepCount), admitted only when each path it names is relative and
// holds no "..". A refusal names the sandbox and, when one is known, the git
// verb and subcommand. SandboxGitRefusal reports the same rule to a caller that
// must know which calls a sandbox seat's handle may issue (gt-fzuvn5).
func sandboxGitRefusal(rec SandboxRecord, dir string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("sandbox %s: refusing a git call with no verb", rec.Session)
	}
	verb := args[0]
	grepCount := sandboxGitGrepCount(args)
	if !grepCount && !sandboxGitVerbs[verb] {
		return fmt.Errorf("sandbox %s: refusing git verb %q: not a command the overrun save runs", rec.Session, verb)
	}
	switch {
	case dir == "":
		return fmt.Errorf("sandbox %s: refusing git %s: clone directory is empty", rec.Session, verb)
	case !path.IsAbs(dir):
		return fmt.Errorf("sandbox %s: refusing git %s: clone directory %q is not absolute", rec.Session, verb, dir)
	case strings.Contains(dir, ".."):
		return fmt.Errorf("sandbox %s: refusing git %s: clone directory %q holds ..", rec.Session, verb, dir)
	case strings.Contains(dir, "\n"):
		return fmt.Errorf("sandbox %s: refusing git %s: clone directory %q holds a newline", rec.Session, verb, dir)
	}
	if verb == "remote" && !sandboxGitRemoteRead(args) {
		if len(args) == 1 {
			return fmt.Errorf("sandbox %s: refusing git remote with no subcommand: only `remote get-url <name>` runs in a sandbox clone", rec.Session)
		}
		return fmt.Errorf("sandbox %s: refusing git remote subcommand %q: only `remote get-url <name>` runs in a sandbox clone", rec.Session, args[1])
	}
	if verb == "ls-files" && !sandboxGitLsFilesRead(args) {
		return fmt.Errorf("sandbox %s: refusing git ls-files %v: only `ls-files --others --exclude-standard -z` runs in a sandbox clone", rec.Session, args[1:])
	}
	if grepCount {
		return nil
	}
	for _, arg := range args[1:] {
		switch {
		case strings.ContainsAny(arg, "\n\x00"):
			return fmt.Errorf("sandbox %s: refusing git %s argument %q: it holds a newline or NUL", rec.Session, verb, arg)
		case sandboxGitDeniedOption(arg):
			return fmt.Errorf("sandbox %s: refusing git %s argument %q: it can change what git runs", rec.Session, verb, arg)
		}
	}
	return nil
}

// sandboxGitRemoteRead reports whether args is the one `remote` shape a
// caller runs in a sandbox clone: `remote get-url <name>`, the base-ref probe
// CleanDefaultBranchBaseRef makes. Every other subcommand writes the clone's
// configuration (add, set-url, remove, rename, set-head), and no caller here
// reads another shape, so only this one reaches the sandbox.
func sandboxGitRemoteRead(args []string) bool {
	return len(args) == 3 && args[1] == "get-url" && args[2] != "" && !strings.HasPrefix(args[2], "-")
}

// sandboxGitLsFilesRead reports whether args is the one `ls-files` shape a
// caller runs in a sandbox clone: the untracked-file listing AddedLinesSince
// counts the added lines of. Every other ls-files call selects another set, so
// only this one reaches the sandbox.
func sandboxGitLsFilesRead(args []string) bool {
	return len(args) == 4 && args[1] == "--others" && args[2] == "--exclude-standard" && args[3] == "-z"
}

// sandboxGitGrepCount reports whether args is the untracked-line count's grep
// (AddedLinesSince): an empty pattern over one or more paths, each non-empty,
// free of newline and NUL, and inside the clone (relative, no "..").
func sandboxGitGrepCount(args []string) bool {
	head := []string{"--literal-pathspecs", "grep", "--no-index", "-c", "-z", "", "--"}
	if len(args) <= len(head) || !slices.Equal(args[:len(head)], head) {
		return false
	}
	for _, p := range args[len(head):] {
		if p == "" || strings.ContainsAny(p, "\n\x00") || path.IsAbs(p) || strings.Contains(p, "..") {
			return false
		}
	}
	return true
}

// sandboxGitVerbs are the git verbs the overrun save and the checkpoint
// revert guard run in a sandbox clone. Anything else is refused: with no way
// to tell a branch from another command, only the verbs those callers use
// reach git.
//
// The guard runs through the same runner (its handle is built over it), so a
// verb it issues that is missing here refuses every checkpoint of a sandbox
// seat whose target resolves, and the seat's uncommitted work is lost when
// the sandbox stops (gt-fzuvn5). internal/daemon's
// TestCheckpointRevertGuardSandboxRunsOnlyAllowedVerbs records the verbs the
// guard really issues and fails on one this map lacks.
var sandboxGitVerbs = map[string]bool{
	"status": true, "add": true, "commit": true, "push": true, "fetch": true,
	"rev-parse": true, "symbolic-ref": true, "log": true, "diff": true,
	"reset": true, "ls-remote": true, "cherry": true, "merge-base": true,
	"cat-file": true,
	// The guard's plumbing reads, and the base-ref probe that decides whether
	// the fork's upstream is the clean target. `remote` reaches git only as
	// `remote get-url <name>` (sandboxGitRemoteRead), and `ls-files` only as
	// the overrun count's untracked listing (sandboxGitLsFilesRead).
	"write-tree": true, "ls-tree": true, "remote": true, "ls-files": true,
}

// sandboxGitDeniedLong are the long options that change what git runs. git
// accepts any unambiguous prefix of a long option, so a name is refused when it
// is a prefix of one of these, not only when it matches exactly.
var sandboxGitDeniedLong = []string{
	"--git-dir", "--work-tree", "--exec-path", "--upload-pack",
	"--receive-pack", "--exec", "--config-env",
}

// sandboxGitDeniedOption reports whether arg is an option that changes what git
// runs: another config (-c, --config-env), directory (-C, --git-dir,
// --work-tree), executable (--exec-path, --exec), or remote helper
// (--upload-pack, --receive-pack). It refuses the exact short flags -c and -C;
// an argument after the verb is never git's global option, so an attached form
// such as -Cdir is left to the subcommand. A long option is refused when its
// name, with or without "=", is a prefix of a denied one, so an abbreviation
// git would accept is refused too. The denylist covers options that change
// what git runs, not what it destroys: limiting a push or a reset is the
// caller's job.
func sandboxGitDeniedOption(arg string) bool {
	if arg == "-c" || arg == "-C" {
		return true
	}
	if !strings.HasPrefix(arg, "--") {
		return false
	}
	name, _, _ := strings.Cut(arg, "=")
	if len(name) <= 2 {
		return false
	}
	for _, opt := range sandboxGitDeniedLong {
		if strings.HasPrefix(opt, name) {
			return true
		}
	}
	return false
}

// cloneDir is the clone rec's sandbox holds: the work dir the record names, else
// the path a polecat worktree takes under the sandbox's town root.
func cloneDir(rec SandboxRecord) (string, error) {
	if rec.WorkDir != "" {
		return rec.WorkDir, nil
	}
	if !plainPathName(rec.Rig) || !plainPathName(rec.Polecat) {
		return "", fmt.Errorf("sandbox %s: its record names no clone, so its commits cannot be pushed", rec.Session)
	}
	return path.Join(sandboxTownRoot, rec.Rig, "polecats", rec.Polecat, rec.Rig), nil
}

// plainPathName is a rig or polecat name that cannot step out of its directory.
func plainPathName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/")
}

// cloneBranch is a name git can push that cannot be read as an option or a
// refspec: it starts with a letter or digit and holds only name characters.
var cloneBranch = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/+-]*$`)

// ValidCloneBranch reports whether name is safe to pass to git push as a
// branch.
//
// It is exported because the overrun stop's save hands a branch to the same
// in-sandbox runner, and the rule must not exist twice (gt-r1s10f).
func ValidCloneBranch(name string) bool {
	return cloneBranch.MatchString(name) && !strings.Contains(name, "..")
}

// SandboxGitRefusal reports why a git call may not run in rec's sandbox clone,
// or nil when it may: the rule the in-sandbox runner applies before it sends
// anything.
//
// It is exported because the checkpoint revert guard runs its plumbing reads
// through the same in-sandbox runner, and the rule must not exist twice: a
// caller that must know which calls a sandbox seat's handle may issue asks
// here instead of keeping a second copy of the allowlist (gt-fzuvn5).
func SandboxGitRefusal(rec SandboxRecord, dir string, args []string) error {
	return sandboxGitRefusal(rec, dir, args)
}

// sampleSandboxRecord is SandboxLiveness: the record's seat assessed where its
// sandbox runs.
func sampleSandboxRecord(townRoot string, rec SandboxRecord, in liveness.Input) liveness.Result {
	return recordBackend(townRoot, rec).ProgressSample(rec.Session, in)
}

// transcriptTimeout bounds the exec that reads the sandbox's transcript.
const transcriptTimeout = 30 * time.Second

// transcriptScript prints "<mtime epoch> <size> <path>" for the newest Claude
// transcript under the sandbox's projects directory, and nothing when there
// is none (so "no transcript yet" is not an exec failure).
const transcriptScript = `f=$(ls -t ` + sandboxProjectsDir + `/*/*.jsonl 2>/dev/null | head -1); if [ -n "$f" ]; then stat -c '%Y %s %n' "$f"; fi`

// recordBackend is the backend for the sandbox rec describes, built from the
// registry alone: the daemon and cleanup have no Prepare to carry state over.
func recordBackend(townRoot string, rec SandboxRecord) *openshellBackend {
	return &openshellBackend{
		cli:      &sandbox.CLI{Gateway: rec.Gateway},
		townRoot: townRoot,
		profile:  Profile{Name: rec.Profile, Gateway: rec.Gateway, Image: rec.Image},
	}
}

// probeFor is the tmux client that runs inside session's sandbox.
func (b *openshellBackend) probeFor(session string) liveness.Probe {
	if b.probe != nil {
		return b.probe(session)
	}
	return tmux.NewTmuxWithExecPrefix(SandboxTmuxSocket, SandboxExecPrefix(b.profile.Gateway, session)).Routed()
}

// SessionExists reports whether the sandbox is Ready and its tmux server has
// the session. A sandbox that is gone or not Ready has no session, which is
// an answer; any other failure to ask is an error.
func (b *openshellBackend) SessionExists(session string) (bool, error) {
	st, err := b.cli.Get(context.Background(), session)
	if isSandboxNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Ready {
		return false, nil
	}
	return b.probeFor(session).HasSession(session)
}

// ProgressSample runs liveness.Assess against the sandbox's tmux server. Assess
// reads the transcript inside the sandbox unless the caller supplied one: the
// host's .claude-town never sees it. noSessionButWriting runs before
// phaseVerdict, so a no-session answer over a transcript written within
// sandboxWritingWindow does not read dead on a missed tmux probe (gt-9rbwt1,
// gt-ev1liq).
func (b *openshellBackend) ProgressSample(session string, in liveness.Input) liveness.Result {
	if in.Session == "" {
		in.Session = session
	}
	readErr := error(nil)
	if in.Transcript == nil {
		in.Transcript = func(string) (string, time.Time, int64, error) {
			path, mtime, size, err := b.transcript(session)
			readErr = err
			return path, mtime, size, err
		}
	}
	res := liveness.Assess(b.probeFor(session), in)
	// Assess reads any Transcript error as evidence it could not collect, which
	// answers alive. For this backend that error is its own exec: an unreachable
	// sandbox would be reported alive with no evidence rather than as a
	// question it could not answer (om 63998d067063).
	if readErr != nil && res.Verdict == liveness.Alive {
		res = liveness.Result{Verdict: liveness.Unknown, Reason: "transcript query failed", Err: readErr, Sample: in.Prev}
	}
	res = b.noSessionButWriting(session, in, res)
	return b.phaseVerdict(session, in, res)
}

// phaseVerdict is the gateway's half of a sandbox seat's liveness answer: a
// sandbox whose phase has been Error or Failed for SandboxDeadGrace is dead,
// whatever its tmux said, which is what a sandbox whose supervisor died looks
// like (gt-tj446). The grace runs from when the gateway says the sandbox
// stopped being Ready, so a patrol that first looks minutes into the failure
// does not add that lag to the seat's hold (gt-j18af). Any other phase, and a
// Ready one in particular, starts the clock over and leaves the tmux answer
// standing; a Dead answer over such a phase names it in the reason, so a seat
// whose sandbox the gateway still calls Ready is not mistaken for one whose
// sandbox is gone (gt-1qx6lm). A gateway that cannot answer leaves the answer
// standing too: an outage is not a dead sandbox.
//
// The gateway is asked only when the tmux sample is not Alive. A tmux that
// answers is proof the sandbox runs, so a healthy seat costs no gateway call
// per sample (om f9ae48011e3e), and any failure clock it carries is stale: a
// sandbox that answers starts the clock over.
func (b *openshellBackend) phaseVerdict(session string, in liveness.Input, res liveness.Result) liveness.Result {
	if res.Verdict == liveness.Alive {
		b.phases().forget(session)
		return res
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	st, err := b.sandboxPhase(session)
	if err != nil {
		if isSandboxNotFound(err) {
			// The name is free again: a sandbox created under it later must
			// not inherit this one's clock.
			b.phases().forget(session)
		}
		if res.Verdict == liveness.Unknown {
			res.Reason = fmt.Sprintf("%s; the gateway reported no sandbox phase: %v", res.Reason, err)
		}
		return res
	}
	if !sandboxPhaseTerminal(st.Phase) {
		if res.Verdict == liveness.Dead {
			res.Reason = fmt.Sprintf("%s; sandbox phase %s", res.Reason, st.Phase)
		}
		b.phases().forget(session)
		return res
	}
	failing := b.phases().failing(session, st.NotReadySince, now)
	if failing < SandboxDeadGrace {
		if res.Verdict == liveness.Unknown {
			res.Reason = fmt.Sprintf("%s; sandbox phase %s for %s of %s", res.Reason, st.Phase, failing.Round(time.Second), SandboxDeadGrace)
		}
		return res
	}
	return liveness.DeadResult(in.Prev, now, fmt.Sprintf("sandbox phase %s for %s", st.Phase, failing.Round(time.Second)))
}

// sandboxPhase asks the gateway for the sandbox, bounded well under the two
// minutes an openshell call may otherwise take, so a hung gateway cannot hold
// a patrol tick.
func (b *openshellBackend) sandboxPhase(session string) (sandbox.Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sandboxPhaseTimeout)
	defer cancel()
	return b.cli.Get(ctx, session)
}

// phases is the clock this backend's sandbox phase readings are measured from.
func (b *openshellBackend) phases() *sandboxPhaseWatch {
	if b.phaseWatch != nil {
		return b.phaseWatch
	}
	return sandboxPhases
}

// transcript is the newest transcript's path, mtime and size inside the
// sandbox. An empty path means there is none.
func (b *openshellBackend) transcript(session string) (string, time.Time, int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), transcriptTimeout)
	defer cancel()
	out, _, err := b.cli.Exec(ctx, session, nil, []string{"sh", "-c", transcriptScript}, nil)
	if err != nil {
		return "", time.Time{}, 0, err
	}
	return parseTranscriptStat(string(out))
}

// parseTranscriptStat reads transcriptScript's "<mtime epoch> <size> <path>"
// line; blank output is no transcript.
func parseTranscriptStat(out string) (string, time.Time, int64, error) {
	line := strings.TrimSpace(out)
	if line == "" {
		return "", time.Time{}, 0, nil
	}
	fields := strings.SplitN(line, " ", 3)
	if len(fields) != 3 {
		return "", time.Time{}, 0, fmt.Errorf("transcript stat %q: want \"<mtime> <size> <path>\"", line)
	}
	epoch, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return "", time.Time{}, 0, fmt.Errorf("transcript stat mtime %q: %w", fields[0], err)
	}
	size, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return "", time.Time{}, 0, fmt.Errorf("transcript stat size %q: %w", fields[1], err)
	}
	return fields[2], time.Unix(epoch, 0), size, nil
}

// StreamCut reports whether session's newest transcript ends in a model stream
// the harness cut short (liveness.StreamCutTail): the seat is alive but cannot
// answer until restarted. No transcript answers false; a failed read is an error.
func (b *openshellBackend) StreamCut(session string) (bool, error) {
	cut, _, err := b.StreamCutAt(session)
	return cut, err
}

// StreamCutAt is StreamCut that also returns the timestamp of the cut record
// (liveness.StreamCutAt). A cut whose timestamp is unreadable is a cut with a
// zero time; no transcript and an intact tail answer false with a zero time.
func (b *openshellBackend) StreamCutAt(session string) (bool, time.Time, error) {
	path, _, _, err := b.transcript(session)
	if err != nil {
		return false, time.Time{}, fmt.Errorf("sandbox %s: finding its newest transcript: %w", session, err)
	}
	if path == "" {
		return false, time.Time{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), sandboxDownloadTimeout)
	defer cancel()
	tail, err := b.transcriptTail(ctx, session, path)
	if err != nil {
		// transcriptTail's read error names the session.
		return false, time.Time{}, err
	}
	cut, at := liveness.StreamCutAt(tail)
	return cut, at, nil
}

// endedMarkerScript prints "present" when the ended marker is under the sandbox
// home and "absent" when it is not. The test runs inside the sandbox's shell, so
// a missing marker is an answer, and only a failed exec is an error.
const endedMarkerScript = `if test -e "` + sandboxHome + `/` + sandboxEndedMarker + `"; then echo present; else echo absent; fi`

// SandboxEndedMarkerPresent reports whether the sandbox called name on gateway
// has the ended marker its main script writes once its agent's session has ended
// (gt-yck7hz). It is one exec, bounded by sandboxPhaseTimeout. A failed exec, or
// an answer that is neither word, is an error and never "absent": a caller that
// cannot tell keeps the sandbox.
func SandboxEndedMarkerPresent(gateway, name string) (bool, error) {
	return sandboxEndedMarkerPresentWith(&sandbox.CLI{Gateway: gateway}, name)
}

// sandboxEndedMarkerPresentWith is SandboxEndedMarkerPresent over the CLI the
// caller built, so a test can answer the exec.
func sandboxEndedMarkerPresentWith(cli *sandbox.CLI, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sandboxPhaseTimeout)
	defer cancel()
	out, _, err := cli.Exec(ctx, name, nil, []string{"sh", "-c", endedMarkerScript}, nil)
	if err != nil {
		return false, fmt.Errorf("asking sandbox %s for its ended marker: %w", name, err)
	}
	switch strings.TrimSpace(string(out)) {
	case "present":
		return true, nil
	case "absent":
		return false, nil
	}
	return false, fmt.Errorf("sandbox %s gave an unrecognized answer to the ended marker question", name)
}

// endedMarkerTextScript prints the marker's text, or "absent" when it is missing; head bounds a runaway marker.
const endedMarkerTextScript = `if test -e "` + sandboxHome + `/` + sandboxEndedMarker + `"; then head -c 200 "` + sandboxHome + `/` + sandboxEndedMarker + `"; else echo absent; fi`

// SandboxEndedMarkerText returns what the ended marker of the sandbox called
// name on gateway says: its text, "absent" when there is none, or "empty" when
// it is empty; a failed exec is an error (gt-s76jzi).
func SandboxEndedMarkerText(gateway, name string) (string, error) {
	return sandboxEndedMarkerTextWith(&sandbox.CLI{Gateway: gateway}, name)
}

// sandboxEndedMarkerTextWith is SandboxEndedMarkerText over a caller-built CLI.
func sandboxEndedMarkerTextWith(cli *sandbox.CLI, name string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sandboxPhaseTimeout)
	defer cancel()
	out, _, err := cli.Exec(ctx, name, nil, []string{"sh", "-c", endedMarkerTextScript}, nil)
	if err != nil {
		return "", fmt.Errorf("reading sandbox %s's ended marker: %w", name, err)
	}
	if text := strings.TrimSpace(string(out)); text != "" {
		return text, nil
	}
	return "empty", nil
}

// Stop stops the sandbox, keeping its workspace and record.
func (b *openshellBackend) Stop(session string) error {
	return b.cli.Stop(context.Background(), session)
}

// seatSandboxDelete is what a caller of deleteSeatSandbox needs beyond the
// record: whether a failed transcript copy stops the delete, and whether the
// seat's tracker token ends with its sandbox.
type seatSandboxDelete struct {
	// stopOnCopyFailure makes a failed transcript copy stop the delete and be
	// returned: a spawn over an ended seat must not delete a sandbox whose
	// transcript it could not recover. The patrol warns and deletes anyway.
	stopOnCopyFailure bool
	// revoke ends the tracker token of the seat the record names. A spawn over
	// an ended seat keeps it for the sandbox it is about to create
	// (gt-p85pw.84).
	revoke bool
}

// deleteSeatSandbox deletes the sandbox rec describes: the ended marker is
// read and logged first, then the seat's transcripts are saved, then its denial
// lines, then its peak row is read, then the sandbox is deleted, and its token
// ends when d.revoke. It is the one delete sequence the three recorded-seat
// callers share (Delete, the patrol's record delete and
// createOrReplaceEndedSeat); the caller removes the record afterwards. A failed
// delete returns *sandboxDeleteFailed, so a caller with wording of its own for
// that step can tell it from a failed transcript copy; its message is the
// gateway error's.
func (b *openshellBackend) deleteSeatSandbox(rec SandboxRecord, d seatSandboxDelete) error {
	// The marker holds the agent's last pane status and dies with its sandbox,
	// so it is read and logged first; a gone sandbox has none, and any other
	// read failure is named without stopping the delete (gt-s76jzi).
	if text, err := sandboxEndedMarkerTextWith(b.cli, rec.Session); err != nil {
		if !isSandboxNotFound(err) {
			b.warn("sandbox %s ended: marker unread: %v", rec.Session, err)
		}
	} else {
		b.warn("sandbox %s ended: marker %q", rec.Session, text)
	}
	if d.stopOnCopyFailure {
		if err := b.saveSeatTranscripts(rec); err != nil {
			return err
		}
	} else {
		b.copySeatTranscripts(rec)
	}
	// The denial lines are saved before the sandbox goes: the log they are read
	// from goes with it. A failure is only warned, never returned (gt-dsahzw).
	if err := b.saveSeatDenials(rec); err != nil {
		b.warn("%v", err)
	}
	// The peak row is read last, as close to the delete as the sequence allows:
	// memory.peak is a high-water mark and cpu.stat a running total, so the
	// later the read the more of the seat's life it covers (gt-wi50nw).
	lostPeak := b.recordSeatPeak(rec)
	if err := b.deleteSandbox(rec.Session); err != nil {
		return &sandboxDeleteFailed{err}
	}
	// A lost row is reported only by an end that completes: a failed delete
	// keeps the record and its sandbox, so the next attempt reads the peak
	// again, and warning here logged a peak warning on every seat delete whose
	// gateway was not live (gt-b3yb24).
	if lostPeak != "" {
		b.warn("sandbox %s: %s", rec.Session, lostPeak)
	}
	if d.revoke {
		b.revokeSeat(rec)
	}
	return nil
}

// sandboxDeleteFailed is deleteSeatSandbox's failure at the gateway's delete
// step. Its message and unwrap are the gateway error's, so a caller that
// returns it unchanged reports what it always did; one whose wording names the
// step tells it from a transcript-copy failure.
type sandboxDeleteFailed struct{ err error }

func (e *sandboxDeleteFailed) Error() string { return e.err.Error() }
func (e *sandboxDeleteFailed) Unwrap() error { return e.err }

// Delete copies the sandbox's transcripts out, then removes the sandbox and its
// registry record, and ends the tracker token of the seat it ran. A sandbox
// that is already gone counts as deleted and still ends the token; any other
// failure keeps the record so the delete can be retried. A record that cannot
// be read is a refusal, not a guess: the seat it names is unknown, so the
// sandbox stays until the record reads (gt-p85pw.86). A sandbox with no record
// has no seat to name, so its token cannot be revoked here; that is warned,
// never silent.
func (b *openshellBackend) Delete(session string) error {
	rec, hasRec, err := ReadSandboxRecord(b.townRoot, session)
	if err != nil {
		return fmt.Errorf("sandbox %s: reading its record to find its seat's token: %w", session, err)
	}
	if hasRec {
		if err := b.deleteSeatSandbox(rec, seatSandboxDelete{revoke: true}); err != nil {
			return err
		}
	} else {
		if err := b.deleteSandbox(session); err != nil {
			return err
		}
		b.warn("sandbox %s has no record, so its seat is unknown and no tracker token is revoked", session)
	}
	routing.forget(session)
	return RemoveSandboxRecord(b.townRoot, session)
}

// deleteRecorded deletes the sandbox rec describes and ends the tracker token
// of the seat rec names. It is the record path's delete: a sandbox that is
// already gone still ends its seat, and a failed delete revokes nothing, since
// the sandbox may still run.
func (b *openshellBackend) deleteRecorded(rec SandboxRecord) error {
	return b.deleteSeatSandbox(rec, seatSandboxDelete{revoke: true})
}

// deleteRecordedStoppingOnCopyFailure is deleteRecorded with stopOnCopyFailure
// set: a failed transcript copy returns and keeps the sandbox.
func (b *openshellBackend) deleteRecordedStoppingOnCopyFailure(rec SandboxRecord) error {
	return b.deleteSeatSandbox(rec, seatSandboxDelete{stopOnCopyFailure: true, revoke: true})
}

// revokeSeat ends the tracker token of the seat rec names. A failed revoke is a
// warning naming the seat: the sandbox is gone, so the delete has happened
// whether or not the tracker answered (gt-p85pw.86).
func (b *openshellBackend) revokeSeat(rec SandboxRecord) {
	if !plainPathName(rec.Rig) || !plainPathName(rec.Polecat) {
		b.warn("sandbox %s: its record names no seat (rig %q, polecat %q), so no token is revoked", rec.Session, rec.Rig, rec.Polecat)
		return
	}
	seat := seattoken.PolecatSeat(rec.Rig, rec.Polecat)
	if err := seattoken.RevokeSeat(context.Background(), b.townRoot, seat, b.revoker); err != nil {
		b.warn("sandbox %s: revoking the tracker token of seat %s: %v", rec.Session, seat, err)
	}
}

// warn reports a warning through the test's hook, or to the console.
func (b *openshellBackend) warn(format string, args ...any) {
	if b.warnf != nil {
		b.warnf(format, args...)
		return
	}
	style.PrintWarning(format, args...)
}

// deleteSandbox is `sandbox delete` with "not found" as success.
func (b *openshellBackend) deleteSandbox(session string) error {
	err := b.cli.Delete(context.Background(), session)
	if err != nil && !isSandboxNotFound(err) {
		return err
	}
	return nil
}

// sandboxNotFound matches the two missing-sandbox messages openshell prints,
// which the CLI wrapper carries in the wrapped error: `sandbox not found:
// <name>` from get and `sandbox "<name>" not found` from delete.
var sandboxNotFound = regexp.MustCompile(`\bsandbox (?:not found\b|"[^"\n]*" not found\b)`)

// isSandboxNotFound reports whether err is openshell's missing-sandbox failure.
// A gateway, host or profile that is not found stays an error: those leave the
// sandbox in place, so reading them as gone would drop its record and report a
// delete that did not happen (om 1dc191fba3ee).
func isSandboxNotFound(err error) bool {
	return err != nil && sandboxNotFound.MatchString(strings.ToLower(err.Error()))
}

// SandboxNotFound reports whether err is openshell's missing-sandbox failure,
// for callers outside the package that must tell a gone sandbox from a gateway
// that could not answer (gt-xo4p78).
func SandboxNotFound(err error) bool {
	return isSandboxNotFound(err)
}

// A no-bead-access seat reports its work in an outbox instead of writing beads
// (gt-1m0kb): result.json and notes.md, the two files internal/outbox decodes.
// They live inside the seat's sandbox, so the host copies them out before the
// sandbox is deleted, the same way the seat's transcripts are copied
// (gt-c6tofd).

// sandboxOutboxDir is the outbox directory inside a sandbox: where a
// no-bead-access seat writes result.json and notes.md when it ends (gt-1m0kb).
// It sits under the sandbox's .gt directory, beside the task file's .gt/task
// (gt-0ne2hw), and outside the seat's worktree, so the formula's `git add -A`
// never sees it.
const sandboxOutboxDir = sandboxHome + "/.gt/outbox"

// sandboxOutboxResult and sandboxOutboxNotes are the only two files the host
// copies out of the outbox directory. A file of any other name is refused: the
// seat writes these two, and the host has no rule for reading anything else.
const (
	sandboxOutboxResult = "result.json"
	sandboxOutboxNotes  = "notes.md"
)

// sandboxOutboxFiles is the outbox in the order the host copies it, so a copy's
// order is the same on every run.
var sandboxOutboxFiles = []string{sandboxOutboxResult, sandboxOutboxNotes}

// sandboxOutboxCopyTimeout bounds one seat's outbox listing and downloads.
const sandboxOutboxCopyTimeout = 30 * time.Second

// sandboxOutboxCopyCap is the most one outbox file may be, in bytes. It is
// larger than either cap the decoder applies to the same file (64 KiB for
// result.json, 256 KiB for notes.md), so the copy never refuses a file the
// host's apply would accept. A larger file would be refused there, and
// downloading it first would put a file of the sandbox's choosing on the host.
const sandboxOutboxCopyCap int64 = 512 << 10

// sandboxOutboxListing prints "<name> <size>" for each file directly under the
// outbox directory, and nothing when the directory is not there: a seat that
// wrote no outbox is an empty listing, not a failed exec.
var sandboxOutboxListing = []string{"sh", "-c",
	`if test -d ` + sandboxOutboxDir + `; then find ` + sandboxOutboxDir + ` -maxdepth 1 -type f -printf '%f %s\n'; fi`}

// SandboxOutboxCopyDir is the directory a seat's copied outbox is downloaded
// into: <town>/.runtime/outbox/<rig>/<polecat>. It is under the town's runtime
// directory, never inside a repository, and it holds a seat's outbox only after
// that seat's sandbox was copied; a reader must not take it for another seat's.
func SandboxOutboxCopyDir(townRoot, rig, polecat string) string {
	return filepath.Join(townRoot, constants.DirRuntime, "outbox", rig, polecat)
}

// CopySandboxSeatOutbox copies rec's seat's outbox files out of its sandbox to
// the host, for the caller that is about to delete that sandbox (gt-c6tofd).
// The copy is this seat's outbox or nothing: whatever a previous seat of the
// same name left in the copy directory is cleared first, so a reader never
// finds it as this seat's. A sandbox that is already gone has no outbox to
// copy, which is not a failure. Every other failure is returned, so the caller
// can keep the sandbox that holds the only copy of what the seat wrote; a
// failure partway through the downloads removes what it wrote, and a listing
// that fails leaves an earlier copy alone, since the copy it cannot replace may
// be the only one.
func CopySandboxSeatOutbox(townRoot string, rec SandboxRecord) error {
	return recordBackend(townRoot, rec).copySeatOutbox(rec)
}

// copySeatOutbox is CopySandboxSeatOutbox over the backend the caller built,
// so a test can answer the execs.
func (b *openshellBackend) copySeatOutbox(rec SandboxRecord) error {
	if !plainPathName(rec.Rig) || !plainPathName(rec.Polecat) {
		// A record that names no seat names no place to copy to. Keeping the
		// sandbox is the safe answer, so this is an error and not a no-op.
		return fmt.Errorf("sandbox %s: its record names no seat, so its outbox is not copied out", rec.Session)
	}
	ctx, cancel := context.WithTimeout(context.Background(), sandboxOutboxCopyTimeout)
	defer cancel()
	files, err := b.listSeatOutbox(ctx, rec)
	if isSandboxNotFound(err) {
		return nil // a sandbox that is already gone has no outbox to copy
	}
	if err != nil {
		return fmt.Errorf("sandbox %s: listing its outbox failed, so it is not copied out: %w", rec.Session, err)
	}
	dest := SandboxOutboxCopyDir(b.townRoot, rec.Rig, rec.Polecat)
	// The copy is this seat's outbox or nothing, so a stale copy goes whether or
	// not this seat wrote one.
	if err := os.RemoveAll(dest); err != nil {
		return fmt.Errorf("sandbox %s: clearing its outbox copy failed, so it is not copied out: %w", rec.Session, err)
	}
	if len(files) == 0 {
		return nil // a seat that wrote no outbox
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return fmt.Errorf("sandbox %s: creating its outbox copy failed, so it is not copied out: %w", rec.Session, err)
	}
	for _, f := range files {
		if err := b.downloadSeatOutboxFile(ctx, rec, f, dest); err != nil {
			// A partial copy would read as the seat's whole outbox.
			return errors.Join(err, os.RemoveAll(dest))
		}
	}
	return nil
}

// downloadSeatOutboxFile downloads one outbox file into dest. A download that
// left no regular file where it was asked to, or one larger than the copy's
// cap, fails here, not later as a reader that finds nothing or finds more than
// the host agreed to hold.
func (b *openshellBackend) downloadSeatOutboxFile(ctx context.Context, rec SandboxRecord, f sandboxOutboxEntry, dest string) error {
	if err := b.cli.Download(ctx, rec.Session, f.remote, dest); err != nil {
		return fmt.Errorf("sandbox %s: copying its outbox file %s out failed: %w", rec.Session, f.name, err)
	}
	if err := requireSeatOutboxFile(filepath.Join(dest, f.name)); err != nil {
		return fmt.Errorf("sandbox %s: copying its outbox file %s out failed: %w", rec.Session, f.name, err)
	}
	return nil
}

// requireSeatOutboxFile reports a download that left no regular file at path, or
// one larger than the copy's cap. The sandbox chooses what it hands back, so
// anything else is refused rather than read as the seat's outbox: the listing
// admits a file under the cap, and what the download actually wrote is held to
// the same bound, since the listing's size is only the sandbox's claim.
func requireSeatOutboxFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("what the download wrote is not a regular file")
	}
	if info.Size() > sandboxOutboxCopyCap {
		return fmt.Errorf("what the download wrote is %d bytes, more than the %d-byte cap the copy keeps", info.Size(), sandboxOutboxCopyCap)
	}
	return nil
}

// sandboxOutboxEntry is one file the sandbox outbox listing names.
type sandboxOutboxEntry struct {
	name   string // result.json or notes.md
	remote string // its path inside the sandbox
}

// listSeatOutbox lists the files in rec's seat's outbox, in the order the host
// copies them. A listing that fails or does not parse is an error, never a
// shorter list: a dropped entry would be a file the host silently never reads.
func (b *openshellBackend) listSeatOutbox(ctx context.Context, rec SandboxRecord) ([]sandboxOutboxEntry, error) {
	out, _, err := b.cli.Exec(ctx, rec.Session, nil, sandboxOutboxListing, nil)
	if err != nil {
		return nil, fmt.Errorf("listing its outbox: %w", err)
	}
	return parseSandboxOutboxListing(string(out))
}

// parseSandboxOutboxListing reads the outbox listing: one "<name> <size>" line
// per file under the outbox directory. The sandbox chooses this output, so a
// name that is neither outbox file, a name listed twice, a size that is not a
// byte count, and a file past the copy's cap are each an error: the host copies
// only what it can name and bound.
func parseSandboxOutboxListing(out string) ([]sandboxOutboxEntry, error) {
	sizes := map[string]int64{}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		name, sizeText, ok := strings.Cut(line, " ")
		if !ok || !sandboxOutboxFileName(name) {
			return nil, fmt.Errorf("outbox listing names an entry that is not %s or %s", sandboxOutboxResult, sandboxOutboxNotes)
		}
		size, err := strconv.ParseInt(sizeText, 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("outbox listing gives %s a size that is not a byte count", name)
		}
		if size > sandboxOutboxCopyCap {
			return nil, fmt.Errorf("outbox listing gives %s %d bytes, more than the %d-byte cap the copy keeps", name, size, sandboxOutboxCopyCap)
		}
		if _, dup := sizes[name]; dup {
			return nil, fmt.Errorf("outbox listing names %s twice", name)
		}
		sizes[name] = size
	}
	var files []sandboxOutboxEntry
	for _, name := range sandboxOutboxFiles {
		if _, ok := sizes[name]; ok {
			files = append(files, sandboxOutboxEntry{name: name, remote: sandboxOutboxDir + "/" + name})
		}
	}
	return files, nil
}

// sandboxOutboxFileName reports whether name is one of the two outbox files.
func sandboxOutboxFileName(name string) bool {
	for _, f := range sandboxOutboxFiles {
		if f == name {
			return true
		}
	}
	return false
}
