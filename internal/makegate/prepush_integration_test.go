//go:build integration

package makegate

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// prepushEnv is the explicit child env for setup git and the hook: no ambient
// GT_ROLE/GT_POLECAT/GT_REFINERY, scratch HOME, and system and global config shut.
func prepushEnv(home string) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_SYSTEM=" + os.DevNull,
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com"}
}

// prepushGit runs git in dir; a failure carries the command and its output.
func prepushGit(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("setup: git %s in %s: %w\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// prepushCase is one case of TestIntegrationPrePushRefs, after .githooks/pre-push_test.sh.
type prepushCase struct {
	branch    string // empty is the default branch
	base      bool   // remote_sha is the initial commit rather than a new branch
	upstream  bool
	refuse    bool
	setupFail bool // the branch name is invalid, so a setup git command fails
}

// runPrePushCase builds a bare remote and clone under t.TempDir(), pushes an
// initial commit on the default branch and runs the hook from the clone on the
// case branch with one ref-update line on stdin; setup failure carries output.
func runPrePushCase(t *testing.T, hook string, env []string, tc prepushCase) (out string, hookErr, setupErr error) {
	work := t.TempDir()
	remote, local := filepath.Join(work, "remote.git"), filepath.Join(work, "local")
	git := func(dir string, args ...string) string {
		if setupErr != nil {
			return ""
		}
		var o string
		o, setupErr = prepushGit(dir, env, args...)
		return o
	}
	git(work, "init", "--bare", remote)
	git(work, "clone", remote, local)
	git(local, "commit", "--allow-empty", "-m", "initial")
	branch := git(local, "branch", "--show-current")
	git(local, "push", "origin", branch)
	git(local, "remote", "set-head", "origin", branch)
	base := git(local, "rev-parse", "HEAD")
	if tc.upstream {
		git(local, "remote", "add", "upstream", remote)
	}
	if tc.branch != "" {
		branch = tc.branch
		git(local, "checkout", "-b", branch)
	}
	git(local, "commit", "--allow-empty", "-m", "change")
	localSHA := git(local, "rev-parse", "HEAD")
	if setupErr != nil {
		return "", nil, setupErr
	}
	remoteSHA := "0000000000000000000000000000000000000000"
	if tc.base {
		remoteSHA = base
	}
	cmd := exec.Command("bash", hook, "origin")
	cmd.Dir, cmd.Env = local, env
	cmd.Stdin = strings.NewReader("refs/heads/" + branch + " " + localSHA + " refs/heads/" + branch + " " + remoteSHA + "\n")
	b, hookErr := cmd.CombinedOutput()
	return string(b), hookErr, nil
}

// TestIntegrationPrePushRefs ports cases 1-5 of .githooks/pre-push_test.sh:
// default/polecat/integration pass, feature/* is refused without upstream; hook read for cache.
func TestIntegrationPrePushRefs(t *testing.T) {
	t.Parallel()
	hook := filepath.Join(repoRoot(t), ".githooks", "pre-push")
	if script, err := os.ReadFile(hook); err != nil || len(script) == 0 {
		t.Fatalf("read %s: %v (empty=%t)", hook, err, len(script) == 0)
	}
	cases := []struct {
		name string
		prepushCase
	}{
		{"case 1: default branch", prepushCase{base: true}},
		{"case 2: polecat branch", prepushCase{branch: "polecat/worker1"}},
		{"case 3: integration branch", prepushCase{branch: "integration/epic-1"}},
		{"case 4: feature branch without upstream", prepushCase{branch: "feature/thing", refuse: true}},
		{"case 5: feature branch with upstream", prepushCase{branch: "feature/thing", upstream: true}},
		// bad..name is refused by git checkout -b on every host, so the setup
		// failure never depends on host identity auto-detection.
		{"setup git failure reports its output", prepushCase{branch: "bad..name", setupFail: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := prepushEnv(t.TempDir())
			out, hookErr, setupErr := runPrePushCase(t, hook, env, tc.prepushCase)
			switch {
			case tc.setupFail:
				if setupErr == nil || !strings.Contains(setupErr.Error(), "not a valid branch name") || hookErr != nil || out != "" {
					t.Fatalf("want setup failure carrying git output and no hook run, hookErr=%v out=%q setupErr=%v", hookErr, out, setupErr)
				}
			case setupErr != nil:
				t.Fatal(setupErr)
			case !tc.refuse:
				if hookErr != nil {
					t.Fatalf("hook refused push to %q: %v\n%s", tc.branch, hookErr, out)
				}
			case hookErr == nil || !strings.Contains(out, "Invalid branch for Gas Town agents"):
				t.Fatalf("want refusal with its message, hookErr=%v:\n%s", hookErr, out)
			}
		})
	}
}
