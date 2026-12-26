//go:build integration

package makegate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestIntegrationPrePushIntegrationBranch ports cases 6, 7, 8 and 10 of
// .githooks/pre-push_test.sh: a default-branch push that merges an integration
// branch is refused, merging a local feature branch is allowed.
func TestIntegrationPrePushIntegrationBranch(t *testing.T) {
	t.Parallel()
	hook := filepath.Join(repoRoot(t), ".githooks", "pre-push")
	if script, err := os.ReadFile(hook); err != nil || len(script) == 0 {
		t.Fatalf("read %s: %v (empty=%t)", hook, err, len(script) == 0)
	}
	cases := []struct {
		name   string
		branch string
		pushed bool   // push the branch and fetch before merging
		merge  string // merge flag into the default branch
		extra  []string
		refuse string // substring the refusal must hold; empty allows the push
	}{
		{"case 6: integration merge", "integration/epic-2", true, "--no-ff", nil, "introduces integration branch content"},
		{"case 7: integration merge with GT_INTEGRATION_LAND=1", "integration/epic-3", true, "--no-ff", []string{"GT_INTEGRATION_LAND=1"}, "introduces integration branch content"},
		{"case 8: non-integration merge", "feature/normal", false, "--no-ff", nil, ""},
		{"case 10: fast-forward integration merge", "integration/epic-4", true, "--ff-only", nil, "introduces integration branch content"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPrePushRepo(t, hook, "local")
			r.git("checkout", "-b", tc.branch)
			if err := os.WriteFile(filepath.Join(r.local, "file.txt"), []byte("branch work\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			r.git("add", "file.txt")
			r.git("commit", "-m", "branch work")
			if tc.pushed {
				r.git("push", "origin", tc.branch)
				r.git("fetch", "origin")
			}
			r.git("checkout", r.branch)
			remoteSHA := r.git("rev-parse", "HEAD")
			if tc.merge == "--no-ff" {
				r.git("merge", tc.merge, tc.branch, "-m", "land "+tc.branch)
			} else {
				r.git("merge", tc.merge, tc.branch)
			}
			localSHA := r.git("rev-parse", "HEAD")
			ref := "refs/heads/" + r.branch
			out, err := r.run(ref, localSHA, ref, remoteSHA, tc.extra...)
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
