//go:build integration

package git

import (
	"strings"
	"testing"
)

// TestIntegrationAddedLinesSinceCountsFromTheMergeBase: main commits a 5-line
// file, a branch from it commits 2 new lines, main then deletes 3 lines of the
// file, and back on the branch one untracked 1-line file is present. The branch
// adds 2 tracked lines and 1 untracked line over the merge base, so the count
// is 3; diffed against main's tip it would be 6.
func TestIntegrationAddedLinesSinceCountsFromTheMergeBase(t *testing.T) {
	t.Parallel()
	dir := initTestRepo(t)
	addedWrite(t, dir, "lines.txt", "one\ntwo\nthree\nfour\nfive\n")
	addedGit(t, dir, "add", "lines.txt")
	addedGit(t, dir, "commit", "-q", "-m", "five lines")

	addedGit(t, dir, "checkout", "-q", "-b", "feature")
	addedWrite(t, dir, "lines.txt", "one\ntwo\nthree\nfour\nfive\nsix\nseven\n")
	addedGit(t, dir, "commit", "-q", "-am", "two new lines")

	addedGit(t, dir, "checkout", "-q", fixtureMainBranch)
	addedWrite(t, dir, "lines.txt", "one\ntwo\n")
	addedGit(t, dir, "commit", "-q", "-am", "delete three lines")

	addedGit(t, dir, "checkout", "-q", "feature")
	addedWrite(t, dir, "note.txt", "untracked\n")

	got, err := NewGit(dir).AddedLinesSince(fixtureMainBranch)
	if err != nil {
		t.Fatalf("AddedLinesSince: %v", err)
	}
	if got != 3 {
		t.Errorf("AddedLinesSince = %d, want 3", got)
	}
}

// TestIntegrationCommittedLinesSinceCountsCommitsOnly: the branch commits 2 new
// lines, then leaves an untracked 3-line file and an unstaged 4-line append in
// the worktree. Only the commit counts: 2.
func TestIntegrationCommittedLinesSinceCountsCommitsOnly(t *testing.T) {
	t.Parallel()
	dir := initTestRepo(t)
	addedWrite(t, dir, "lines.txt", "one\ntwo\nthree\nfour\nfive\n")
	addedGit(t, dir, "add", "lines.txt")
	addedGit(t, dir, "commit", "-q", "-m", "five lines")

	addedGit(t, dir, "checkout", "-q", "-b", "feature")
	addedWrite(t, dir, "lines.txt", "one\ntwo\nthree\nfour\nfive\nsix\nseven\n")
	addedGit(t, dir, "commit", "-q", "-am", "two new lines")

	addedWrite(t, dir, "note.txt", "a\nb\nc\n")
	addedWrite(t, dir, "lines.txt", "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\neleven\n")

	got, err := NewGit(dir).CommittedLinesSince(fixtureMainBranch)
	if err != nil {
		t.Fatalf("CommittedLinesSince: %v", err)
	}
	if got != 2 {
		t.Errorf("CommittedLinesSince = %d, want 2", got)
	}
}

// TestIntegrationAddedLinesPureMoveCountsZero: a committed 300-line file and a
// committed file whose name holds a space and a non-ASCII letter each add no
// line when moved with git mv, while a copy adds its whole length.
func TestIntegrationAddedLinesPureMoveCountsZero(t *testing.T) {
	t.Parallel()
	dir := initTestRepo(t)
	body := strings.Repeat("line\n", 300)
	addedWrite(t, dir, "old.txt", body)
	addedWrite(t, dir, "café notes.txt", strings.Repeat("note\n", 300))
	addedGit(t, dir, "add", "-A")
	addedGit(t, dir, "commit", "-q", "-m", "300 lines")
	addedGit(t, dir, "checkout", "-q", "-b", "feature")
	addedGit(t, dir, "mv", "old.txt", "new.txt")
	addedGit(t, dir, "commit", "-q", "-m", "pure move")
	g := NewGit(dir)
	if got, err := g.CommittedLinesSince(fixtureMainBranch); err != nil || got != 0 {
		t.Fatalf("CommittedLinesSince after git mv = %d, %v; want 0, nil", got, err)
	}
	addedGit(t, dir, "mv", "café notes.txt", "café moved.txt")
	addedGit(t, dir, "commit", "-q", "-m", "pure move with a space and a non-ASCII letter")
	if got, err := g.CommittedLinesSince(fixtureMainBranch); err != nil || got != 0 {
		t.Errorf("CommittedLinesSince after moving café notes.txt = %d, %v; want 0, nil", got, err)
	}
	addedWrite(t, dir, "copy.txt", body)
	addedGit(t, dir, "add", "copy.txt")
	addedGit(t, dir, "commit", "-q", "-m", "copy")
	if got, err := g.CommittedLinesSince(fixtureMainBranch); err != nil || got != 300 {
		t.Errorf("CommittedLinesSince after copy = %d, %v; want 300, nil", got, err)
	}
}
