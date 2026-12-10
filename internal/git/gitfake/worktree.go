package gitfake

import (
	"time"

	"github.com/steveyegge/gastown/internal/git"
)

// WorkTree is the part of *git.Git the fake answers for internal/daemon
// beyond Repo: commit times, the staging model (index.go), and the tree and
// blob reads git.DetectRevertedMerges makes. Open's result implements it; a
// consumer asserts it from Repo. RunWorkTreeContract pins it to real git.
type WorkTree interface {
	CommitTime(rev string) (time.Time, error)
	CommitSubject(rev string) (string, error)

	Status() (*git.GitStatus, error)
	Add(pathspecs ...string) error
	ResetFiles(pathspecs ...string) error
	ReadTreeHead() error
	StagedChanges() ([]git.StagedChange, error)
	RuntimeArtifactPathspecs(paths []string) []string
	WriteTree() (string, error)
	Commit(message string) error
	CurrentBranch() (string, error)
	GetUpstreamURL() (string, error)
	CleanDefaultBranchBaseRef(remote, defaultBranch string) string

	// Pushing and preservation (push.go).
	Push(remote, refspec string, force bool) error
	PushWithTimeout(remote, refspec string, force bool, timeout time.Duration) error
	StashCount() (int, error)
	CheckUncommittedWorkLocalFailClosed() (*git.UncommittedWorkStatus, error)

	// The backup repository (backup.go).
	InitRepo(branch string) error
	ConfigSet(key, value string) error
	ConfigGet(key string) (string, error)
	CommitWithAuthor(message, author string) error
	// ResetSoft replaces a branch's tip without touching the index or the
	// working tree, and TreeFileSizes weighs a tree's files, for the JSONL
	// backup's oversize-push recovery (gt-q30zx).
	ResetSoft(ref string) error
	TreeFileSizes(rev string) (map[string]int64, error)
	// CountObjects reads count-objects -v, for a caller to judge loose and packed sizes.
	CountObjects() (string, error)
	PackSize() (string, error)
	RepackWithTimeout(args []string, timeout time.Duration) error
	LogAll(max int) ([]git.LogEntry, error)

	git.RevertReader
}

var (
	_ WorkTree = (*git.Git)(nil)
	_ WorkTree = (*handle)(nil)
)

// commitEpoch is the committer time of the fake's commit number zero; commit
// n is n seconds later, the dates the integration tier's fixtures give the
// commits they make.
const commitEpoch = 1_700_000_000

// CommitTime returns rev's committer time.
func (h *handle) CommitTime(rev string) (time.Time, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"show", "-s", "--format=%cI", rev}
	r, wt, err := h.locate(args...)
	if err != nil {
		return time.Time{}, err
	}
	id, ok := h.resolve(r, wt, rev)
	if !ok || h.f.objects[id] == nil {
		return time.Time{}, gitErr(128, "fatal: ambiguous argument '"+rev+"': unknown revision or path not in the working tree.", args...)
	}
	return commitTime(h.f.objects[id]), nil
}

// The daemonGit implementer grep, `git grep -n -E
// 'daemonGit|IsAncestor\(ancestor' -- 'internal/**/*_test.go'`, finds no fake
// that lists CommitSubject by hand: every daemonGit fake embeds the interface,
// and the IsAncestor methods elsewhere belong to other interfaces.

// CommitSubject returns the first line of rev's message. A revision the model
// does not hold, or a directory that is no repository, is an error with no
// subject.
func (h *handle) CommitSubject(rev string) (string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	args := []string{"log", "-1", "--format=%s", "--end-of-options", rev}
	r, wt, err := h.locate(args...)
	if err != nil {
		return "", err
	}
	id, ok := h.resolve(r, wt, rev)
	if !ok || h.f.objects[id] == nil {
		return "", gitErr(128, "fatal: ambiguous argument '"+rev+"': unknown revision or path not in the working tree.", args...)
	}
	return firstLine(h.f.objects[id].message), nil
}
