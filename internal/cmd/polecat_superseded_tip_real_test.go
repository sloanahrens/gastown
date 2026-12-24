//go:build integration

package cmd

import "testing"

// The rig's bare repository is cloned from origin, so its branch is the local
// tip the default reader reads (gt-6fnjsr). Through a real rev-parse, the kept
// head matches that tip and no other, and a branch the clone lacks matches nothing.
func TestIntegrationSupersededKeepsTipRealRigBareRepo(t *testing.T) {
	t.Parallel()
	o := newRealOriginRig(t)
	originGit(t, o.seed, "commit", "-q", "--allow-empty", "-m", "superseded work")
	tip := originGit(t, o.seed, "rev-parse", "HEAD")
	originGit(t, o.seed, "push", "-q", o.origin, "HEAD:refs/heads/"+supersededSeatBranch)
	o.clone(t)
	tests := []struct {
		name, branch, head string
		want               bool
	}{
		{name: "kept head is the tip", branch: supersededSeatBranch, head: tip, want: true},
		{name: "another head is not the tip", branch: supersededSeatBranch, head: supersededSHA},
		{name: "branch missing from the clone", branch: "polecat/basalt/gt-bxrji+x2", head: tip},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := supersededKeepsTip(&nukeDeps{}, o.rig, tt.branch, tt.head); got != tt.want {
				t.Errorf("supersededKeepsTip = %v, want %v", got, tt.want)
			}
		})
	}
}
