//go:build integration

package makegate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// prepushZeroSHA is the all-zero sha git sends for a create or a delete.
const prepushZeroSHA = "0000000000000000000000000000000000000000"

// prepushRepo is the shared pre-push fixture: a bare remote and a clone at rel
// under t.TempDir(), with an initial commit pushed and origin/HEAD set.
type prepushRepo struct {
	t      *testing.T
	hook   string
	local  string
	branch string
	base   string
	env    []string
}

func newPrePushRepo(t *testing.T, hook, rel string, extraEnv ...string) *prepushRepo {
	t.Helper()
	root := t.TempDir()
	env := append(prepushEnv(t.TempDir()), extraEnv...)
	r := &prepushRepo{t: t, hook: hook, local: filepath.Join(root, rel), env: env}
	remote := filepath.Join(root, "remote.git")
	setup := func(dir string, args ...string) string {
		out, err := prepushGit(dir, env, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if err := os.MkdirAll(filepath.Dir(r.local), 0o755); err != nil {
		t.Fatal(err)
	}
	setup(root, "init", "--bare", remote)
	setup(root, "clone", remote, r.local)
	r.git("config", "user.email", "test@example.com")
	r.git("config", "user.name", "Test")
	r.git("commit", "--allow-empty", "-m", "initial")
	r.branch = r.git("branch", "--show-current")
	r.git("push", "origin", r.branch)
	r.git("remote", "set-head", "origin", r.branch)
	r.base = r.git("rev-parse", "HEAD")
	return r
}

// git runs git in the clone; a failure carries the command and its output.
func (r *prepushRepo) git(args ...string) string {
	r.t.Helper()
	out, err := prepushGit(r.local, r.env, args...)
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

// run runs the hook from the clone with one ref-update line on stdin and extra env entries.
func (r *prepushRepo) run(localRef, localSHA, remoteRef, remoteSHA string, extra ...string) (string, error) {
	r.t.Helper()
	cmd := exec.Command("bash", r.hook, "origin")
	cmd.Dir = r.local
	cmd.Env = append(append([]string{}, r.env...), extra...)
	cmd.Stdin = strings.NewReader(localRef + " " + localSHA + " " + remoteRef + " " + remoteSHA + "\n")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestIntegrationPrePushOffBranchTagNotes ports cases 9 and 11-14 of
// .githooks/pre-push_test.sh: tags and notes pass, off-branch is refused without an override.
func TestIntegrationPrePushOffBranchTagNotes(t *testing.T) {
	t.Parallel()
	hook := filepath.Join(repoRoot(t), ".githooks", "pre-push")
	if script, err := os.ReadFile(hook); err != nil || len(script) == 0 {
		t.Fatalf("read %s: %v (empty=%t)", hook, err, len(script) == 0)
	}
	cases := []struct {
		name       string
		session    string // checked out and committed on before the push; empty stays on the default branch
		extra      []string
		ref        string // local and remote ref; empty is refs/heads/<default>
		localZero  bool
		remoteBase bool
		refuse     string
	}{
		{"case 9: tag push", "", nil, "refs/tags/v1.0.0", false, false, ""},
		{"case 11: off-branch push", "session/x", nil, "", false, true, "while HEAD is on"},
		{"case 12: off-branch push override", "session/y", []string{"GT_ALLOW_OFFBRANCH_PUSH=1"}, "", false, true, ""},
		{"case 13: off-branch deletion", "session/z", nil, "", true, true, ""},
		{"case 14: notes ref push", "", nil, "refs/notes/om", false, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPrePushRepo(t, hook, "local", tc.extra...)
			if tc.session != "" {
				r.git("checkout", "-b", tc.session)
				r.git("commit", "--allow-empty", "-m", "session work")
			}
			ref, localSHA, remoteSHA := tc.ref, r.base, prepushZeroSHA
			if ref == "" {
				ref = "refs/heads/" + r.branch
			}
			if tc.localZero {
				localSHA = prepushZeroSHA
			}
			if tc.remoteBase {
				remoteSHA = r.base
			}
			out, err := r.run(ref, localSHA, ref, remoteSHA)
			if tc.refuse != "" {
				if err == nil || !strings.Contains(out, tc.refuse) {
					t.Fatalf("want refusal holding %q, err=%v:\n%s", tc.refuse, err, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("hook refused %s: %v\n%s", ref, err, out)
			}
		})
	}
}
