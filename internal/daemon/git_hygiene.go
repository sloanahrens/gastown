package daemon

import (
	"fmt"
	"github.com/steveyegge/gastown/internal/constants"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// The git_hygiene patrol cleans each rig's repository (gitHygieneRepoPath):
// it deletes merged local branches, local agent branches whose remote branch
// is gone, merged agent branches on origin, and crew/ branches on origin whose
// commits have all landed by patch, then runs git gc. It was the
// git-hygiene run.sh plugin (gt-4k3fj.8.5). Two things the script did are
// gone: it cleared every stash, which drops whatever uncommitted work someone
// parked there, and it deleted remote branches through `gh api`; the delete is
// now a git push guarded by the hash the merge check saw.
//
// Every sweep here works on refs/heads/* — the local branches, then origin's
// branches — and fetch --prune on refs/remotes/*. refs/landed/<bead>, which
// keeps a landed head reachable after its branch is reaped (gt-as9v8), is in
// no namespace this patrol touches.
const defaultGitHygieneInterval = 12 * time.Hour

// gitHygienePruneFetchTimeout bounds the patrol's prune fetch, the longest the
// patrol holds the rig's lander lock for it: a landing waits at most this
// long, and a prune that runs longer is logged as failed and tried again on
// the next cycle.
const gitHygienePruneFetchTimeout = 2 * time.Minute

// gitHygieneProtected are branch names the patrol never deletes, besides the
// default and checked-out branches.
var gitHygieneProtected = map[string]bool{"main": true, "master": true, "refinery-patrol": true}

// gitHygieneIntegrationPrefix names the branches a child lands on
// (beads.DetectIntegrationBranch). A fresh one sits at main's tip until the
// first child lands, so IsAncestor calls it merged; the patrol never deletes
// one, local or remote, because the next child would find no branch to target
// and land on main instead (gt-t9vl4).
const gitHygieneIntegrationPrefix = "integration/"

// gitHygieneLocalOrphanPrefixes name the local agent branches deleted once
// origin no longer has them and they hold no commit whose patch origin lacks.
var gitHygieneLocalOrphanPrefixes = []string{"polecat/", "dog/", "fix/", "pr-", "worktree-agent-"}

// gitHygieneRemotePrefixes name the origin branches deleted once merged into
// the default branch.
var gitHygieneRemotePrefixes = []string{"polecat/", "fix/", "pr-", "worktree-agent-"}

// gitHygieneCrewPrefix names the origin branches a crew member pushes. A crew
// branch lands by patch rather than by SHA, so the ancestor test that clears a
// polecat branch never calls it merged; crewKeepReason judges it by cherry.
const gitHygieneCrewPrefix = "crew/"

// gitHygieneResult counts one repository's cleanup.
type gitHygieneResult struct {
	merged, orphan, remote, crew int
	gc                           bool
}

// rigRepo pairs a rig's name with its repository, so the settle fetch takes that rig's lock.
type rigRepo struct{ rig, repo string }

func gitHygieneInterval(config *DaemonPatrolConfig) time.Duration {
	if config != nil && config.Patrols != nil && config.Patrols.GitHygiene != nil {
		if d, err := time.ParseDuration(config.Patrols.GitHygiene.Interval); err == nil && d > 0 {
			return d
		}
	}
	return defaultGitHygieneInterval
}

// triggerGitHygiene runs a git_hygiene cycle on its own goroutine when the
// patrol is due: fetches and gc across every rig take minutes, and inline they
// would stall the heartbeat.
func (d *Daemon) triggerGitHygiene() {
	if !d.isPatrolActive("git_hygiene") {
		return
	}
	dec := evaluatePatrolDue(d.config.TownRoot, "git_hygiene", d.gitHygieneRun.last(), d.clk().Now(), gitHygieneInterval(d.patrol()))
	if !dec.due {
		return
	}
	if !d.gitHygieneRunning.CompareAndSwap(false, true) {
		return
	}
	if dec.warn != "" {
		d.logger.Printf("git_hygiene: WARNING: %s — %s", dec.warn, dec.note)
	}
	go func() {
		defer d.gitHygieneRunning.Store(false)
		defer d.recoverPatrolPanic("git_hygiene")
		d.runGitHygiene()
	}()
}

// gitHygieneRepoPath returns the repository the patrol cleans for r: the
// rig's shared bare repo (<rig>/.repo.git) when it has one, else the working
// clone Rig.RepoPath reports ("" when it has neither).
//
// Cleaning the bare repo keeps the patrol's fetch out of the clone
// the installer merges into after a landing (gt-ckoau), and it is the
// repository polecat.Manager.repoBase and `gt polecat prune` already work in:
// the refs every polecat worktree shares.
//
// The shared bare repo comes from Rig.BareRepoPath, whose HEAD test keeps an
// empty .repo.git/ from standing in for a repository the rig does not have:
// every git command of the cycle would fail against it, and the working clone
// the rig does have would go unclean (gt-nm4b9).
func gitHygieneRepoPath(r *rig.Rig) string {
	if bare := r.BareRepoPath(); bare != "" {
		return bare
	}
	return r.RepoPath()
}

// runGitHygiene cleans every known rig's repository and records the run.
func (d *Daemon) runGitHygiene() {
	cycle := d.startDogCycle("git_hygiene")
	defer cycle.close()
	defer func() {
		d.recordPatrolRun(&d.gitHygieneRun, "git_hygiene", d.clk().Now())
	}()

	var repos []rigRepo
	skipped := 0
	for _, name := range d.getKnownRigs() {
		r := &rig.Rig{Name: name, Path: filepath.Join(d.config.TownRoot, name)}
		p := gitHygieneRepoPath(r)
		if p == "" {
			// A legacy mayor/rig-only rig has no repository the patrol cleans. Log
			// and count it, so it does not drop out of the patrol silently
			// (gt-3lvcjz.30).
			skipped++
			d.logger.Printf("git_hygiene: rig %s: skipped, no %s/%s and no working clone (a legacy mayor/rig-only rig is not cleaned)", name, name, constants.DirRepoGit)
			continue
		}
		repos = append(repos, rigRepo{rig: name, repo: p})
	}
	// No repository to clean is the failure the script guarded against
	// (gt-chqi): a run over nothing must not read as a clean run.
	if len(repos) == 0 {
		cycle.failStep("repos", "no rig has a repository (mayor/rigs.json lists none, or none has a "+constants.DirRepoGit+" or a working clone)")
		return
	}

	var total gitHygieneResult
	for _, rr := range repos {
		res := d.cleanRigRepo(rr.rig, rr.repo)
		total.merged += res.merged
		total.orphan += res.orphan
		total.remote += res.remote
		total.crew += res.crew
		d.logger.Printf("git_hygiene: %s: %d merged, %d orphan, %d remote, %d crew, gc=%t", rr.repo, res.merged, res.orphan, res.remote, res.crew, res.gc)
	}
	summary := fmt.Sprintf("%d repo(s): %d merged, %d orphan, %d remote branch(es) deleted, %d crew branch(es) deleted, %d rig(s) skipped", len(repos), total.merged, total.orphan, total.remote, total.crew, skipped)
	if total.merged+total.orphan+total.remote+total.crew == 0 {
		cycle.skipStep("branches", summary)
		return
	}
	d.logger.Printf("git_hygiene: %s", summary)
	cycle.closeStep("branches")
}

// cleanRigRepo cleans one repository. Every git failure is logged and the
// rest of the cleanup goes on, as the script's `|| true` did — including the
// branch delete git refuses for a branch a worktree still has checked out.
// That refusal protects only a live polecat: a polecat whose session died
// before gt done pushed leaves its branch ref in the shared bare repo with no
// worktree, so an orphan branch is kept while it holds commits origin lacks
// (gt-a0jxl).
func (d *Daemon) cleanRigRepo(rig, repo string) gitHygieneResult {
	var res gitHygieneResult
	g := d.gitAt(repo)
	logf := func(format string, args ...interface{}) {
		d.logger.Printf("git_hygiene: %s: "+format, append([]interface{}{repo}, args...)...)
	}

	// The prune fetch updates every refs/remotes/origin/* ref, including the
	// target the landing writes under the rig's lander lock, so it runs under
	// that lock and bounded: a landing waits at most
	// gitHygienePruneFetchTimeout behind it (gt-qrh6y5).
	if err := d.underRigGitLock(rig, func() error {
		return g.FetchPruneWithTimeout("origin", gitHygienePruneFetchTimeout)
	}); err != nil {
		logf("fetch --prune: %v", err)
	}
	def := g.RemoteDefaultBranch()
	cur, _ := g.CurrentBranch()
	keep := func(b string) bool {
		return b == "" || b == def || b == cur || gitHygieneProtected[b] ||
			strings.HasPrefix(b, "merge/") || strings.HasPrefix(b, gitHygieneIntegrationPrefix)
	}

	// origin's branches, from ls-remote. When origin cannot be read, no
	// branch can be called orphaned or merged on origin, so only merged
	// local branches are deleted.
	remoteRefs, err := g.ListRemoteRefsWithHashes("origin", "refs/heads/")
	remoteOK := err == nil
	if !remoteOK {
		logf("ls-remote origin: %v", err)
	}
	onRemote := map[string]string{}
	for _, ref := range remoteRefs {
		onRemote[strings.TrimPrefix(ref.Name, "refs/heads/")] = ref.Hash
	}

	// The bases an orphaned branch is judged against, resolved once per
	// repository.
	var bases []string
	var basesErr error
	if remoteOK {
		bases, basesErr = hygieneBases(g, def, onRemote, func(fn func() error) error { return d.underRigGitLock(rig, fn) })
	}

	branches, err := g.ListBranches("")
	if err != nil {
		logf("list branches: %v", err)
	}
	for _, b := range branches {
		if keep(b) {
			continue
		}
		if merged, _ := g.IsAncestor(b, def); merged {
			if err := g.DeleteBranch(b, false); err != nil {
				logf("delete merged %s: %v", b, err)
				continue
			}
			res.merged++
			continue
		}
		if _, ok := onRemote[b]; !remoteOK || ok || !hasAnyPrefix(b, gitHygieneLocalOrphanPrefixes) {
			continue
		}
		// Every orphan prefix, not polecat/* alone: the delete below is
		// forced, and any of these branches can hold the only copy of a
		// session's work (gt-era1g).
		holds, err := holdsUnpushedWork(g, bases, basesErr, b)
		if err != nil {
			logf("keep orphan %s: cannot tell whether it holds unpushed commits: %v", b, err)
			continue
		}
		if holds {
			logf("keep orphan %s: it holds commits that are not on origin", b)
			continue
		}
		if err := g.DeleteBranch(b, true); err != nil {
			logf("delete orphan %s: %v", b, err)
			continue
		}
		res.orphan++
	}

	for b, hash := range onRemote {
		if keep(b) || !hasAnyPrefix(b, gitHygieneRemotePrefixes) {
			continue
		}
		if merged, _ := g.IsAncestor(hash, "origin/"+def); !merged {
			continue
		}
		// The snapshot may be stale: re-read b's tip before the delete.
		tip, err := freshOriginTip(g, b)
		if err != nil {
			logf("keep origin/%s: cannot re-read its tip: %v", b, err)
			continue
		}
		if tip == "" {
			logf("origin/%s is already gone", b)
			continue
		}
		// A tip that moved since the sweep read it is judged next cycle: a
		// delete at the old hash would be refused as stale.
		if tip != hash {
			logf("keep origin/%s: its tip moved to %s since the sweep read it", b, tip)
			continue
		}
		if err := g.DeleteRemoteBranchIfAt("origin", b, hash); err != nil {
			logf("delete origin/%s: %v", b, err)
			continue
		}
		res.remote++
	}

	// The crew sweep runs beside the remote one: a crew/ branch is deleted once
	// it has landed on origin's default branch by patch (crewKeepReason), with
	// the same hash-guarded delete. Integration branches are never candidates;
	// they are logged here so each kept one says why.
	interval := gitHygieneInterval(d.patrol())
	for b, hash := range onRemote {
		if strings.HasPrefix(b, gitHygieneIntegrationPrefix) {
			logf("keep origin/%s: integration branches are never deleted (gt-t9vl4)", b)
			continue
		}
		if keep(b) || !strings.HasPrefix(b, gitHygieneCrewPrefix) {
			continue
		}
		reason, err := d.crewKeepReason(g, basesErr, def, hash, interval)
		if err != nil {
			logf("keep origin/%s: cannot tell whether it has landed: %v", b, err)
			continue
		}
		if reason != "" {
			logf("keep origin/%s: %s", b, reason)
			continue
		}
		// The snapshot may be stale: judge the tip origin holds now, as the
		// merged sweep does (gt-dhb1ua).
		tip, err := freshOriginTip(g, b)
		if err != nil {
			logf("keep origin/%s: cannot re-read its tip: %v", b, err)
			continue
		}
		if tip == "" {
			logf("origin/%s is already gone", b)
			continue
		}
		if tip != hash {
			logf("keep origin/%s: its tip moved to %s since the sweep read it", b, tip)
			continue
		}
		if err := g.DeleteRemoteBranchIfAt("origin", b, hash); err != nil {
			logf("delete origin/%s: %v", b, err)
			continue
		}
		res.crew++
	}

	if err := g.GC(); err != nil {
		logf("gc: %v", err)
	} else {
		res.gc = true
	}
	return res
}

// hygieneBases resolves the refs an orphaned branch is judged against: origin's
// default branch, then every integration branch origin has, each made to name
// the tip ls-remote reported for it. Each settle fetch runs inside under, the
// rig's lander git lock (gt-0a5kea). An error means the check cannot run, and
// callers keep the branch.
func hygieneBases(g daemonGit, def string, onRemote map[string]string, under func(fn func() error) error) ([]string, error) {
	var integration []string
	for name := range onRemote {
		if strings.HasPrefix(name, gitHygieneIntegrationPrefix) {
			integration = append(integration, name)
		}
	}
	sort.Strings(integration)
	names := append([]string{def}, integration...)
	bases := make([]string, 0, len(names))
	for _, name := range names {
		if err := under(func() error { return settleOriginRef(g, name, onRemote[name]) }); err != nil {
			return nil, err
		}
		bases = append(bases, "origin/"+name)
	}
	return bases, nil
}

// settleOriginRef makes refs/remotes/origin/<branch> name the tip ls-remote
// reported for it, fetching that one ref when this repository lacks it or holds
// another commit. cherry reads the bases through these refs, and the cycle's
// fetch is not proof they were written: a fetch that fails is logged and the
// cleanup goes on, and a repository that never fetched has none of them. An
// unresolved base would make every orphan read as holding unpushed work
// (gt-era1g).
func settleOriginRef(g daemonGit, branch, want string) error {
	// ls-remote did not report the branch, so origin has none to read.
	if want == "" {
		return fmt.Errorf("origin has no %s branch", branch)
	}
	ref := "refs/remotes/origin/" + branch
	if have, err := g.Rev(ref); err == nil && strings.TrimSpace(have) == want {
		return nil
	}
	return g.FetchRefspecWithTimeout("origin", "+refs/heads/"+branch+":"+ref, git.RemoteQueryTimeout)
}

// freshOriginTip re-reads origin's tip for branch b, so the delete is judged on
// origin now rather than on the cycle's one ls-remote (gt-4xu2q4); "" with a
// nil error means origin no longer has b, and an error keeps the branch.
func freshOriginTip(g daemonGit, b string) (string, error) {
	refs, err := g.ListRemoteRefsWithHashes("origin", "refs/heads/"+b)
	if err != nil {
		return "", err
	}
	for _, ref := range refs {
		// The call matches refs/heads/<b>*, so b+x siblings come back too.
		if ref.Name == "refs/heads/"+b {
			return ref.Hash, nil
		}
	}
	return "", nil
}

// crewKeepReason says why origin's crew branch at hash is kept, or returns ""
// when it can be reaped. A merge commit beyond origin's default branch keeps it
// first: git cherry lists non-merge commits only, so it cannot judge a merge,
// and a merge can carry content (its conflict resolution) that no patch on the
// base reproduces. Otherwise a commit whose patch is on no base keeps it. Then
// every non-merge commit beyond the base is patch-equivalent, and the branch is
// reaped however old its tip is. A branch with no commit at all beyond the base
// is reaped only once its tip is older than the patrol interval, so a branch cut
// a moment ago is not reaped. An error means the answer is unknown, and the
// caller keeps the branch (gt-eyy06f).
func (d *Daemon) crewKeepReason(g daemonGit, basesErr error, def, hash string, interval time.Duration) (string, error) {
	if basesErr != nil {
		return "", basesErr
	}
	base := "origin/" + def
	merges, err := g.MergeCommitsAhead(base, hash)
	if err != nil {
		return "", err
	}
	if merges > 0 {
		return "it has a merge commit beyond " + base + ", which cherry cannot judge", nil
	}
	out, err := g.Cherry(base, hash)
	if err != nil {
		return "", err
	}
	if git.CountCherryUnmergedCommits(out) > 0 {
		return "it holds commits that are not on " + base, nil
	}
	if strings.TrimSpace(out) != "" {
		return "", nil
	}
	tip, err := g.CommitTime(hash)
	if err != nil {
		return "", err
	}
	if age := d.clk().Now().Sub(tip); age <= interval {
		return fmt.Sprintf("it has no commit beyond %s and its tip is %s old, within the %s interval", base, age.Round(time.Second), interval), nil
	}
	return "", nil
}

// holdsUnpushedWork reports whether local branch b has a commit whose patch is
// on none of bases, the test polecat.Manager.PlanStaleBranches applies
// (gt-429ue). Patch identity keeps a rebased or squash-landed branch from
// reading as unpushed work. An error — from resolving the bases or from cherry
// — means the answer is unknown, and callers keep the branch.
func holdsUnpushedWork(g daemonGit, bases []string, basesErr error, b string) (bool, error) {
	if basesErr != nil {
		return false, basesErr
	}
	return polecat.UnmergedOnAllBases(g.Cherry, bases, "refs/heads/"+b)
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
