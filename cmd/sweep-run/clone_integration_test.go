//go:build integration

package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestIntegrationGitCloneChecksOutTheSHA is the only test that runs real git:
// the unit tier starts no subprocess, so it drives cloneWith through a fake
// runner, and this test pins the real command against a local repository with
// no network (gt-dibnm). It stays tiny on purpose.
func TestIntegrationGitCloneChecksOutTheSHA(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runGitIn(t, repo, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("first\n"), 0o644); err != nil {
		t.Fatalf("write the fixture: %v", err)
	}
	runGitIn(t, repo, "add", "README.md")
	runGitIn(t, repo, "-c", "user.email=sweep-run@example.invalid", "-c", "user.name=sweep-run",
		"commit", "--quiet", "--no-gpg-sign", "-m", "first")
	want := strings.TrimSpace(runGitIn(t, repo, "rev-parse", "HEAD"))

	work := filepath.Join(t.TempDir(), "work")
	if err := gitClone(repo, want, work); err != nil {
		t.Fatalf("gitClone: %v", err)
	}
	if got := strings.TrimSpace(runGitIn(t, work, "rev-parse", "HEAD")); got != want {
		t.Errorf("checked out %s, want %s", got, want)
	}
	// The checkout is detached, so the sweep tests the commit and not a branch
	// that could move under it.
	if got := strings.TrimSpace(runGitIn(t, work, "rev-parse", "--abbrev-ref", "HEAD")); got != "HEAD" {
		t.Errorf("HEAD is on %q, want a detached checkout", got)
	}

	// A commit the repository does not hold is the error the run records, not a
	// tree the sweep would test at the wrong commit. The fetch is the step that
	// refuses it, before any checkout runs.
	missing := strings.Repeat("0", 40)
	err := gitClone(repo, missing, filepath.Join(t.TempDir(), "missing"))
	if err == nil {
		t.Fatal("gitClone accepted a commit the repository does not hold")
	}
	if !strings.Contains(err.Error(), "git fetch "+missing) {
		t.Errorf("error = %v, want it to name the failed fetch", err)
	}
}

// TestIntegrationGitCloneChecksOutACommitOnlyARemoteTrackingRefHolds clones, with
// the real git, a repository whose only ref to the commit is refs/remotes/origin/main,
// as the rig's bare repository holds its main. cloneWith clones over git's transport,
// which copies only refs/heads/* and tags, so the commit is in no ref the clone
// takes: a checkout of the sha alone fails there, and cloneWith must fetch the sha
// by name to check it out. The baseline clones with cloneArgs, the clone production
// runs, so a clone shape that hides the failure turns the baseline red (gt-2jhtv).
func TestIntegrationGitCloneChecksOutACommitOnlyARemoteTrackingRefHolds(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runGitIn(t, repo, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("tracked\n"), 0o644); err != nil {
		t.Fatalf("write the fixture: %v", err)
	}
	runGitIn(t, repo, "add", "README.md")
	runGitIn(t, repo, "-c", "user.email=sweep-run@example.invalid", "-c", "user.name=sweep-run",
		"commit", "--quiet", "--no-gpg-sign", "-m", "tracked")
	want := strings.TrimSpace(runGitIn(t, repo, "rev-parse", "HEAD"))
	branch := strings.TrimSpace(runGitIn(t, repo, "symbolic-ref", "--short", "HEAD"))
	runGitIn(t, repo, "update-ref", "refs/remotes/origin/main", want)
	runGitIn(t, repo, "update-ref", "-d", "refs/heads/"+branch)

	// The bug on this fixture: the clone alone cannot check the commit out.
	plain := filepath.Join(t.TempDir(), "plain")
	if code, out := runGit("", cloneArgs(repo, plain)...); code != 0 {
		t.Fatalf("plain clone: exit %d: %s", code, out)
	}
	code, out := runGit(plain, "checkout", "--detach", want)
	if code == 0 {
		t.Fatal("checkout of the sha from the clone alone succeeded: the fixture does not reproduce the bug")
	}
	if !strings.Contains(out, "reference is not a tree") {
		t.Fatalf("checkout of the sha from the clone alone failed with %q, want 'reference is not a tree'", out)
	}

	work := filepath.Join(t.TempDir(), "work")
	if err := cloneWith(runGit, repo, want, work); err != nil {
		t.Fatalf("cloneWith of a commit only refs/remotes/origin/main holds: %v", err)
	}
	if got := strings.TrimSpace(runGitIn(t, work, "rev-parse", "HEAD")); got != want {
		t.Errorf("checked out %s, want %s", got, want)
	}
}

// TestIntegrationGitCloneNamesTheSweptCommitAsOriginMain: the clone's origin/main is
// the source repository's refs/heads/main, which can be older than the commit the sweep
// was given. cloneWith must name the swept commit as origin/main in the work tree, and
// leave the clone's local main branch where the clone put it.
func TestIntegrationGitCloneNamesTheSweptCommitAsOriginMain(t *testing.T) {
	t.Parallel()
	repo, work := t.TempDir(), filepath.Join(t.TempDir(), "work")
	runGitIn(t, repo, "init", "--quiet")
	runGitIn(t, repo, "-c", "user.email=sweep-run@example.invalid", "-c", "user.name=sweep-run", "commit", "--quiet", "--no-gpg-sign", "--allow-empty", "-m", "landed")
	runGitIn(t, repo, "branch", "-M", "main")
	mainSHA := strings.TrimSpace(runGitIn(t, repo, "rev-parse", "refs/heads/main"))
	runGitIn(t, repo, "checkout", "--quiet", "-b", "swept")
	runGitIn(t, repo, "-c", "user.email=sweep-run@example.invalid", "-c", "user.name=sweep-run", "commit", "--quiet", "--no-gpg-sign", "--allow-empty", "-m", "swept")
	want := strings.TrimSpace(runGitIn(t, repo, "rev-parse", "HEAD"))
	runGitIn(t, repo, "checkout", "--quiet", "main")
	if mainSHA == want {
		t.Fatalf("refs/heads/main is the swept commit: the fixture does not reproduce the bug")
	}
	if err := gitClone(repo, want, work); err != nil {
		t.Fatalf("gitClone: %v", err)
	}
	if got := strings.TrimSpace(runGitIn(t, work, "rev-parse", "refs/remotes/origin/main")); got != want {
		t.Errorf("origin/main is %s, want the swept commit %s", got, want)
	}
	if got := strings.TrimSpace(runGitIn(t, work, "rev-parse", "refs/heads/main")); got != mainSHA {
		t.Errorf("the clone's local main is %s, want the source's %s", got, mainSHA)
	}
}

// TestIntegrationGitCloneReadsARepositoryWhoseQuotedPathNeedsTheShell clones, with
// the real git, a repository whose path holds a space and a single quote: the
// upload-pack command carrying the safe.directory exception goes through a
// shell, so a path the quoting got wrong would fail here and not in the unit
// tier's fake runner (gt-4t115). It does not reproduce a mount owned by another
// user, which needs a second uid.
func TestIntegrationGitCloneReadsARepositoryWhoseQuotedPathNeedsTheShell(t *testing.T) {
	t.Parallel()
	repo := filepath.Join(t.TempDir(), "it's a repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatalf("make the repository directory: %v", err)
	}
	runGitIn(t, repo, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("quoted\n"), 0o644); err != nil {
		t.Fatalf("write the fixture: %v", err)
	}
	runGitIn(t, repo, "add", "README.md")
	runGitIn(t, repo, "-c", "user.email=sweep-run@example.invalid", "-c", "user.name=sweep-run",
		"commit", "--quiet", "--no-gpg-sign", "-m", "quoted")
	want := strings.TrimSpace(runGitIn(t, repo, "rev-parse", "HEAD"))

	work := filepath.Join(t.TempDir(), "work")
	if err := gitClone(repo, want, work); err != nil {
		t.Fatalf("gitClone of a path with a space and a quote: %v", err)
	}
	if got := strings.TrimSpace(runGitIn(t, work, "rev-parse", "HEAD")); got != want {
		t.Errorf("checked out %s, want %s", got, want)
	}
}

// TestIntegrationRunScriptRunsTheTierScriptInTheWorkTree drives the real exec
// seam with a script fixture: the script runs in the work tree, with the
// environment the run built, its output on the writers it was given, and its
// exit status returned. A script that cannot be started has no status.
func TestIntegrationRunScriptRunsTheTierScriptInTheWorkTree(t *testing.T) {
	t.Parallel()
	// The script's pwd is the physical path: the run's env has no PWD, so bash
	// resolves a symlinked temp root (macOS's /var is one).
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve the work tree: %v", err)
	}
	body := "#!/bin/sh\n" +
		"echo \"tier-sweep: $1 GREEN passed=1 failed=0 skipped=0 (logs $TIER_SWEEP_LOGDIR) in 0s\"\n" +
		"echo \"in $(pwd)\" >&2\n" +
		"exit 3\n"
	if err := os.WriteFile(filepath.Join(work, "tier.sh"), []byte(body), 0o755); err != nil {
		t.Fatalf("write the script fixture: %v", err)
	}
	var stdout, stderr bytes.Buffer
	code := runScript("bash", []string{"tier.sh", "integration"}, work,
		[]string{"TIER_SWEEP_LOGDIR=/out/logs"}, &stdout, &stderr)
	if code != 3 {
		t.Errorf("exit code = %d, want the script's own 3", code)
	}
	for _, want := range []string{"tier-sweep: integration GREEN", "logs /out/logs"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout = %q, want it to hold %q", stdout.String(), want)
		}
	}
	if want := "in " + work; !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr = %q, want it to hold %q: the script runs in the work tree", stderr.String(), want)
	}

	// A program that is not on PATH never starts, so it has no status to return.
	code = runScript("sweep-run-no-such-program", nil, work, nil, io.Discard, io.Discard)
	if code != sweepNoExit {
		t.Errorf("code for a script that cannot start = %d, want %d", code, sweepNoExit)
	}
}

// TestIntegrationRunScriptRunsInASymlinkedWorkTree starts the tier script in a
// work tree reached through a symlink, the shape a symlinked temp root gives
// (macOS's /var is one). The script must run, and its pwd is the physical path
// bash resolves, not the link it was started in.
func TestIntegrationRunScriptRunsInASymlinkedWorkTree(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "work")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("make the symlinked work tree: %v", err)
	}
	physical, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatalf("resolve the symlinked work tree: %v", err)
	}
	if physical == link {
		t.Fatalf("%s resolves to itself: the symlinked shape is not exercised", link)
	}
	body := "#!/bin/sh\necho \"in $(pwd)\"\n"
	if err := os.WriteFile(filepath.Join(target, "tier.sh"), []byte(body), 0o755); err != nil {
		t.Fatalf("write the script fixture: %v", err)
	}
	// The env carries no PWD, as the run's does: a PWD inherited from the host
	// would name the link, and bash would keep it instead of the physical path.
	var stdout bytes.Buffer
	code := runScript("bash", []string{"tier.sh"}, link, []string{"TIER_SWEEP_LOGDIR=/out/logs"}, &stdout, io.Discard)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if got, want := strings.TrimSpace(stdout.String()), "in "+physical; got != want {
		t.Errorf("stdout = %q, want %q: the script reports the physical work tree", got, want)
	}
}

// runGitIn runs one git command in dir and returns its output, failing the test
// if git refuses.
func runGitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}
