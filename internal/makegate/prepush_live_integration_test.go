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

// runPrePushLive installs the hook at .git/hooks/pre-push (0755) and runs
// `git push origin <refspec>` plus pushArgs under prepushEnv, the fixture's
// extraEnv and GIT_TERMINAL_PROMPT=0, never os.Environ(); a non-temp origin is refused.
func runPrePushLive(r *prepushRepo, refspec string, pushArgs ...string) (string, error) {
	origin := filepath.Clean(r.git("remote", "get-url", "origin"))
	base := filepath.Dir(r.t.TempDir())
	if !strings.HasPrefix(origin, base+string(filepath.Separator)) {
		return "", fmt.Errorf("origin %q lies outside the test temp dir %q; refusing live push", origin, base)
	}
	script, err := os.ReadFile(r.hook)
	if err != nil {
		r.t.Fatalf("read %s: %v", r.hook, err)
	}
	dest := filepath.Join(r.local, ".git", "hooks", "pre-push")
	if err := os.WriteFile(dest, script, 0o755); err != nil {
		r.t.Fatalf("write %s: %v", dest, err)
	}
	if err := os.Chmod(dest, 0o755); err != nil {
		r.t.Fatalf("chmod %s: %v", dest, err)
	}
	cmd := exec.Command("git", append([]string{"push", "origin", refspec}, pushArgs...)...)
	cmd.Dir = r.local
	cmd.Env = append(append([]string{}, r.env...), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// runPrePushLivePass runs a push expected to pass, refusing a temp dir holding /polecats/.
func runPrePushLivePass(r *prepushRepo, refspec string, pushArgs ...string) (string, error) {
	if strings.Contains(filepath.ToSlash(r.local), "/polecats/") {
		return "", fmt.Errorf("temp dir %s holds /polecats/; pass cases need a temp dir without it", r.local)
	}
	return runPrePushLive(r, refspec, pushArgs...)
}

// TestIntegrationPrePushLive ports cases 24-27 of .githooks/pre-push_test.sh:
// real pushes; polecat default pushes are refused, the other two land at the sha.
func TestIntegrationPrePushLive(t *testing.T) {
	t.Parallel()
	hook := filepath.Join(repoRoot(t), ".githooks", "pre-push")
	if script, err := os.ReadFile(hook); err != nil || len(script) == 0 {
		t.Fatalf("read %s: %v (empty=%t)", hook, err, len(script) == 0)
	}
	cases := []struct {
		name    string
		rel     string // clone path under t.TempDir(); empty is local
		branch  string // checked out and committed on; empty stays default
		detach  bool
		extra   []string
		refspec string // {default} is the default branch, {sha} the pushed commit
		refuse  string // substring the refusal must hold; empty allows the push
	}{
		{"case 24: live HEAD:default from polecat worktree", "town/gastown/polecats/flint/gastown", "", true, nil, "HEAD:{default}", "polecats never push to"},
		{"case 25: live <sha>:default with GT_ROLE=polecat", "local", "", true, []string{"GT_ROLE=polecat"}, "{sha}:{default}", "polecats never push to"},
		{"case 26: live polecat branch push", "local", "polecat/flint/gt-ibt8", false, []string{"GT_ROLE=gastown/polecats/flint"}, "polecat/flint/gt-ibt8", ""},
		{"case 27: live crew default push", "local", "", false, []string{"GT_ROLE=gastown/crew/operator"}, "HEAD:{default}", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPrePushRepo(t, hook, tc.rel, tc.extra...)
			branch := r.branch
			if tc.branch != "" {
				r.git("checkout", "-b", tc.branch)
				branch = tc.branch
			}
			r.git("commit", "--allow-empty", "-m", "change")
			if tc.detach {
				r.git("checkout", "--detach", "HEAD")
			}
			localSHA := r.git("rev-parse", "HEAD")
			refspec := strings.NewReplacer("{default}", r.branch, "{sha}", localSHA).Replace(tc.refspec)
			if tc.refuse != "" {
				out, err := runPrePushLive(r, refspec)
				if err == nil || !strings.Contains(out, tc.refuse) {
					t.Fatalf("want refusal holding %q, err=%v:\n%s", tc.refuse, err, out)
				}
				return
			}
			out, err := runPrePushLivePass(r, refspec)
			if err != nil {
				t.Fatalf("live push %s refused: %v\n%s", refspec, err, out)
			}
			target := "refs/heads/" + branch
			remote := r.git("remote", "get-url", "origin")
			if got, err := prepushGit(r.local, r.env, "--git-dir="+remote, "rev-parse", "--verify", target); err != nil || got != localSHA {
				t.Fatalf("%s in %s is %q, want pushed sha %s (err=%v)", target, remote, got, localSHA, err)
			}
		})
	}
	t.Run("live pass under polecats temp dir fails", func(t *testing.T) {
		t.Parallel()
		r := newPrePushRepo(t, hook, "town/gastown/polecats/onyx/gastown")
		if _, err := runPrePushLivePass(r, "HEAD:"+r.branch); err == nil || !strings.Contains(err.Error(), "holds /polecats/") {
			t.Fatalf("want temp-dir refusal naming /polecats/, err=%v", err)
		}
	})
	t.Run("origin outside the test temp dir is refused", func(t *testing.T) {
		t.Parallel()
		r := newPrePushRepo(t, hook, "local")
		base := filepath.Dir(r.t.TempDir())
		r.git("remote", "set-url", "origin", filepath.Join(filepath.Dir(base), "remote.git"))
		if _, err := runPrePushLive(r, "HEAD:"+r.branch); err == nil || !strings.Contains(err.Error(), "outside the test temp dir") {
			t.Fatalf("want origin refusal naming the temp dir, err=%v", err)
		}
	})
}
