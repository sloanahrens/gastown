//go:build integration

package makegate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestIntegrationPrePushLiveBranch ports cases 34-40 of .githooks/pre-push_test.sh:
// real pushes through the live helper; each pass checks the ref in the bare repo.
func TestIntegrationPrePushLiveBranch(t *testing.T) {
	t.Parallel()
	hook := filepath.Join(repoRoot(t), ".githooks", "pre-push")
	if script, err := os.ReadFile(hook); err != nil || len(script) == 0 {
		t.Fatalf("read %s: %v (empty=%t)", hook, err, len(script) == 0)
	}
	cases := []struct {
		name    string
		rel     string // clone path under t.TempDir()
		branch  string // checked out and committed on; empty stays default
		detach  bool
		extra   []string
		refspec string // {default} is the default branch, {sha} the pushed commit
		args    []string
		refuse  string // substring the refusal must hold; empty allows the push
	}{
		{"case 34: polecat GT_REFINERY_MERGE detached", "town/gastown/polecats/flint/gastown", "", true, []string{"GT_REFINERY_MERGE=1"}, "HEAD:{default}", nil, "polecats never push to"},
		{"case 35: revert branch", "local", "", false, nil, "HEAD:refs/heads/revert/gt-4k3fj.8.6-69e3bc54", nil, ""},
		{"case 36: crew branch under lease", "local", "crew/operator/gt-5tuoe", false, nil, "refs/heads/crew/operator/gt-5tuoe:refs/heads/crew/operator/gt-5tuoe", []string{"--force-with-lease=refs/heads/crew/operator/gt-5tuoe:"}, ""},
		{"case 37: unrelated branch", "local", "docs/gt-ecqx0-self-probe", false, nil, "HEAD:refs/heads/docs/gt-ecqx0-self-probe", nil, "Invalid branch for Gas Town agents"},
		{"case 38: land candidate", "local", "", false, nil, "{sha}:refs/heads/land/gt-p34tr", []string{"--force"}, ""},
		{"case 39: feature/x", "local", "feature/x", false, nil, "HEAD:refs/heads/feature/x", nil, "Invalid branch for Gas Town agents"},
		{"case 40: land candidate from polecat dir", "town/gastown/polecats/mica/gastown", "", false, nil, "{sha}:refs/heads/land/gt-fn9e6.43", []string{"--force"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPrePushRepo(t, hook, tc.rel, tc.extra...)
			if tc.branch != "" {
				r.git("checkout", "-b", tc.branch)
			}
			r.git("commit", "--allow-empty", "-m", "change")
			if tc.detach {
				r.git("checkout", "--detach", "HEAD")
			}
			localSHA := r.git("rev-parse", "HEAD")
			refspec := strings.NewReplacer("{default}", r.branch, "{sha}", localSHA).Replace(tc.refspec)
			out, err := runPrePushLive(r, refspec, tc.args...)
			if tc.refuse != "" {
				if err == nil || !strings.Contains(out, tc.refuse) {
					t.Fatalf("want refusal holding %q, err=%v:\n%s", tc.refuse, err, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("live push %s refused: %v\n%s", refspec, err, out)
			}
			target := refspec[strings.Index(refspec, ":")+1:]
			remote := r.git("remote", "get-url", "origin")
			if got, err := prepushGit(r.local, r.env, "--git-dir="+remote, "rev-parse", "--verify", target); err != nil || got != localSHA {
				t.Fatalf("%s in %s is %q, want pushed sha %s (err=%v)", target, remote, got, localSHA, err)
			}
		})
	}
}
