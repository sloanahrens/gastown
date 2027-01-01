package gitfake

import (
	"crypto/sha1" //nolint:gosec // G505: patch ids, not security
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/git"
)

// Repo is the part of *git.Git the fake answers: the methods converted
// consumers call. *git.Git satisfies it, and RunRepoContract holds both to
// the same behavior.
type Repo interface {
	Rev(ref string) (string, error)
	UpdateRef(ref, commit string) error
	IsAncestor(ancestor, descendant string) (bool, error)
	HasObject(sha string) (bool, error)
	MergeBase(a, b string) (string, error)
	CommitTime(rev string) (time.Time, error)
	CommitLandedOnTarget(remote, target, commit string) bool
	TreesIdentical(a, b string) (bool, error)
	CommitMessages(base, head string) ([]git.CommitMessage, error)
	AddedFiles(base, head string) ([]git.AddedFile, error)
	BlobBytes(blob string) ([]byte, error)
	CommitLineStatsInRange(revRange string, limit int) ([]git.CommitLineStats, error)
	DiffNameOnly(base, head string) ([]string, error)
	DiffNumstat(base, head string) (string, error)
	AddedLinesBetween(base, head string) (int, error)
	DiffPathsNameOnly(a, b string, paths []string) ([]string, error)
	ShowFileAtRev(ref, path string) (string, error)
	ShowFileBytesAtRev(ref, path string) ([]byte, error)
	GrepFilesAtRev(rev string, needles ...string) ([]string, error)
	PatchID(base, head string) (string, error)
	PatchIDVerbatim(base, head string) (string, error)
	PatchIDZeroContext(base, head string) (string, error)
	FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error
	FetchRefWithoutTracking(remote, ref string, timeout time.Duration) error
	FetchRefspecWithEnv(remote, refspec string, env []string) error
	RemoteBranchTip(remote, branch string) (string, error)
	PushRemoteBranchTip(remote, branch string) (string, error)
	ListRemoteRefsWithHashes(remote, prefix string) ([]git.RemoteRef, error)
	ListRemoteRefsWithHashesEnv(remote, prefix string, env []string) ([]git.RemoteRef, error)
	DeleteRemoteBranchIfAt(remote, branch, expectedHash string) error
	Push(remote, refspec string, force bool) error
	PushWithEnv(remote, refspec string, force bool, env []string) error
	PushForceWithLease(remote, refspec, branchRef, expectedSHA string) error
	VerifyPushedCommit(remote, branch, commit string) error
	VerifyPushedCommitReachableFromPushTarget(remote, branch, commit string) error
	FindCommitMatching(ref, pattern string) (string, error)
	FindCommitMatchingSubject(ref, prefix string) (string, error)
	Parents(commit string) ([]string, error)
	WorktreeAddDetached(path, ref string) error
	WorktreeRemove(path string, force bool) error
	WorktreePrune() error
	MergeNoFF(branch, message string) error
	MergeSquash(branch, message string) error
	GetConflictingFiles() ([]string, error)
	AbortMerge() error
	ResetHard(ref string) error

	// Clones and remotes (clone.go).
	CloneBareWithBranch(url, dest, branch string) error
	CloneBareWithReferenceAndBranch(url, dest, reference, branch string) error
	CloneBarePartialWithBranch(url, dest, filter, branch string) error
	CloneBarePartialWithReferenceAndBranch(url, dest, filter, reference, branch string) error
	CloneBranch(url, dest, branch string) error
	CloneBranchWithReference(url, dest, branch, reference string) error
	CloneFull(url, dest string) error
	CloneFullWithReference(url, dest, reference string) error
	CloneBranchFull(url, dest, branch string) error
	CloneBranchFullWithReference(url, dest, branch, reference string) error
	CloneBranchPartial(url, dest, branch, filter string) error
	CloneBranchPartialWithReference(url, dest, branch, filter, reference string) error
	RemoteHasRefs(remote string) (bool, error)
	FetchBranchShallow(remote, branch string) error
	RemoteURL(remote string) (string, error)
	GetPushURL(remote string) (string, error)
	ConfigurePushURL(remote, pushURL string) error
	ClearPushURL(remote string) error
	AddUpstreamRemote(upstreamURL string) error
	InitSparseCheckout(repoPath string, paths []string) error
	IsRepo() bool
	IsEmpty() (bool, error)
	DefaultBranch() string
	RemoteDefaultBranch() string
	RefExists(ref string) (bool, error)
	CommonDir() (string, error)
}

var _ Repo = (*git.Git)(nil)

// handle is Repo for one directory: a repository, or a worktree of one.
type handle struct {
	f   *Fake
	dir string
}

var _ Repo = (*handle)(nil)

// locate finds the repository and worktree at h.dir. wt is nil for a bare
// repository. Callers hold f.mu.
func (h *handle) locate(args ...string) (*repo, *worktree, error) {
	if r, wt := h.f.at(h.dir); r != nil && onDisk(r, wt) {
		return r, wt, nil
	}
	// Like git, an existing directory inside a checkout resolves to that
	// checkout; a directory that does not exist is no repository at all
	// (git.Git refuses a missing working directory before running git).
	if _, err := os.Stat(h.dir); err == nil {
		for dir := filepath.Dir(h.dir); ; dir = filepath.Dir(dir) {
			if r, wt := h.f.at(dir); r != nil && onDisk(r, wt) {
				return r, wt, nil
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	return nil, nil, gitErr(128, "fatal: not a git repository (or any of the parent directories): .git", args...)
}

// workTree is locate for commands that need a checkout.
func (h *handle) workTree(args ...string) (*repo, *worktree, error) {
	r, wt, err := h.locate(args...)
	if err != nil {
		return nil, nil, err
	}
	if wt == nil {
		return nil, nil, gitErr(128, "fatal: this operation must be run in a work tree", args...)
	}
	return r, wt, nil
}

func headOf(r *repo, wt *worktree) string {
	if wt != nil && wt != r.main {
		return wt.head
	}
	return r.head
}

// headCommit resolves HEAD in wt.
func headCommit(r *repo, wt *worktree) string {
	head := headOf(r, wt)
	if strings.HasPrefix(head, "refs/") {
		return r.refs[head]
	}
	return head
}

// setHead moves wt's HEAD: the branch it is on, or the detached commit.
func setHead(r *repo, wt *worktree, id string) {
	head := headOf(r, wt)
	switch {
	case strings.HasPrefix(head, "refs/"):
		r.refs[head] = id
	case wt != nil && wt != r.main:
		wt.head = id
	default:
		r.head = id
	}
}

// resolve finds the commit rev names in r, the way rev-parse searches refs.
// A full id must be one r holds.
func (h *handle) resolve(r *repo, wt *worktree, rev string) (string, bool) {
	rev = strings.TrimSuffix(rev, "^{commit}")
	if rev == "HEAD" {
		id := headCommit(r, wt)
		return id, id != ""
	}
	if isFullID(rev) {
		return rev, r.has[rev]
	}
	for _, ref := range []string{rev, "refs/" + rev, "refs/tags/" + rev, "refs/heads/" + rev, "refs/remotes/" + rev, "refs/remotes/" + rev + "/HEAD"} {
		if id, ok := r.refs[ref]; ok {
			return id, true
		}
	}
	return "", false
}

func unknownRevision(rev string, args ...string) error {
	return gitErr(128, fmt.Sprintf("fatal: ambiguous argument '%s': unknown revision or path not in the working tree.\nUse '--' to separate paths from revisions, like this:\n'git <command> [<revision>...] -- [<file>...]'", rev), args...)
}

// remoteRepo finds the repository remote names from r: a configured remote,
// or a path.
func (h *handle) remoteRepo(r *repo, remote string, args ...string) (*repo, error) {
	url, ok := r.remotes[remote]
	if !ok {
		url = remote
	}
	return h.repoAtURL(r, url, remote, args...)
}

// pushRepo finds the repository remote names for a push: its push URL when
// one is set, else its fetch URL or a path, resolved the way Push (push.go)
// resolves where it writes.
func (h *handle) pushRepo(r *repo, remote string, args ...string) (*repo, error) {
	url, ok := r.pushURLs[remote]
	if !ok {
		url, ok = r.remotes[remote]
	}
	if !ok {
		url = remote
	}
	return h.repoAtURL(r, url, url, args...)
}

// repoAtURL finds the repository at url, failing with the error git prints
// when it resolves to none. name is what the message names: the remote for a
// fetch read, the resolved URL for a push read, as Push does.
func (h *handle) repoAtURL(r *repo, url, name string, args ...string) (*repo, error) {
	if !filepath.IsAbs(url) {
		url = filepath.Join(r.path, url)
	}
	if rr := h.f.repos[clean(url)]; rr != nil {
		return rr, nil
	}
	return nil, gitErr(128, fmt.Sprintf("fatal: '%s' does not appear to be a git repository\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.", name), args...)
}

func (h *handle) Rev(ref string) (string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"rev-parse", ref}
	r, wt, err := h.locate(args...)
	if err != nil {
		return "", err
	}
	// rev-parse echoes a bare full id without looking it up.
	if isFullID(ref) {
		return ref, nil
	}
	id, ok := h.resolve(r, wt, ref)
	if !ok {
		return "", unknownRevision(ref, args...)
	}
	return id, nil
}

func isFullID(s string) bool {
	if len(s) != 40 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (h *handle) IsAncestor(ancestor, descendant string) (bool, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"merge-base", "--is-ancestor", ancestor, descendant}
	r, wt, err := h.locate(args...)
	if err != nil {
		return false, err
	}
	a, ok := h.resolve(r, wt, ancestor)
	if !ok {
		return false, gitErr(128, "fatal: Not a valid commit name "+ancestor, args...)
	}
	d, ok := h.resolve(r, wt, descendant)
	if !ok {
		return false, gitErr(128, "fatal: Not a valid commit name "+descendant, args...)
	}
	return h.f.isAncestor(a, d), nil
}

// HasObject is git cat-file -e: an object the repository does not hold is false
// with no error, and only a repository that cannot be read is an error.
func (h *handle) HasObject(sha string) (bool, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	r, wt, err := h.locate("cat-file", "-e", sha)
	if err != nil {
		return false, err
	}
	_, ok := h.resolve(r, wt, sha)
	return ok, nil
}

func (h *handle) TreesIdentical(a, b string) (bool, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	r, wt, err := h.locate("rev-parse", a+"^{tree}")
	if err != nil {
		return false, fmt.Errorf("resolve tree of %s: %w", a, err)
	}
	ai, ok := h.resolve(r, wt, a)
	if !ok {
		return false, fmt.Errorf("resolve tree of %s: %w", a, unknownRevision(a+"^{tree}", "rev-parse", a+"^{tree}"))
	}
	bi, ok := h.resolve(r, wt, b)
	if !ok {
		return false, fmt.Errorf("resolve tree of %s: %w", b, unknownRevision(b+"^{tree}", "rev-parse", b+"^{tree}"))
	}
	return sameTree(h.f.treeOf(ai), h.f.treeOf(bi)), nil
}

// DiffNameOnly returns the paths whose content differs between base and head,
// the shape *git.Git answers from `git diff --name-only --no-renames
// base...head`: the paths on both sides of a move, which a content comparison
// never pairs. The fake compares the two trees directly and so never computes
// a merge base: it agrees with *git.Git only while base is an ancestor of
// head, which every caller building head on base satisfies. A caller whose
// base is not an ancestor must not read the fake's answer as git's.
func (h *handle) DiffNameOnly(base, head string) ([]string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"diff", "--name-only", "--no-renames", base + "..." + head}
	r, wt, err := h.locate(args...)
	if err != nil {
		return nil, err
	}
	b, ok := h.resolve(r, wt, base)
	if !ok {
		return nil, unknownRevision(base+"..."+head, args...)
	}
	hd, ok := h.resolve(r, wt, head)
	if !ok {
		return nil, unknownRevision(base+"..."+head, args...)
	}
	from, to := h.f.treeOf(b), h.f.treeOf(hd)
	var out []string
	for p, c := range to {
		if fc, ok := from[p]; !ok || fc != c {
			out = append(out, p)
		}
	}
	for p := range from {
		if _, ok := to[p]; !ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// DiffNumstat returns base..head as `git diff --numstat --no-renames` does:
// one "added<TAB>removed<TAB>path" line per changed path. The fake's files
// hold text, so no line ever carries the "-" of a binary file.
func (h *handle) DiffNumstat(base, head string) (string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"diff", "--numstat", "--no-renames", base + ".." + head}
	r, wt, err := h.locate(args...)
	if err != nil {
		return "", err
	}
	b, ok := h.resolve(r, wt, base)
	if !ok {
		return "", unknownRevision(base+".."+head, args...)
	}
	hd, ok := h.resolve(r, wt, head)
	if !ok {
		return "", unknownRevision(base+".."+head, args...)
	}
	from, to := h.f.treeOf(b), h.f.treeOf(hd)
	var lines []string
	for _, p := range changedPaths(from, to) {
		removed, added := lineDiff(from[p], to[p])
		lines = append(lines, fmt.Sprintf("%d\t%d\t%s", len(added), len(removed), p))
	}
	// git.Git trims the command's output, so no line ends in a newline.
	return strings.Join(lines, "\n"), nil
}

// AddedLinesBetween returns the lines head adds over the merge base of base
// and head, as *git.Git does: a lock file adds nothing. Only exact moves are
// recognized, so an added path whose content equals that of a path the range
// removes adds nothing, and each removed path matches once; git's partial
// similarity renames count in full here.
func (h *handle) AddedLinesBetween(base, head string) (int, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"diff", "--numstat", "-z", "-M", "--merge-base", "--end-of-options", base, head}
	b, hd, err := h.resolveRange(base, head, args...)
	if err != nil {
		return 0, err
	}
	mb := h.f.mergeBase(b, hd)
	if mb == "" {
		return 0, fmt.Errorf("git %s: no merge base found", strings.Join(args, " "))
	}
	return addedBetweenTrees(h.f.treeOf(mb), h.f.treeOf(hd)), nil
}

// addedBetweenTrees is the lines to adds over from; lock files and exact moves add none.
func addedBetweenTrees(from, to map[string]string) int {
	removed := map[string]int{}
	for p, c := range from {
		if _, ok := to[p]; !ok {
			removed[c]++
		}
	}
	added := 0
	for _, p := range changedPaths(from, to) {
		content, present := to[p]
		if _, existed := from[p]; present && !existed && removed[content] > 0 {
			removed[content]--
			continue
		}
		if git.IsLockFile(p) {
			continue
		}
		_, lines := lineDiff(from[p], to[p])
		added += len(lines)
	}
	return added
}

// DiffPathsNameOnly is *git.Git's direct two-ref diff restricted to paths:
// DiffNameOnly's merge-base range is the wrong comparison for "does this
// tree equal that commit's for the files I touched".
func (h *handle) DiffPathsNameOnly(a, b string, paths []string) ([]string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := append([]string{"diff", "--name-only", "--no-renames", a, b, "--"}, paths...)
	r, wt, err := h.locate(args...)
	if err != nil {
		return nil, err
	}
	from, ok := h.resolve(r, wt, a)
	if !ok {
		return nil, unknownRevision(a, args...)
	}
	to, ok := h.resolve(r, wt, b)
	if !ok {
		return nil, unknownRevision(b, args...)
	}
	fromTree, toTree := h.f.treeOf(from), h.f.treeOf(to)
	want := make(map[string]bool, len(paths))
	for _, p := range paths {
		want[clean(p)] = true
	}
	var out []string
	for p := range want {
		if fromTree[p] != toTree[p] {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// ShowFileAtRev returns path's contents at ref, or git.ErrNotAtRef when ref's
// tree has no such path. A ref that does not resolve stays an error, like
// *git.Git: an absent path and a broken ref must not read the same.
func (h *handle) ShowFileAtRev(ref, path string) (string, error) {
	data, err := h.ShowFileBytesAtRev(ref, path)
	return strings.TrimSpace(string(data)), err
}

// ShowFileBytesAtRev returns path's exact contents at ref, untrimmed, as
// *git.Git's ShowFileBytesAtRev does, with the same ErrNotAtRef split.
func (h *handle) ShowFileBytesAtRev(ref, path string) ([]byte, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"show", ref + ":" + path}
	r, wt, err := h.locate(args...)
	if err != nil {
		return nil, err
	}
	id, ok := h.resolve(r, wt, ref)
	if !ok {
		return nil, fmt.Errorf("%w: %w", git.ErrRefNotFound, unknownRevision(ref, args...))
	}
	content, ok := h.f.treeOf(id)[path]
	if !ok {
		return nil, git.ErrNotAtRef
	}
	return []byte(content), nil
}

// GrepFilesAtRev lists the tracked files of rev holding any needle as a fixed string, sorted, as *git.Git does.
func (h *handle) GrepFilesAtRev(rev string, needles ...string) ([]string, error) {
	if rev == "" || strings.HasPrefix(rev, "-") || len(needles) == 0 {
		return nil, fmt.Errorf("git grep: bad revision or no needle")
	}
	for _, needle := range needles {
		if needle == "" || strings.ContainsAny(needle, "\n\x00") {
			return nil, fmt.Errorf("git grep: bad needle")
		}
	}
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"grep", "-l", "-z", "-F", rev, "--"}
	r, wt, err := h.locate(args...)
	if err != nil {
		return nil, err
	}
	id, ok := h.resolve(r, wt, rev)
	if !ok {
		return nil, unknownRevision(rev, args...)
	}
	var out []string
	for p, content := range h.f.treeOf(id) {
		for _, needle := range needles {
			if strings.Contains(content, needle) {
				out = append(out, p)
				break
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// resolveRange resolves base..head for a log.
func (h *handle) resolveRange(base, head string, args ...string) (string, string, error) {
	r, wt, err := h.locate(args...)
	if err != nil {
		return "", "", err
	}
	b, ok := h.resolve(r, wt, base)
	if !ok {
		return "", "", unknownRevision(base+".."+head, args...)
	}
	hd, ok := h.resolve(r, wt, head)
	if !ok {
		return "", "", unknownRevision(base+".."+head, args...)
	}
	return b, hd, nil
}

func (h *handle) CommitMessages(base, head string) ([]git.CommitMessage, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	b, hd, err := h.resolveRange(base, head, "log", "--format=%H%x1f%B%x1e", base+".."+head)
	if err != nil {
		return nil, err
	}
	var msgs []git.CommitMessage
	for _, c := range h.f.rangeCommits(b, hd) {
		msgs = append(msgs, git.CommitMessage{SHA: c.id, Message: strings.TrimSpace(c.message)})
	}
	return msgs, nil
}

func (h *handle) CommitLineStatsInRange(revRange string, limit int) ([]git.CommitLineStats, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"log", "--no-merges", "--numstat", "--format=%H%n%s", "-n", fmt.Sprint(limit), revRange}
	base, head, ok := strings.Cut(revRange, "..")
	if !ok {
		return nil, fmt.Errorf("gitfake: CommitLineStatsInRange takes base..head, got %q", revRange)
	}
	b, hd, err := h.resolveRange(base, head, args...)
	if err != nil {
		return nil, err
	}
	var stats []git.CommitLineStats
	for _, c := range h.f.rangeCommits(b, hd) {
		if len(c.parents) > 1 {
			continue
		}
		if len(stats) == limit {
			break
		}
		var parent map[string]string
		if len(c.parents) == 1 {
			parent = h.f.treeOf(c.parents[0])
		}
		s := git.CommitLineStats{Commit: c.id, Subject: strings.TrimSpace(strings.SplitN(c.message, "\n", 2)[0])}
		for _, p := range changedPaths(parent, c.tree) {
			removed, added := lineDiff(parent[p], c.tree[p])
			s.Added += len(added)
			s.Removed += len(removed)
		}
		stats = append(stats, s)
	}
	return stats, nil
}

// changedPaths returns the paths whose content differs between a and b,
// sorted.
func changedPaths(a, b map[string]string) []string {
	var paths []string
	for p, c := range a {
		if bc, ok := b[p]; !ok || bc != c {
			paths = append(paths, p)
		}
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	return paths
}

// PatchID hashes the change base..head the way patch-id --stable does over
// git's default diff: the lines each file removes and adds and the three lines
// of context around them, without line numbers or whitespace. The same change
// on another base has the same id only while its neighbors are unchanged.
func (h *handle) PatchID(base, head string) (string, error) {
	return h.patchID(base, head, 3, false)
}

// PatchIDVerbatim hashes the change base..head the way patch-id --verbatim
// does: the same lines as PatchID with their whitespace kept, so an edit that
// changes only whitespace gets another id.
func (h *handle) PatchIDVerbatim(base, head string) (string, error) {
	return h.patchID(base, head, 3, true)
}

// PatchIDZeroContext is PatchID over git diff -U0: only the removed and added
// lines, so the id is the change alone, whatever surrounds it.
func (h *handle) PatchIDZeroContext(base, head string) (string, error) {
	return h.patchID(base, head, 0, false)
}

func (h *handle) patchID(base, head string, ctx int, verbatim bool) (string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	b, hd, err := h.resolveRange(base, head, "diff", base+".."+head)
	if err != nil {
		return "", err
	}
	bt, ht := h.f.treeOf(b), h.f.treeOf(hd)
	paths := changedPaths(bt, ht)
	if len(paths) == 0 {
		return "", fmt.Errorf("git patch-id produced no output for range %s..%s", base, head)
	}
	sum := sha1.New() //nolint:gosec // G401: patch ids, not security
	for _, p := range paths {
		fmt.Fprintf(sum, "%s\x00", p)
		for _, l := range contextLines(bt[p], ht[p], ctx) {
			text := strings.Join(strings.Fields(l[1:]), "")
			if verbatim {
				text = l[1:]
			}
			fmt.Fprintf(sum, "%c%s\x00", l[0], text)
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// FetchRefWithoutTracking copies ref's objects and writes no tracking ref. The
// fake keeps no remote.<name>.fetch mapping, so a bare ref writes none here
// either; the Contract row for this method checks that against git, where the
// mapping writes one unless --refmap= empties it. The fake models no mapping on
// purpose: daemon tests assert which method was called.
func (h *handle) FetchRefWithoutTracking(remote, ref string, timeout time.Duration) error {
	return h.FetchRefspecWithTimeout(remote, ref, timeout)
}

// FetchRefspecWithEnv is FetchRefspecWithTimeout; the fake models no process
// environment, so the variables git would run with (a deploy key's
// GIT_SSH_COMMAND) change nothing here.
func (h *handle) FetchRefspecWithEnv(remote, refspec string, _ []string) error {
	return h.FetchRefspecWithTimeout(remote, refspec, 0)
}

func (h *handle) FetchRefspecWithTimeout(remote, refspec string, _ time.Duration) error {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"fetch", remote, refspec}
	r, _, err := h.locate(args...)
	if err != nil {
		return err
	}
	rr, err := h.remoteRepo(r, remote, args...)
	if err != nil {
		return err
	}
	force := strings.HasPrefix(refspec, "+")
	src, dst, _ := strings.Cut(strings.TrimPrefix(refspec, "+"), ":")
	if !strings.HasPrefix(src, "refs/") {
		src = "refs/heads/" + src
	}
	id, ok := rr.refs[src]
	if !ok {
		return gitErr(128, "fatal: couldn't find remote ref "+src, args...)
	}
	h.f.copyObjects(r, id)
	if dst == "" {
		return nil
	}
	if cur, ok := r.refs[dst]; ok && !force && !h.f.isAncestor(cur, id) {
		return gitErr(1, fmt.Sprintf(" ! [rejected]        %s -> %s  (non-fast-forward)", src, dst), args...)
	}
	r.refs[dst] = id
	return nil
}

// RemoteBranchTip is the tip of refs/heads/<branch> at remote's fetch URL:
// empty for a missing branch, an error for a remote that does not resolve.
func (h *handle) RemoteBranchTip(remote, branch string) (string, error) {
	return h.remoteTip(remote, branch, h.remoteRepo)
}

// PushRemoteBranchTip is RemoteBranchTip at the push URL where Push writes
// when one is set, else the fetch URL.
func (h *handle) PushRemoteBranchTip(remote, branch string) (string, error) {
	return h.remoteTip(remote, branch, h.pushRepo)
}

// remoteTip reads refs/heads/<branch> at the repository resolve finds.
func (h *handle) remoteTip(remote, branch string, resolve func(*repo, string, ...string) (*repo, error)) (string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"ls-remote", remote, "refs/heads/" + branch}
	r, _, err := h.locate(args...)
	if err != nil {
		return "", err
	}
	rr, err := resolve(r, remote, args...)
	if err != nil {
		return "", err
	}
	return rr.refs["refs/heads/"+branch], nil
}

func (h *handle) PushForceWithLease(remote, refspec, branchRef, expectedSHA string) error {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"push", remote, refspec, fmt.Sprintf("--force-with-lease=%s:%s", branchRef, expectedSHA)}
	r, wt, err := h.locate(args...)
	if err != nil {
		return err
	}
	rr, err := h.remoteRepo(r, remote, args...)
	if err != nil {
		return err
	}
	src, dst, _ := strings.Cut(refspec, ":")
	id, ok := h.resolve(r, wt, src)
	if !ok {
		return gitErr(1, "error: src refspec "+src+" does not match any\nerror: failed to push some refs to '"+rr.path+"'", args...)
	}
	if rr.refs[branchRef] != expectedSHA {
		short := strings.TrimPrefix(dst, "refs/heads/")
		return gitErr(1, fmt.Sprintf("To %s\n ! [rejected]        %s -> %s (stale info)\nerror: failed to push some refs to '%s'", rr.path, src, short, rr.path), args...)
	}
	h.f.copyObjects(rr, id)
	rr.refs[dst] = id
	return nil
}

// VerifyPushedCommit is *git.Git's check, over PushRemoteBranchTip.
func (h *handle) VerifyPushedCommit(remote, branch, commit string) error {
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return fmt.Errorf("verified_push_failed: empty commit for %s/%s", remote, branch)
	}
	tip, err := h.PushRemoteBranchTip(remote, branch)
	if err != nil {
		return fmt.Errorf("verified_push_failed: unable to read %s/%s: %w", remote, branch, err)
	}
	if tip == "" {
		return fmt.Errorf("verified_push_failed: branch %s/%s missing after push (expected %s)", remote, branch, short(commit))
	}
	if tip != commit {
		return fmt.Errorf("verified_push_failed: commit %s not on %s/%s (remote tip %s)", short(commit), remote, branch, short(tip))
	}
	return nil
}

// VerifyPushedCommitReachableFromPushTarget is *git.Git's relaxed check over
// the push target branch: the tip, an ancestor of it, or a patch the branch
// preserved under a rewrite.
func (h *handle) VerifyPushedCommitReachableFromPushTarget(remote, branch, commit string) error {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return fmt.Errorf("verified_push_failed: empty commit for %s/%s", remote, branch)
	}
	args := []string{"ls-remote", remote, "refs/heads/" + branch}
	r, wt, err := h.locate(args...)
	if err != nil {
		return fmt.Errorf("verified_push_failed: unable to read %s/%s: %w", remote, branch, err)
	}
	rr, err := h.remoteRepo(r, remote, args...)
	if err != nil {
		return fmt.Errorf("verified_push_failed: unable to read %s/%s: %w", remote, branch, err)
	}
	tip := rr.refs["refs/heads/"+branch]
	if tip == "" {
		return fmt.Errorf("verified_push_failed: branch %s/%s missing after push (expected %s)", remote, branch, short(commit))
	}
	if tip == commit {
		return nil
	}
	// The commit and the branch tip were pushed to the same remote, so the
	// tip's history is what the fetched branch would carry.
	if h.f.isAncestor(commit, tip) {
		return nil
	}
	if status, err := h.refAgainstRef(r, wt, commit, tip); err == nil && status.Preserved {
		return nil
	}
	return fmt.Errorf("verified_push_failed: commit %s not on %s/%s (remote tip %s)", short(commit), remote, branch, short(tip))
}

// FindCommitMatching is *git.Git's log --grep -F -1: the newest commit
// reachable from ref whose message contains pattern.
func (h *handle) FindCommitMatching(ref, pattern string) (string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"log", ref, "--grep=" + pattern, "-F", "-1", "--format=%H"}
	r, wt, err := h.locate(args...)
	if err != nil {
		return "", err
	}
	id, ok := h.resolve(r, wt, ref)
	if !ok {
		return "", unknownRevision(ref, args...)
	}
	var best *commit
	for _, c := range h.f.ancestors(id) {
		o := h.f.objects[c]
		if o == nil || !strings.Contains(o.message, pattern) {
			continue
		}
		if best == nil || o.seq > best.seq {
			best = o
		}
	}
	if best == nil {
		return "", nil
	}
	return best.id, nil
}

// FindCommitMatchingSubject is *git.Git's log --grep -F filtered to the
// commits whose subject line begins with prefix: the newest commit reachable
// from ref carrying prefix at the start of its subject, never one whose
// message merely quotes it.
func (h *handle) FindCommitMatchingSubject(ref, prefix string) (string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"log", ref, "--grep=" + prefix, "-F", "--format=%H%x00%s"}
	r, wt, err := h.locate(args...)
	if err != nil {
		return "", err
	}
	id, ok := h.resolve(r, wt, ref)
	if !ok {
		return "", unknownRevision(ref, args...)
	}
	var best *commit
	for _, c := range h.f.ancestors(id) {
		o := h.f.objects[c]
		if o == nil || !strings.HasPrefix(firstLine(o.message), prefix) {
			continue
		}
		if best == nil || o.seq > best.seq {
			best = o
		}
	}
	if best == nil {
		return "", nil
	}
	return best.id, nil
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

func (h *handle) WorktreeAddDetached(path, ref string) error {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"worktree", "add", "--detach", path, ref}
	r, wt, err := h.locate(args...)
	if err != nil {
		return err
	}
	id, ok := h.resolve(r, wt, ref)
	if !ok {
		return gitErr(128, "fatal: invalid reference: "+ref, args...)
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(h.dir, abs)
	}
	abs = clean(abs)
	if entries, err := os.ReadDir(abs); err == nil && len(entries) > 0 {
		return gitErr(128, fmt.Sprintf("fatal: '%s' already exists", path), args...)
	}
	if err := materialize(abs, h.f.treeOf(id)); err != nil {
		return gitErr(128, "fatal: could not create work tree dir '"+path+"': "+err.Error(), args...)
	}
	r.worktrees[abs] = &worktree{path: abs, head: id}
	if err := layoutWorktree(r, abs); err != nil {
		return gitErr(128, "fatal: "+err.Error(), args...)
	}
	return nil
}

func (h *handle) WorktreeRemove(path string, _ bool) error {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"worktree", "remove", path}
	r, _, err := h.locate(args...)
	if err != nil {
		return err
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(h.dir, abs)
	}
	abs = clean(abs)
	if r.worktrees[abs] == nil {
		return gitErr(128, fmt.Sprintf("fatal: '%s' is not a working tree", path), args...)
	}
	delete(r.worktrees, abs)
	_ = os.RemoveAll(worktreeGitDir(r, abs))
	if err := os.RemoveAll(abs); err != nil {
		return gitErr(128, "fatal: failed to delete '"+path+"': "+err.Error(), args...)
	}
	return nil
}

// WorktreePrune forgets worktrees whose directory is gone.
func (h *handle) WorktreePrune() error {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	r, _, err := h.locate("worktree", "prune")
	if err != nil {
		return err
	}
	for p := range r.worktrees {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			delete(r.worktrees, p)
		}
	}
	return nil
}

func (h *handle) MergeNoFF(branch, message string) error {
	return h.merge(branch, message, false)
}

func (h *handle) MergeSquash(branch, message string) error {
	return h.merge(branch, message, true)
}

// merge is merge --no-ff -m message branch, or merge --squash branch
// followed by commit -m message.
func (h *handle) merge(branch, message string, squash bool) error {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"merge", "--no-ff", "-m", message, branch}
	if squash {
		args = []string{"merge", "--squash", branch}
	}
	r, wt, err := h.workTree(args...)
	if err != nil {
		return err
	}
	if wt.merge != nil {
		return gitErr(128, "error: Merging is not possible because you have unmerged files.\nhint: Fix them up in the work tree, and then use 'git add/rm <file>'\nhint: as appropriate to mark resolution and make a commit.\nfatal: Exiting because of an unresolved conflict.", args...)
	}
	theirs, ok := h.resolve(r, wt, branch)
	if !ok {
		return gitErr(1, "merge: "+branch+" - not something we can merge", args...)
	}
	ours := headCommit(r, wt)
	if h.f.isAncestor(theirs, ours) {
		if squash {
			return gitErr(1, "nothing to commit, working tree clean", "commit", "-m", message)
		}
		return nil // Already up to date.
	}
	base := h.f.mergeBase(ours, theirs)
	if base == "" {
		return gitErr(128, "fatal: refusing to merge unrelated histories", args...)
	}
	result, conflicts := merge3(h.f.treeOf(base), h.f.treeOf(ours), h.f.treeOf(theirs))
	if len(conflicts) > 0 {
		wt.merge = &mergeState{squash: squash, conflicts: conflicts}
		for _, p := range conflicts {
			result[p] = "<<<<<<< HEAD\n" + h.f.treeOf(ours)[p] + "=======\n" + h.f.treeOf(theirs)[p] + ">>>>>>> " + branch + "\n"
		}
		_ = materialize(wt.path, result)
		var out strings.Builder
		for _, p := range conflicts {
			fmt.Fprintf(&out, "CONFLICT (content): Merge conflict in %s\n", p)
		}
		out.WriteString("Automatic merge failed; fix conflicts and then commit the result.")
		return &git.GitError{Command: "merge", Args: args, Stdout: out.String(), Err: exitError(1)}
	}
	parents := []string{ours, theirs}
	if squash {
		if sameTree(result, h.f.treeOf(ours)) {
			return gitErr(1, "nothing to commit, working tree clean", "commit", "-m", message)
		}
		parents = []string{ours}
	}
	id := h.f.newCommit(parents, result, message)
	r.has[id] = true
	setHead(r, wt, id)
	if err := materialize(wt.path, result); err != nil {
		return gitErr(128, "fatal: "+err.Error(), args...)
	}
	return nil
}

func (h *handle) GetConflictingFiles() ([]string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	_, wt, err := h.workTree("diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return nil, err
	}
	if wt.merge == nil {
		return nil, nil
	}
	return append([]string(nil), wt.merge.conflicts...), nil
}

func (h *handle) AbortMerge() error {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"merge", "--abort"}
	r, wt, err := h.workTree(args...)
	if err != nil {
		return err
	}
	if wt.merge == nil || wt.merge.squash {
		return gitErr(128, "fatal: There is no merge to abort (MERGE_HEAD missing).", args...)
	}
	wt.merge = nil
	if err := materialize(wt.path, h.f.treeOf(headCommit(r, wt))); err != nil {
		return gitErr(128, "fatal: "+err.Error(), args...)
	}
	return nil
}
