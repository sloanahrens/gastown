package done

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/nudge"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/role"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/tmux"
	"github.com/steveyegge/gastown/internal/workspace"
)

// A crew session submits its branch with the same gt done a polecat uses
// (gt-3e7tk). Crew push their own branches and have no seat, hook, Witness
// or session to retire, so the crew path is only the landing request: check
// the pushed branch, gate it, and mark the work bead ready to land in the
// shape the landing worker reads (land.ParseReadyNote and the worker's
// submission-comment pattern).

// IsCrewRun reports whether this gt done is a crew submission. Crew is
// detected positively: GT_ROLE or BD_ACTOR names a crew member, or cwd lies
// under <rig>/crew/<name>. Any polecat trace (BD_ACTOR, GT_POLECAT, or a cwd
// under <rig>/polecats/<name>) rules crew out, so a polecat that lost its
// env takes the polecat path and fails there loudly instead of submitting as
// crew (gt-avwp2). Every other identity takes the polecat path unchanged,
// including its refusals.
func IsCrewRun(getenv func(string) string, cwd string) bool {
	actor := strings.TrimSpace(getenv("BD_ACTOR"))
	if isPolecatActor(actor) || strings.TrimSpace(getenv("GT_POLECAT")) != "" {
		return false
	}
	if actor != "" && !isCrewActor(actor) {
		return false
	}
	pathRole := worktreePathRole(cwd)
	if pathRole == role.Polecat {
		return false
	}
	if gtRole := strings.TrimSpace(getenv("GT_ROLE")); gtRole != "" {
		parsed, _, _ := role.Parse(gtRole)
		return parsed == role.Crew
	}
	return actor != "" || pathRole == role.Crew
}

// worktreePathRole is role.Crew or role.Polecat when cwd lies under
// <rig>/crew/<name> or <rig>/polecats/<name>, judged by the path's shape
// alone, and "" otherwise. The innermost match wins.
func worktreePathRole(cwd string) role.Role {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(cwd)), "/")
	for i := len(parts) - 2; i >= 1; i-- {
		if parts[i-1] == "" || parts[i+1] == "" {
			continue
		}
		switch parts[i] {
		case constants.RoleCrew:
			return role.Crew
		case "polecats":
			return role.Polecat
		}
	}
	return ""
}

// isCrewActor reports whether actor has the crew shape <rig>/crew/<name>.
func isCrewActor(actor string) bool {
	parts := strings.Split(strings.TrimSpace(actor), "/")
	return len(parts) == 3 && parts[0] != "" && parts[1] == "crew" && parts[2] != ""
}

// CrewActorFromEnv is the identity the session's environment names for a crew
// submission, read by gt done and by gt land requeue: BEADS_ACTOR (the
// session's own identity, what bd resolves an author from), then BD_ACTOR
// (what a spawned session exports), then the crew member GT_ROLE names. ""
// means the session names no agent; gt done then keeps the committer git
// user.name, which the landing worker refuses to land (gt-i817y).
func CrewActorFromEnv(getenv func(string) string) string {
	for _, key := range []string{"BEADS_ACTOR", "BD_ACTOR"} {
		if actor := strings.TrimSpace(getenv(key)); actor != "" {
			return actor
		}
	}
	if parsed, rig, name := role.Parse(getenv("GT_ROLE")); parsed == role.Crew {
		return role.Actor(parsed, rig, name)
	}
	return ""
}

// crewBeadFromBranch is the bead id a crew branch name carries, or "". A
// crew branch is crew/<user>/<slug>, and a slug such as "crew-done-submit"
// looks like a bead id to the polecat parser, so only an id whose prefix
// the town routes counts.
func crewBeadFromBranch(branch string, routed func(prefix string) bool) string {
	id := parseBranchName(branch).Issue
	if id == "" {
		if m := embeddedIssuePattern.FindStringSubmatch(branch); len(m) > 1 {
			id = m[1]
		}
	}
	if id == "" {
		return ""
	}
	if prefix := beads.ExtractPrefix(id); prefix == "" || !routed(prefix) {
		return ""
	}
	return id
}

// runDoneCrew wires a crew submission from the invocation's options and the
// worktree, then submits it.
func runDoneCrew(opts Options, exitType string, getenv func(string) string) error {
	if exitType != ExitCompleted {
		return fmt.Errorf("gt done --status %s is for polecats; a crew session has no Witness to signal (submit with plain gt done)", exitType)
	}
	if opts.WorktreeAbsent {
		return runDoneCrewFromFlags(opts, getenv)
	}
	cwd, err := opts.getwd()()
	if err != nil {
		return fmt.Errorf("gt done: current directory unavailable: %w", err)
	}
	if err := doneRejectGitEnvOverrides(getenv); err != nil {
		return err
	}
	gitRoot, err := GitTopLevel(cwd)
	if err != nil {
		return fmt.Errorf("gt done must be run from a git worktree: %w", err)
	}

	// A crew worktree may live outside the town (a scratch worktree of a
	// crew clone); the session's town root still routes its beads.
	townRoot, _ := workspace.Find(cwd)
	if townRoot == "" {
		townRoot = workspace.TownRootFromEnv(getenv)
	}
	if townRoot == "" {
		return fmt.Errorf("gt done: not in a Gas Town workspace and GT_TOWN_ROOT is unset")
	}

	g := git.NewGit(gitRoot)
	gitUserName := func() string {
		name, _ := g.ConfigGet("user.name")
		return name
	}

	branch, err := g.CurrentBranch()
	if err != nil {
		return fmt.Errorf("getting current branch: %w", err)
	}
	if err := requireRealCurrentBranch(branch, "gt done"); err != nil {
		return err
	}
	if err := checkFlagsMatchWorktree(opts, branch, g.Rev); err != nil {
		return err
	}

	issueID := firstNonEmpty(opts.Bead, opts.Issue)
	if issueID == "" {
		issueID = crewBeadFromBranch(branch, func(prefix string) bool {
			return beads.GetRigNameForPrefix(townRoot, prefix) != ""
		})
	}
	if issueID == "" {
		return fmt.Errorf("gt done: crew branch %s names no bead; pass --bead <id>", branch)
	}

	rigName := strings.TrimSpace(getenv("GT_RIG"))
	if rigName == "" {
		rigName = beads.GetRigNameForPrefix(townRoot, beads.ExtractPrefix(issueID))
	}

	r := newCrewDoneRun(getenv, gitUserName, gitRoot, townRoot, rigName, branch, issueID)
	r.g = g
	r.opts = doneOptions{target: opts.Target, preVerified: opts.PreVerified}
	if def := crewRigDefaultBranch(townRoot, rigName); def != "" {
		r.defaultBranch = def
	}
	r.deps = crewSubmitDeps(r, opts, g)
	return submitCrewForLanding(r)
}

// crewRigDefaultBranch is the rig's configured default branch, or "" when the
// rig names none (or has no name): the caller keeps its own default.
func crewRigDefaultBranch(townRoot, rigName string) string {
	if rigName == "" {
		return ""
	}
	rigPath := filepath.Join(townRoot, rigName)
	rigCfg, cfgErr := rig.LoadRigConfigIfPresent(rigPath)
	if cfgErr != nil {
		rig.WarnRigConfigOnce(rigPath, cfgErr)
	}
	if rigCfg == nil {
		return ""
	}
	return rigCfg.DefaultBranch
}

// crewSubmitDeps wires a crew run's collaborators: repo is the git surface the
// submission reads (the worktree's, or the rig's canonical clone's), and the
// rest is the town's routed bd, the gate and the seat seams.
func crewSubmitDeps(r *doneRun, opts Options, repo doneRepo) doneSubmitDeps {
	localGate, sleep, _ := submitSeams(opts)
	return doneSubmitDeps{
		repo: repo,
		source: func(id string) (*beads.Issue, beads.Client, error) {
			// Route from the town, not the worktree: a crew worktree's own
			// .beads may be the source repo's, not the town's.
			// bd records the submission's label and notes as written by
			// the run's sender, the session's own identity (gt-i817y).
			info, err := resolveSubmitSourceIssueIn(r.townRoot, id, func(cwd, beadsDir string) beads.Client {
				return beads.NewWithBeadsDir(cwd, beadsDir).ActingAs(r.sender)
			})
			if err != nil {
				return nil, nil, err
			}
			return info.Issue, info.BD, nil
		},
		localGate: localGate,
		sleep:     sleep,
		// The town's prefix registry names the seat session the same way
		// `gt polecat list` does; a registry that cannot be read still maps
		// every rig to the default prefix, so the pure-Go seam stays total.
		polecatSeat: func(assignee string) (string, bool) {
			reg, regErr := session.BuildPrefixRegistryFromTown(r.townRoot)
			if regErr != nil {
				reg = session.NewPrefixRegistry()
			}
			return polecatAssigneeSeat(assignee, reg)
		},
		sessionAlive: func(sessionName string) bool {
			alive, err := tmux.NewTmux().HasSession(sessionName)
			return err == nil && alive
		},
		enqueueNudge: nudge.Enqueue,
		addedLines: func(base, head string) (int, error) {
			counter, ok := repo.(interface {
				AddedLinesBetween(base, head string) (int, error)
			})
			if !ok {
				return 0, fmt.Errorf("repository %T does not count added lines", repo)
			}
			return counter.AddedLinesBetween(base, head)
		},
	}
}

// newCrewDoneRun is the run a crew submission runs as. Its sender is the
// session's agent identity (CrewActorFromEnv); only a session naming none
// falls back to the git committer, the human's identity when the human runs
// gt done by hand (gt-i817y). gitUserName is read only on that fallback. A
// sender left "" is refused by submitCrewForLanding.
func newCrewDoneRun(getenv func(string) string, gitUserName func() string, gitRoot, townRoot, rigName, branch, issueID string) *doneRun {
	actor := CrewActorFromEnv(getenv)
	if actor == "" {
		// Crew have no seat identity; the bead records the committer.
		actor = strings.TrimSpace(gitUserName())
	}
	return &doneRun{
		cwd:           gitRoot,
		townRoot:      townRoot,
		rigName:       rigName,
		sender:        actor,
		branch:        branch,
		issueID:       issueID,
		defaultBranch: "main",
	}
}

// polecatAssigneeSeat maps a bead assignee to the tmux session of the polecat
// seat it names. It accepts only the explicit <rig>/polecats/<name> shape; a
// crew, two-part or empty assignee names no polecat seat. reg supplies the
// rig's beads prefix, the same source `gt polecat list` derives its session
// names from.
func polecatAssigneeSeat(assignee string, reg *session.PrefixRegistry) (string, bool) {
	parts := strings.Split(strings.TrimSpace(assignee), "/")
	if len(parts) != 3 || parts[1] != "polecats" || parts[0] == "" || parts[2] == "" {
		return "", false
	}
	return session.PolecatSessionName(reg.PrefixForRig(parts[0]), parts[2]), true
}

// claimForCrewSubmit gives a crew submission's bead to the member submitting
// it, so the landing worker's rejection path keeps the bead with a bird owner
// instead of reopening it for dispatch and getting the branch built a second
// time (gt-42cryp). A bead is the submitter's to claim when nobody holds it or
// a polecat seat does: an unassigned bead has no owner to keep it, and a
// polecat seat is the holder a crew submission already stands down. Any other
// holder keeps the bead, so a submission never takes live work from a crew
// member or bird. When the claim replaces a polecat seat, the same Update
// appends the seat as a holder note, so the landing can still name the seat
// the submission took the bead from after the assignee changes (gt-bulryp).
// A failed write is returned, never read as a successful claim.
func claimForCrewSubmit(bd beads.Client, issue *beads.Issue, sender string) error {
	if birdOwnedAssignee(issue.Assignee) {
		return nil
	}
	status := string(beads.StatusInProgress)
	opts := beads.UpdateOptions{Status: &status, Assignee: &sender}
	// Only a non-empty holder can be a polecat seat here: birdOwnedAssignee
	// keeps a bird or crew holder's bead, and an empty assignee names none.
	if holder := strings.TrimSpace(issue.Assignee); holder != "" {
		opts.AppendNotes = land.FormatHolderSeatNote(holder)
	}
	if err := bd.Update(issue.ID, opts); err != nil {
		return fmt.Errorf("claiming %s for %s: %w", issue.ID, sender, err)
	}
	return nil
}

// birdOwnedAssignee reports whether assignee names a holder the landing
// worker's rejection path keeps a bead with: a non-empty assignee with no
// `polecats` path segment. A polecat seat fails it, and so does an empty
// assignee, which is exactly the pair claimForCrewSubmit may claim.
func birdOwnedAssignee(assignee string) bool {
	assignee = strings.TrimSpace(assignee)
	if assignee == "" {
		return false
	}
	for _, seg := range strings.Split(assignee, "/") {
		if seg == "polecats" {
			return false
		}
	}
	return true
}

// standDownCrewHolder tells the polecat that still holds a bead a crew member
// has just submitted to release its seat with `gt done --status DEFERRED`. The
// holder cannot submit the work (a crew branch already did), and its session
// otherwise stays up burning a seat. Every step is best-effort: a nudge or
// comment that fails is logged and the submission still stands.
func standDownCrewHolder(r *doneRun, issue *beads.Issue, bd beads.Client, head string) {
	deps := r.deps
	if deps.polecatSeat == nil || deps.sessionAlive == nil || deps.enqueueNudge == nil {
		return
	}
	assignee := strings.TrimSpace(issue.Assignee)
	if assignee == "" || assignee == r.sender {
		return
	}
	sessionName, ok := deps.polecatSeat(assignee)
	if !ok || !deps.sessionAlive(sessionName) {
		return
	}
	message := fmt.Sprintf(
		"Bead %s was submitted for landing from crew branch %s @ %s: it is landing, not yours to finish. Do not commit, push, or run gt done COMPLETED. Run gt done --status DEFERRED now to release your seat.",
		r.issueID, r.branch, ShortSHA(head))
	if err := deps.enqueueNudge(r.townRoot, sessionName, nudge.QueuedNudge{
		Sender:   r.sender,
		Message:  message,
		Priority: nudge.PriorityNormal,
	}); err != nil {
		style.PrintWarning("could not nudge %s to stand down: %v", sessionName, err)
	}
	comment := fmt.Sprintf(
		"Takeover: crew branch %s @ %s was submitted for landing while %s held this bead; the holder releases its seat with gt done --status DEFERRED",
		land.NoteField(r.branch), head, assignee)
	if err := bd.AddCommentAs(r.issueID, r.sender, comment); err != nil {
		style.PrintWarning("could not record the takeover on %s: %v", r.issueID, err)
	}
}

// checkCrewSubmitRun refuses a crew run that names no branch to submit, no
// bead to mark, or no identity to attribute the submission to. It is the
// first check of every crew submission, before any read or write.
func checkCrewSubmitRun(r *doneRun) error {
	if r.branch == r.defaultBranch || r.branch == "master" {
		return fmt.Errorf("cannot submit the %s/master branch for landing; commit on a crew branch and push it", r.defaultBranch)
	}
	if r.issueID == "" {
		return fmt.Errorf("crew branch %s names no bead; pass --bead <id>", r.branch)
	}
	if r.sender == "" {
		// Nobody to attribute the submission to: refuse before any write.
		return fmt.Errorf("gt done needs BD_ACTOR or git user.name to attribute the submission")
	}
	return nil
}

// submitCrewForLanding marks a crew branch ready to land. The branch must
// already be on origin at HEAD: crew push their own work, so gt done reads
// the tip back rather than pushing. It writes, in order, the submission
// comment, the READY TO LAND block and the gt:ready-to-land label, so a
// labeled bead always says what to land. It never lands anything.
func submitCrewForLanding(r *doneRun) error {
	if err := checkCrewSubmitRun(r); err != nil {
		return err
	}
	repo := r.deps.repo
	workStatus, err := repo.CheckUncommittedWork()
	if err != nil && !(errors.Is(err, git.ErrComparisonUnjudgeable) && workStatus != nil) {
		return fmt.Errorf("checking git status: %w", err)
	}
	// Only the unpushed comparison could not be made (see done.go): the
	// worktree facts are intact and the push applies its own divergence check.
	if workStatus.HasUncommittedChanges && !workStatus.CleanExcludingRuntime() {
		return fmt.Errorf("cannot submit: uncommitted changes are not on the pushed branch\nCommit and push them first\nUncommitted: %s", workStatus.String())
	}

	issue, bd, err := r.deps.source(r.issueID)
	if err != nil {
		return fmt.Errorf("source issue validation failed: %w", err)
	}
	if bd == nil {
		return fmt.Errorf("no beads client for %s", r.issueID)
	}
	// The gate record below writes through r.sourceBD, which the polecat path
	// fills from the same source read; the crew path fills it here.
	r.sourceBD = bd
	target, err := resolveDoneTarget(r, issue)
	if err != nil {
		return err
	}
	baseRef := repo.CleanBaseRef("origin", r.defaultBranch, target)
	fetchRemote := git.RemoteForRef(baseRef)
	if fetchRemote == "" {
		fetchRemote = "origin"
	}
	if err := repo.Fetch(fetchRemote); err != nil {
		return fmt.Errorf("fetching %s: %w", fetchRemote, err)
	}
	ahead, err := repo.CommitsAhead(baseRef, "HEAD")
	if err != nil {
		return fmt.Errorf("counting commits ahead of %s: %w", baseRef, err)
	}
	if ahead == 0 {
		return fmt.Errorf("nothing to land: %s has no commits ahead of %s", r.branch, baseRef)
	}
	if err := refuseUncheckedCriteria(r.issueID, issue); err != nil {
		return err
	}

	head, err := repo.Rev("HEAD")
	if err != nil {
		return fmt.Errorf("resolving HEAD: %w", err)
	}
	if err := refuseHumanIdentity(r, head); err != nil {
		return err
	}
	if err := repo.VerifyPushedCommit("origin", r.branch, head); err != nil {
		return doneExit(doneExitPushUnverified,
			fmt.Sprintf("origin/%s is not at HEAD %s; push it first (git push origin HEAD:%s), then re-run gt done", r.branch, ShortSHA(head), r.branch), err)
	}

	if r.opts.preVerified {
		style.PrintWarning("skipping the local gate (--pre-verified); the rig's Forgejo CI still gates the merged tree")
	} else if err := runDoneLocalGate(r, head); err != nil {
		return err
	}

	return markCrewSubmitted(r, issue, bd, target, head)
}

// markCrewSubmitted claims the bead for the submitter, writes a crew
// submission's three records in order, the submission comment, the READY TO
// LAND block and the label, then prints the outcome. The claim comes first, so
// the landing worker reads a bird as the owner and a rejection keeps the bead
// with it. Every caller has already verified the branch is on origin at head
// and gated it (or said why it did not).
func markCrewSubmitted(r *doneRun, issue *beads.Issue, bd beads.Client, target, head string) error {
	if err := claimForCrewSubmit(bd, issue, r.sender); err != nil {
		return doneExit(doneExitReadyFailed, fmt.Sprintf("could not claim %s for %s", r.issueID, r.sender), err)
	}
	comment := fmt.Sprintf("Submitted for landing: %s @ %s onto %s", land.NoteField(r.branch), head, land.NoteField(target))
	if err := bd.AddCommentAs(r.issueID, r.sender, comment); err != nil {
		return doneExit(doneExitReadyFailed, fmt.Sprintf("could not record the submission on %s", r.issueID), err)
	}
	// Worker names a polecat seat whose intent record the landing worker
	// clears; a crew member has none, so it stays empty.
	work := land.Work{BeadID: r.issueID, Rig: r.rigName, Branch: r.branch, Head: head, Target: target}
	if err := markReadyToLand(bd, r.townRoot, work); err != nil {
		return doneExit(doneExitReadyFailed, fmt.Sprintf("branch %s is on origin at %s but %s could not be marked ready to land", r.branch, ShortSHA(head), r.issueID), err)
	}
	markOverSizeAfterReady(r, bd, issue, r.deps.repo.CleanBaseRef("origin", r.defaultBranch, target), head)

	// The bead is ready to land. A polecat that still holds it must be told to
	// release its seat rather than sit on work another branch is landing.
	standDownCrewHolder(r, issue, bd, head)

	fmt.Fprintf(r.stdout(), "%s Submitted for landing\n", style.Bold.Render("✓"))
	fmt.Fprintf(r.stdout(), "  Bead:   %s\n", r.issueID)
	fmt.Fprintf(r.stdout(), "  Branch: %s @ %s\n", r.branch, ShortSHA(head))
	fmt.Fprintf(r.stdout(), "  Target: %s\n", target)
	fmt.Fprintf(r.stdout(), "  Actor:  %s\n\n", r.sender)
	fmt.Fprintf(r.stdout(), "%s\n", style.Dim.Render("The daemon's landing worker merges it after gating the merged tree."))
	fmt.Fprintln(r.stdout(), crewNextStepLine)
	return nil
}

// crewNextStepLine is the last line a crew submission prints. A crew session
// that has forgotten its workflow still reads what to do next in the output
// it just got: keep building, and when there is nothing to build, wait for
// the landing outcomes (gt-2ass0).
const crewNextStepLine = "Next: keep building. When you have nothing to build, run `gt land wait` to print the outcome of your landings."

// firstNonEmpty is the first of values that is not blank, trimmed.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
