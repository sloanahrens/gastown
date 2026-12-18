package session

import (
	"errors"
	"testing"
)

// divergedEquivalentScript answers a stop's git for a branch diverged from
// origin's bbb but holding only patches origin's default branch ccc already has.
func divergedEquivalentScript() map[string][]gitReply {
	return map[string][]gitReply{
		"push origin b":                           {refusedPushReply},
		"fetch origin b":                          {{}},
		"rev-parse --verify refs/heads/b":         {{stdout: "aaa\n"}},
		"rev-parse --verify FETCH_HEAD":           {{stdout: "bbb\n"}, {stdout: "ccc\n"}},
		"merge-base aaa bbb":                      {{stdout: "mmm\n"}},
		"merge-base bbb aaa":                      {{stdout: "mmm\n"}},
		"rev-list --count bbb..aaa":               {{stdout: "2\n"}},
		"rev-list --count aaa..bbb":               {{stdout: "1\n"}},
		"fetch origin HEAD":                       {{}},
		"rev-list --count aaa ^ccc":               {{stdout: "2\n"}},
		"rev-list --count --merges bbb..aaa ^ccc": {{stdout: "0\n"}},
		"cherry bbb aaa ccc":                      {{stdout: "- 1\n- 2\n"}},
	}
}

// TestOpenShellOpsPushWorkEquivalentStop pins that a diverged stop whose own
// commits are on origin by patch identity proceeds on the refused push alone,
// and that a "+" cherry line keeps the divergence refusal.
func TestOpenShellOpsPushWorkEquivalentStop(t *testing.T) {
	t.Parallel()
	b, s := scriptedStopBackend(t, divergedEquivalentScript())
	if err := b.pushWork(pushRec("b")); err != nil {
		t.Fatalf("pushWork = %v, want nil: the stop goes on", err)
	}
	if n := s.verbCalls("push"); n != 1 {
		t.Errorf("push calls = %d, want the refused push only", n)
	}

	replies := divergedEquivalentScript()
	replies["cherry bbb aaa ccc"] = []gitReply{{stdout: "- 1\n+ 3\n"}}
	b, s = scriptedStopBackend(t, replies)
	err := b.pushWork(pushRec("b"))
	var diverged *BranchDivergedError
	if !errors.As(err, &diverged) {
		t.Fatalf("pushWork with a patch origin lacks = %T %v, want a *BranchDivergedError", err, err)
	}
	if n := s.verbCalls("push"); n != 1 {
		t.Errorf("push calls = %d, want the refused push only", n)
	}
}
