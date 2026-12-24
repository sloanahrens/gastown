//go:build integration

package git

import "testing"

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
