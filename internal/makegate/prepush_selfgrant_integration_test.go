//go:build integration

package makegate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestIntegrationPrePushSelfGrant ports cases 28-33 of .githooks/pre-push_test.sh:
// GT_REFINERY_MERGE alone or beside a polecat identity is refused, while
// GT_ROLE=<rig>/refinery or GT_REFINERY=1 corroborates it.
func TestIntegrationPrePushSelfGrant(t *testing.T) {
	t.Parallel()
	hook := filepath.Join(repoRoot(t), ".githooks", "pre-push")
	if script, err := os.ReadFile(hook); err != nil || len(script) == 0 {
		t.Fatalf("read %s: %v (empty=%t)", hook, err, len(script) == 0)
	}
	cases := []struct {
		name   string
		rel    string // clone path under t.TempDir()
		extra  []string
		refuse string // substring the refusal must hold; empty allows the push
	}{
		{"case 28: GT_ROLE=polecat self-grants GT_REFINERY_MERGE", "local", []string{"GT_ROLE=polecat", "GT_REFINERY_MERGE=1"}, "polecats never push to"},
		{"case 29: cwd-detected polecat self-grants GT_REFINERY_MERGE", "town/gastown/polecats/onyx/gastown", []string{"GT_REFINERY_MERGE=1"}, "polecats never push to"},
		{"case 30: GT_ROLE=refinery corroborates GT_REFINERY_MERGE", "town/gastown/polecats/onyx/gastown", []string{"GT_ROLE=gastown/refinery", "GT_REFINERY_MERGE=1"}, ""},
		{"case 31: GT_REFINERY=1 corroborates GT_REFINERY_MERGE", "town/gastown/polecats/onyx/gastown", []string{"GT_REFINERY=1", "GT_REFINERY_MERGE=1"}, ""},
		{"case 32: both allow flags from a polecat", "local", []string{"GT_ROLE=gastown/polecats/flint", "GT_REFINERY_MERGE=1", "GT_DONE_DIRECT_MERGE=1"}, "polecats never push to"},
		{"case 33: polecat GT_ROLE self-grants GT_REFINERY=1 and GT_REFINERY_MERGE=1", "local", []string{"GT_ROLE=gastown/polecats/flint", "GT_REFINERY=1", "GT_REFINERY_MERGE=1"}, "polecats never push to"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPrePushRepo(t, hook, tc.rel, tc.extra...)
			r.git("commit", "--allow-empty", "-m", "change")
			localSHA := r.git("rev-parse", "HEAD")
			ref := "refs/heads/" + r.branch
			// Cases 30 and 31 pass from a polecat-shaped temp dir, so call
			// run directly: runPrePushPass rejects any path holding /polecats/.
			out, err := r.run(ref, localSHA, ref, r.base)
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
