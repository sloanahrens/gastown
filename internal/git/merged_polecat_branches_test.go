package git

import (
	"reflect"
	"testing"
)

// MergedPolecatBranches reads one for-each-ref reply: --merged does the
// containment test and an empty %(worktreepath) filters checked-out branches.
// Real git's output is pinned by RunBranchContract's merged-polecat case.
func TestMergedPolecatBranches(t *testing.T) {
	t.Parallel()
	const call = "for-each-ref --merged=refs/heads/main *"
	tests := []struct {
		name    string
		reply   reply
		want    []LocalBranchTip
		wantErr bool
	}{
		{name: "contained branch listed with its tip", reply: ok("aaa111\t\trefs/heads/polecat/a\n"), want: []LocalBranchTip{{"polecat/a", "aaa111"}}},
		{name: "checked-out branch not listed", reply: ok("aaa111\t/rig/busy\trefs/heads/polecat/busy\nbbb222\t\trefs/heads/polecat/b\n"), want: []LocalBranchTip{{"polecat/b", "bbb222"}}},
		{name: "unresolved ref is an error", reply: fail(128, "fatal: malformed object name refs/heads/nosuch"), wantErr: true},
		{name: "line missing fields is an error", reply: ok("aaa111 refs/heads/polecat/a\n"), wantErr: true},
		{name: "ref outside refs/heads is an error", reply: ok("aaa111\t\trefs/remotes/o/polecat/a\n"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(map[string]reply{call: tt.reply})
			got, err := newTestGit(t, s).MergedPolecatBranches("refs/heads/main")
			if (err != nil) != tt.wantErr {
				t.Fatalf("MergedPolecatBranches error = %v, want an error: %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("MergedPolecatBranches = %+v, want %+v", got, tt.want)
			}
			if sent := s.sent(); len(sent) != 1 {
				t.Errorf("git calls = %q, want one", sent)
			}
			s.noUnscripted(t)
		})
	}
}
