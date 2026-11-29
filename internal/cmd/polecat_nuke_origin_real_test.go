//go:build integration

package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// originGit runs git in dir with the child's environment fixed: no global or
// system config, and a commit identity passed on the command line, so the test
// does not depend on the host's git setup.
func originGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-c", "user.name=nux", "-c", "user.email=nux@gastown.local", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// realOriginRig is the origin, seed and rig the seat-tip reads share: a bare
// origin, a seed clone to push seat work through, and the rig directory whose
// .repo.git is cloned from origin.
type realOriginRig struct {
	root   string // the temp root holding all three
	origin string // the bare repository the rig's clone reads
	seed   string // the clone a test commits and pushes seat work from
	rig    string // the rig directory, whose .repo.git clone fills
}

// newRealOriginRig creates the bare origin, the seed clone and the rig
// directory. A test pushes its scenario to origin, then calls clone so the
// rig's .repo.git can read it.
func newRealOriginRig(t *testing.T) *realOriginRig {
	t.Helper()
	root := t.TempDir()
	o := &realOriginRig{
		root:   root,
		origin: filepath.Join(root, "origin.git"),
		seed:   filepath.Join(root, "seed"),
		rig:    filepath.Join(root, "gastown"),
	}
	if err := os.MkdirAll(o.rig, 0o755); err != nil {
		t.Fatalf("creating the rig: %v", err)
	}
	originGit(t, root, "init", "-q", "--bare", o.origin)
	originGit(t, root, "init", "-q", o.seed)
	return o
}

// clone makes the rig's .repo.git a bare clone of origin and returns its path,
// which a test that breaks origin's URL afterwards edits.
func (o *realOriginRig) clone(t *testing.T) string {
	t.Helper()
	gitDir := filepath.Join(o.rig, ".repo.git")
	originGit(t, o.root, "clone", "-q", "--bare", o.origin, gitDir)
	return gitDir
}

// A rig's bare repository is cloned from a real origin, so the remote that
// answers the read is the one clone configured. When origin holds the seat's
// branch at its tip, the read answers that tip.
func TestIntegrationNukeSeatOriginTipRealOriginHoldingTheTipAnswersTheTip(t *testing.T) {
	t.Parallel()
	o := newRealOriginRig(t)
	originGit(t, o.seed, "commit", "-q", "--allow-empty", "-m", "seat work")
	tip := originGit(t, o.seed, "rev-parse", "HEAD")
	originGit(t, o.seed, "push", "-q", o.origin, "HEAD:refs/heads/"+preserveBranch)
	o.clone(t)

	got, err := rigOriginTip(o.rig)(preserveBranch)
	if err != nil {
		t.Fatalf("rigOriginTip: %v", err)
	}
	if got != tip {
		t.Fatalf("tip = %q, want origin's %q", got, tip)
	}
}

// Origin holding only an older commit, on refs other than the seat's branch,
// does not answer the seat's tip: the read asks for the seat's branch by name.
func TestIntegrationNukeSeatOriginTipRealOriginHoldingOnlyAnOlderCommitDoesNotAnswerTheSeatTip(t *testing.T) {
	t.Parallel()
	o := newRealOriginRig(t)
	originGit(t, o.seed, "commit", "-q", "--allow-empty", "-m", "older work")
	older := originGit(t, o.seed, "rev-parse", "HEAD")
	originGit(t, o.seed, "push", "-q", o.origin, "HEAD:refs/heads/main")
	originGit(t, o.seed, "commit", "-q", "--allow-empty", "-m", "seat work")
	originGit(t, o.seed, "push", "-q", o.origin, "HEAD:refs/heads/polecat/other")
	o.clone(t)

	got, err := rigOriginTip(o.rig)(preserveBranch)
	if err != nil {
		t.Fatalf("rigOriginTip: %v", err)
	}
	if got != "" {
		t.Fatalf("tip = %q, want none: origin holds only %q, on other refs", got, older)
	}
}

// An origin that cannot be reached is an error, never an empty tip: an empty
// tip reads as origin lacking the seat's branch, which would let the nuke go on.
func TestIntegrationNukeSeatOriginTipRealUnreachableOriginIsAnErrorNotOnOrigin(t *testing.T) {
	t.Parallel()
	o := newRealOriginRig(t)
	originGit(t, o.seed, "commit", "-q", "--allow-empty", "-m", "seat work")
	originGit(t, o.seed, "push", "-q", o.origin, "HEAD:refs/heads/"+preserveBranch)
	gitDir := o.clone(t)
	originGit(t, gitDir, "remote", "set-url", "origin", filepath.Join(o.root, "missing.git"))

	got, err := rigOriginTip(o.rig)(preserveBranch)
	if err == nil {
		t.Fatalf("tip = %q with no error, want an error: origin does not exist", got)
	}
	if got != "" {
		t.Fatalf("tip = %q with an error, want none", got)
	}
}
