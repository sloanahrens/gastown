package session

import (
	"context"
	"errors"
	"testing"
)

// equivalentScript is the clone's git replies for a branch whose own commits
// are on origin only under other shas: origin's default-branch head is ccc, the
// range holds no merge, and cherry marks every patch as already applied.
func equivalentScript() map[string][]gitReply {
	return map[string][]gitReply{
		"fetch origin HEAD":                       {{}},
		"rev-parse --verify FETCH_HEAD":           {{stdout: "ccc\n"}},
		"rev-list --count aaa ^ccc":               {{stdout: "2\n"}},
		"rev-list --count --merges bbb..aaa ^ccc": {{stdout: "0\n"}},
		"cherry bbb aaa ccc":                      {{stdout: "- 1111111\n- 2222222\n"}},
	}
}

// TestOpenShellOpsOnOriginByPatch pins what the patch-identity verdict accepts
// and what it refuses: a clone whose own commits are on origin's branch under
// other shas answers true, and a patch origin lacks, a merge, an empty cherry
// or any command that fails answers false.
func TestOpenShellOpsOnOriginByPatch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		edit func(map[string][]gitReply)
		want bool
	}{
		{name: "all patches on origin", want: true},
		{
			name: "a patch origin lacks",
			edit: func(r map[string][]gitReply) {
				r["cherry bbb aaa ccc"] = []gitReply{{stdout: "- 1111111\n+ 3333333\n"}}
			},
		},
		{
			name: "empty cherry output",
			edit: func(r map[string][]gitReply) {
				r["cherry bbb aaa ccc"] = []gitReply{{}}
			},
		},
		{
			name: "a merge in the range",
			edit: func(r map[string][]gitReply) {
				r["rev-list --count --merges bbb..aaa ^ccc"] = []gitReply{{stdout: "1\n"}}
			},
		},
		{
			name: "a merge count git cannot parse",
			edit: func(r map[string][]gitReply) {
				r["rev-list --count --merges bbb..aaa ^ccc"] = []gitReply{{stdout: "many\n"}}
			},
		},
		{
			name: "the fetch fails",
			edit: func(r map[string][]gitReply) {
				r["fetch origin HEAD"] = []gitReply{{err: errors.New("exit status 128"), stderr: "fatal: unable to access the remote"}}
			},
		},
		{
			name: "rev-parse fails",
			edit: func(r map[string][]gitReply) {
				r["rev-parse --verify FETCH_HEAD"] = []gitReply{{err: errors.New("exit status 128")}}
			},
		},
		{
			name: "rev-list fails",
			edit: func(r map[string][]gitReply) {
				r["rev-list --count --merges bbb..aaa ^ccc"] = []gitReply{{err: errors.New("exit status 128")}}
			},
		},
		{
			name: "cherry fails",
			edit: func(r map[string][]gitReply) {
				r["cherry bbb aaa ccc"] = []gitReply{{err: errors.New("exit status 128")}}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			replies := equivalentScript()
			if tc.edit != nil {
				tc.edit(replies)
			}
			b, _ := scriptedStopBackend(t, replies)
			rec := pushRec("b")
			if got := b.onOriginByPatch(context.Background(), rec, rec.WorkDir, "aaa", "bbb"); got != tc.want {
				t.Errorf("onOriginByPatch = %v, want %v", got, tc.want)
			}
		})
	}
}
