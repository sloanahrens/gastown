//go:build integration

package makegate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runPrePushPass runs a push expected to pass. A temp dir holding /polecats/
// reads as a polecat worktree from cwd, so it fails with its own message
// instead of reporting a hook verdict.
func runPrePushPass(r *prepushRepo, localRef, localSHA, remoteRef, remoteSHA string, extra ...string) (string, error) {
	if strings.Contains(filepath.ToSlash(r.local), "/polecats/") {
		return "", fmt.Errorf("temp dir %s holds /polecats/; pass cases need a temp dir without it", r.local)
	}
	return r.run(localRef, localSHA, remoteRef, remoteSHA, extra...)
}

// TestIntegrationPrePushIdentity ports cases 15-23 of .githooks/pre-push_test.sh:
// a polecat default-branch push is refused by role or cwd, its own branch and
// a corroborated refinery merge pass, and crew still pushes the default branch.
func TestIntegrationPrePushIdentity(t *testing.T) {
	t.Parallel()
	hook := filepath.Join(repoRoot(t), ".githooks", "pre-push")
	if script, err := os.ReadFile(hook); err != nil || len(script) == 0 {
		t.Fatalf("read %s: %v (empty=%t)", hook, err, len(script) == 0)
	}
	cases := []struct {
		name        string
		rel         string // clone path under t.TempDir(); empty is local
		branch      string // pushed branch; empty is the default branch
		detach      bool   // leave HEAD detached
		localRefSHA bool   // pass the local sha as local_ref (case 18)
		extra       []string
		refuse      string // substring the refusal must hold; empty allows the push
	}{
		{"case 15: GT_ROLE=polecat default push", "", "", false, false, []string{"GT_ROLE=polecat"}, "polecats never push to"},
		{"case 16: compound GT_ROLE polecat default push", "", "", false, false, []string{"GT_ROLE=gastown/polecats/flint"}, "polecats never push to"},
		{"case 17: detached HEAD HEAD:default", "", "", true, false, []string{"GT_ROLE=gastown/polecats/flint"}, "polecats never push to"},
		{"case 18: detached HEAD <sha>:default", "", "", true, true, []string{"GT_ROLE=polecat"}, "polecats never push to"},
		{"case 19: polecat branch push", "", "polecat/flint/gt-ibt8", false, false, []string{"GT_ROLE=gastown/polecats/flint"}, ""},
		{"case 20: refinery merge", "", "", false, false, []string{"GT_ROLE=gastown/refinery", "GT_REFINERY_MERGE=1"}, ""},
		{"case 21: GT_DONE_DIRECT_MERGE=1 from polecat", "", "", false, false, []string{"GT_ROLE=gastown/polecats/flint", "GT_DONE_DIRECT_MERGE=1"}, "polecats never push to"},
		{"case 22: polecat detected from cwd", "town/gastown/polecats/onyx/gastown", "", false, false, nil, "polecats never push to"},
		{"case 23: crew default push", "", "", false, false, []string{"GT_ROLE=gastown/crew/operator"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rel := tc.rel
			if rel == "" {
				rel = "local"
			}
			r := newPrePushRepo(t, hook, rel, tc.extra...)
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
			ref := "refs/heads/" + branch
			localRef, remoteSHA := ref, prepushZeroSHA
			if tc.branch == "" {
				remoteSHA = r.base
			}
			if tc.detach {
				localRef = "HEAD"
			}
			if tc.localRefSHA {
				localRef = localSHA
			}
			var out string
			var err error
			if tc.refuse != "" {
				out, err = r.run(localRef, localSHA, ref, remoteSHA)
				if err == nil || !strings.Contains(out, tc.refuse) {
					t.Fatalf("want refusal holding %q, err=%v:\n%s", tc.refuse, err, out)
				}
				return
			}
			out, err = runPrePushPass(r, localRef, localSHA, ref, remoteSHA)
			if err != nil {
				t.Fatalf("hook refused %s: %v\n%s", ref, err, out)
			}
		})
	}
	t.Run("pass case under polecats temp dir fails with its own message", func(t *testing.T) {
		t.Parallel()
		r := newPrePushRepo(t, hook, "town/gastown/polecats/onyx/gastown")
		ref := "refs/heads/" + r.branch
		_, err := runPrePushPass(r, ref, r.base, ref, r.base)
		if err == nil || !strings.Contains(err.Error(), "holds /polecats/") {
			t.Fatalf("want temp-dir refusal naming /polecats/, err=%v", err)
		}
	})
}
