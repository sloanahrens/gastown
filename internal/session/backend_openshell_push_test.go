package session

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakePushGit scripts the git calls of the push step and records whether a
// force was asked for. The first push returns pushErr; a later push returns
// retryErr. Ancestry and counts are scripted per pair, and the two heads the
// push step reads start as the shas in revs. moved, when set, is the origin head
// the retry finds: origin moved again between the first fetch and the retry, so
// the fetch after a refused retry reads these heads.
type fakePushGit struct {
	pushErr     error
	retryErr    error
	pushes      int
	fetchErr    error
	revs        map[string]string  // ref -> sha; a missing ref is an error
	ancestors   map[[2]string]bool // ancestors[{a, d}]: a is an ancestor of d
	ancestorEr  error
	mergeBase   string
	mergeBaseEr error
	localOnly   int // commits the local head holds that origin lacks
	remoteOnly  int // commits origin holds that the local head lacks
	countEr     error
	// remoteCountEr is the failure of the count of commits origin holds that the
	// local head lacks, so the two counts can fail one at a time.
	remoteCountEr error
	moved         *originMove
	forced        bool
	// cherryOut and cherryErr are what git cherry answers for the origin head as
	// upstream and the local head as head.
	cherryOut string
	cherryErr error
	// updates records each UpdateRef call; updateErr is its failure.
	updates   []string
	updateErr error
	// remoteExists and remoteErr are what the origin branch read answers.
	remoteExists bool
	remoteErr    error
	// refExistsErr is the failure of the published-marker read.
	refExistsErr error
}

func (f *fakePushGit) RefExists(ref string) (bool, error) {
	if f.refExistsErr != nil {
		return false, f.refExistsErr
	}
	_, ok := f.revs[ref]
	return ok, nil
}

func (f *fakePushGit) PushRemoteBranchExists(_, _ string) (bool, error) {
	return f.remoteExists, f.remoteErr
}

// originMove is the origin head a retry finds: the remote sha and the relation,
// merge-base and counts that hold once origin has moved.
type originMove struct {
	remote     string
	ancestors  map[[2]string]bool
	mergeBase  string
	localOnly  int
	remoteOnly int
}

func (f *fakePushGit) Push(_, _ string, force bool) error {
	f.forced = f.forced || force
	f.pushes++
	if f.pushes == 1 {
		return f.pushErr
	}
	if m := f.moved; m != nil {
		f.revs = withRef(f.revs, "refs/remotes/origin/b", m.remote)
		f.ancestors = m.ancestors
		f.mergeBase = m.mergeBase
		f.localOnly, f.remoteOnly = m.localOnly, m.remoteOnly
	}
	return f.retryErr
}

// withRef returns a copy of refs with ref set to sha. The cases share their
// revs map, so a move must not write into it.
func withRef(refs map[string]string, ref, sha string) map[string]string {
	out := make(map[string]string, len(refs))
	for k, v := range refs {
		out[k] = v
	}
	out[ref] = sha
	return out
}
func (f *fakePushGit) FetchBranchWithTimeout(string, string, time.Duration) error { return f.fetchErr }
func (f *fakePushGit) Rev(ref string) (string, error) {
	sha, ok := f.revs[ref]
	if !ok {
		return "", errors.New("unknown revision " + ref)
	}
	return sha, nil
}
func (f *fakePushGit) IsAncestor(a, d string) (bool, error) {
	return f.ancestors[[2]string{a, d}], f.ancestorEr
}
func (f *fakePushGit) MergeBase(string, string) (string, error) {
	return f.mergeBase, f.mergeBaseEr
}
func (f *fakePushGit) CommitsAhead(base, branch string) (int, error) {
	local, remote := f.revs["refs/heads/b"], f.revs["refs/remotes/origin/b"]
	switch {
	case base == remote && branch == local:
		return f.localOnly, f.countEr
	case base == local && branch == remote:
		return f.remoteOnly, f.remoteCountEr
	}
	return 0, errors.New("counted commits between the wrong heads " + base + ".." + branch)
}

// Cherry answers only for origin as upstream and the local head as head, so a
// swapped argument order is an error and refuses the divergence.
func (f *fakePushGit) Cherry(upstream, head string) (string, error) {
	if upstream != f.revs["refs/remotes/origin/b"] || head != f.revs["refs/heads/b"] {
		return "", errors.New("cherry compared the wrong heads " + upstream + ".." + head)
	}
	return f.cherryOut, f.cherryErr
}
func (f *fakePushGit) UpdateRef(ref, commit string) error {
	f.updates = append(f.updates, ref+"="+commit)
	return f.updateErr
}

// A rejected push of a branch origin holds commits for is classified before
// anything is decided. A behind or equal origin counts as pushed, since the
// clone fetches what origin holds. A local head that is ahead retries the plain
// push, and a retry origin refuses is classified the same way, once. A diverged
// branch is refused with the divergence named, and nothing is ever forced
// (gt-gii34, gt-0361s2, gt-mqr7w1).
func TestPushOrAcceptRemoteAhead(t *testing.T) {
	t.Parallel()
	// git's refusal for a non-fast-forward push, over the lines git prints.
	rejected := errors.New("To http://forgejo:3000/gastown/gastown.git\n ! [rejected]        b -> b (non-fast-forward)\nerror: failed to push some refs\nhint: Updates were rejected because the tip of your current branch is behind")
	retryRefused := errors.New(" ! [rejected]        b -> b (fetch first)")
	unreachable := errors.New("fatal: unable to access remote: Could not resolve host")
	revs := map[string]string{"refs/heads/b": "aaa", "refs/remotes/origin/b": "bbb"}
	behind := map[[2]string]bool{{"aaa", "bbb"}: true}
	ahead := map[[2]string]bool{{"bbb", "aaa"}: true}
	// movedBehind: origin moved to ddd, which holds the local head aaa.
	movedBehind := &originMove{remote: "ddd", ancestors: map[[2]string]bool{{"aaa", "ddd"}: true}}
	// movedDiverged: origin moved to ccc, a head the local aaa lacks and that lacks aaa.
	movedDiverged := &originMove{remote: "ccc", mergeBase: "mmm", localOnly: 2, remoteOnly: 1}
	cases := []struct {
		name         string
		git          fakePushGit
		wantAccepted bool
		wantSame     error    // the error returned as it is
		wantText     []string // the error names each of these, on one line
	}{
		{"accepted", fakePushGit{}, true, nil, nil},
		{"equal", fakePushGit{pushErr: rejected, revs: map[string]string{"refs/heads/b": "aaa", "refs/remotes/origin/b": "aaa"}}, true, nil, nil},
		{"behind", fakePushGit{pushErr: rejected, revs: revs, ancestors: behind}, true, nil, nil},
		{"ahead_push_goes_through", fakePushGit{pushErr: rejected, revs: revs, ancestors: ahead}, true, nil, nil},
		{"ahead_push_refused_again_while_still_ahead", fakePushGit{pushErr: rejected, retryErr: retryRefused, revs: revs, ancestors: ahead}, false, nil,
			[]string{"branch b is ahead of origin", "origin refused its plain push again", "nothing is forced", "[rejected]", "(fetch first)"}},
		{"ahead_push_refused_again_then_behind", fakePushGit{pushErr: rejected, retryErr: retryRefused, revs: revs, ancestors: ahead, moved: movedBehind}, true, nil, nil},
		{"ahead_push_refused_again_then_diverged", fakePushGit{pushErr: rejected, retryErr: retryRefused, revs: revs, ancestors: ahead, moved: movedDiverged}, false, nil,
			[]string{"branch b diverged from origin", "local aaa", "origin ccc", "merge-base mmm", "local holds 2 commits origin lacks", "origin holds 1 local lacks", "(fetch first)", "nothing is forced"}},
		{"ahead_push_retry_unreachable", fakePushGit{pushErr: rejected, retryErr: unreachable, revs: revs, ancestors: ahead}, false, unreachable, nil},
		{"diverged", fakePushGit{pushErr: rejected, revs: revs, mergeBase: "mmm", localOnly: 2, remoteOnly: 1}, false, nil,
			[]string{"branch b diverged from origin", "local aaa", "origin bbb", "merge-base mmm", "local holds 2 commits origin lacks", "origin holds 1 local lacks", "error: failed to push some refs", "hint: Updates were rejected", "nothing is forced"}},
		{"diverged_base_unreadable", fakePushGit{pushErr: rejected, revs: revs, mergeBaseEr: errors.New("no merge base")}, false, nil,
			[]string{"branch b diverged from origin", "divergence could not be read (no merge base)", "[rejected]", "nothing is forced"}},
		{"diverged_local_count_unreadable", fakePushGit{pushErr: rejected, revs: revs, mergeBase: "mmm", countEr: errors.New("rev-list failed")}, false, nil,
			[]string{"branch b diverged from origin", "divergence could not be read (rev-list failed)", "[rejected]", "nothing is forced"}},
		{"diverged_remote_count_unreadable", fakePushGit{pushErr: rejected, revs: revs, mergeBase: "mmm", remoteCountEr: errors.New("rev-list failed")}, false, nil,
			[]string{"branch b diverged from origin", "divergence could not be read (rev-list failed)", "[rejected]", "nothing is forced"}},
		{"no_remote_branch", fakePushGit{pushErr: rejected, fetchErr: errors.New("couldn't find remote ref"), revs: revs, ancestors: behind}, false, rejected, nil},
		{"no_remote_tracking_ref", fakePushGit{pushErr: rejected, revs: map[string]string{"refs/heads/b": "aaa"}, ancestors: behind}, false, rejected, nil},
		{"no_local_branch", fakePushGit{pushErr: rejected, revs: map[string]string{"refs/remotes/origin/b": "bbb"}, ancestors: behind}, false, rejected, nil},
		{"ancestry_error", fakePushGit{pushErr: rejected, revs: revs, ancestorEr: errors.New("git failed")}, false, rejected, nil},
		{"not_a_rejection", fakePushGit{pushErr: unreachable, revs: revs, ancestors: behind}, false, unreachable, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := tc.git
			err := pushOrAcceptRemoteAhead(&g, "", "b")
			switch {
			case tc.wantAccepted:
				if err != nil {
					t.Fatalf("error = %v, want the push accepted", err)
				}
			case tc.wantSame != nil:
				if err != tc.wantSame {
					t.Fatalf("error = %v, want %v as it is", err, tc.wantSame)
				}
			default:
				if err == nil {
					t.Fatal("error = nil, want the diverged branch refused")
				}
				if strings.Contains(err.Error(), "\n") {
					t.Errorf("diverged refusal spans lines: %q", err.Error())
				}
				for _, want := range tc.wantText {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("diverged refusal = %q, want it to name %q", err.Error(), want)
					}
				}
			}
			if g.forced {
				t.Error("a force push was asked for")
			}
		})
	}
}

// A sandbox rebases and pushes, so the host branch can hold a commit origin has
// under another sha. When git cherry lists every local-only commit as "-", origin
// holds the work by patch identity: the diverged branch is accepted and not
// pushed again (gt-mqxa26).
func TestPushDivergedAcceptedWhenLocalCommitsAreOnOrigin(t *testing.T) {
	t.Parallel()
	rejected := errors.New(" ! [rejected]        b -> b (non-fast-forward)")
	g := &fakePushGit{
		pushErr:    rejected,
		revs:       map[string]string{"refs/heads/b": "aaa", "refs/remotes/origin/b": "bbb"},
		mergeBase:  "mmm",
		localOnly:  1,
		remoteOnly: 17,
		cherryOut:  "- aaa\n",
	}
	if err := pushOrAcceptRemoteAhead(g, "", "b"); err != nil {
		t.Fatalf("error = %v, want the diverged branch accepted", err)
	}
	if g.pushes != 1 {
		t.Errorf("pushes = %d, want 1: the accepted branch was pushed again", g.pushes)
	}
}

// A local commit origin does not hold by patch identity is a "+" line in git
// cherry, so the divergence is refused with both heads, the merge-base and
// "nothing is forced" named (gt-mqxa26).
func TestPushDivergedRefusedWhenLocalHasUniqueCommit(t *testing.T) {
	t.Parallel()
	rejected := errors.New(" ! [rejected]        b -> b (non-fast-forward)")
	g := &fakePushGit{
		pushErr:    rejected,
		revs:       map[string]string{"refs/heads/b": "aaa", "refs/remotes/origin/b": "bbb"},
		mergeBase:  "mmm",
		localOnly:  2,
		remoteOnly: 17,
		cherryOut:  "- ccc\n+ aaa\n",
	}
	err := pushOrAcceptRemoteAhead(g, "", "b")
	var diverged *BranchDivergedError
	if !errors.As(err, &diverged) {
		t.Fatalf("error = %v, want a BranchDivergedError", err)
	}
	for _, want := range []string{"branch b diverged from origin", "local aaa", "origin bbb", "merge-base mmm", "nothing is forced"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("diverged refusal = %q, want it to name %q", err.Error(), want)
		}
	}
}

// A cherry that fails, or prints nothing for a diverged pair, is not a patch
// match: the divergence is refused as it is today, and nothing is forced
// (gt-mqxa26).
func TestPushDivergedRefusedWhenCherryFails(t *testing.T) {
	t.Parallel()
	rejected := errors.New(" ! [rejected]        b -> b (non-fast-forward)")
	cases := []struct {
		name      string
		cherryOut string
		cherryErr error
	}{
		{"cherry_errors", "- aaa\n", errors.New("fatal: bad revision")},
		{"cherry_prints_nothing", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := &fakePushGit{
				pushErr:    rejected,
				revs:       map[string]string{"refs/heads/b": "aaa", "refs/remotes/origin/b": "bbb"},
				mergeBase:  "mmm",
				localOnly:  1,
				remoteOnly: 17,
				cherryOut:  tc.cherryOut,
				cherryErr:  tc.cherryErr,
			}
			err := pushOrAcceptRemoteAhead(g, "", "b")
			var diverged *BranchDivergedError
			if !errors.As(err, &diverged) {
				t.Fatalf("error = %v, want a BranchDivergedError", err)
			}
			if !strings.Contains(err.Error(), "nothing is forced") {
				t.Errorf("diverged refusal = %q, want it to say nothing is forced", err.Error())
			}
			if g.forced {
				t.Error("a force push was asked for")
			}
		})
	}
}

// divergedCloneScript answers a stop whose clone head aaa diverged from origin's
// bbb, with origin's default-branch head at defaultHead. The unique count is 0
// here; a case overrides it.
func divergedCloneScript(defaultHead string) map[string][]gitReply {
	return map[string][]gitReply{
		"push origin b":                                      {refusedPushReply},
		"fetch origin b":                                     {{}},
		"rev-parse --verify refs/heads/b":                    {{stdout: "aaa\n"}},
		"rev-parse --verify FETCH_HEAD":                      {{stdout: "bbb\n"}, {stdout: defaultHead + "\n"}},
		"merge-base aaa bbb":                                 {{stdout: "mmm\n"}},
		"merge-base bbb aaa":                                 {{stdout: "mmm\n"}},
		"rev-list --count bbb..aaa":                          {{stdout: "2\n"}},
		"rev-list --count aaa..bbb":                          {{stdout: "1\n"}},
		"fetch origin HEAD":                                  {{}},
		"rev-list --count aaa ^" + defaultHead:               {{stdout: "0\n"}},
		"rev-list --count --merges bbb..aaa ^" + defaultHead: {{stdout: "0\n"}},
		"cherry bbb aaa " + defaultHead:                      {{stdout: "- aaa\n"}},
	}
}

// A clone whose head is origin's default-branch head holds no commit that
// branch lacks, so the refused push loses nothing, whatever origin's copy of
// the seat's branch holds. The stop goes on and nothing is pushed again
// (gt-kid05s).
func TestPushDivergedAcceptedWhenCloneHeadIsOnOriginDefault(t *testing.T) {
	t.Parallel()
	b, s := scriptedStopBackend(t, divergedCloneScript("aaa"))
	if err := b.pushWork(pushRec("b")); err != nil {
		t.Fatalf("pushWork = %v, want nil: the clone holds nothing origin's default branch lacks", err)
	}
	if n := s.verbCalls("push"); n != 1 {
		t.Errorf("push calls = %d, want the refused push only", n)
	}
}

// A clone whose head is behind origin's default-branch head holds no commit
// outside it either, so the stop goes on (gt-kid05s).
func TestPushDivergedAcceptedWhenCloneHeadIsBehindOriginDefault(t *testing.T) {
	t.Parallel()
	b, s := scriptedStopBackend(t, divergedCloneScript("ccc"))
	if err := b.pushWork(pushRec("b")); err != nil {
		t.Fatalf("pushWork = %v, want nil: the clone head is an ancestor of origin's default branch", err)
	}
	if n := s.verbCalls("push"); n != 1 {
		t.Errorf("push calls = %d, want the refused push only", n)
	}
}

// A count of the clone's commits outside origin's default branch that git
// cannot give, by a failed command or an unparseable reply, is no answer: the
// divergence is refused as it is today, and nothing is forced (gt-kid05s).
func TestPushDivergedRefusedWhenCloneCountFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		count gitReply
	}{
		{"count_errors", gitReply{err: errors.New("exit status 128"), stderr: "fatal: bad revision"}},
		{"count_unparseable", gitReply{stdout: "many\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			replies := divergedCloneScript("ccc")
			replies["rev-list --count aaa ^ccc"] = []gitReply{tc.count}
			b, s := scriptedStopBackend(t, replies)
			err := b.pushWork(pushRec("b"))
			var diverged *BranchDivergedError
			if !errors.As(err, &diverged) {
				t.Fatalf("pushWork = %T %v, want a *BranchDivergedError", err, err)
			}
			if !strings.Contains(err.Error(), "nothing is forced") {
				t.Errorf("diverged refusal = %q, want it to say nothing is forced", err.Error())
			}
			if n := s.verbCalls("push"); n != 1 {
				t.Errorf("push calls = %d, want the refused push only", n)
			}
		})
	}
}

// A clone with a commit outside origin's default branch that origin lacks by
// patch identity stays refused: the count is 1, and git cherry lists that
// commit as "+", so the patch check does not accept it (gt-kid05s).
func TestPushDivergedRefusedWhenCloneHasUniqueCommit(t *testing.T) {
	t.Parallel()
	replies := divergedCloneScript("ccc")
	replies["rev-list --count aaa ^ccc"] = []gitReply{{stdout: "1\n"}}
	replies["cherry bbb aaa ccc"] = []gitReply{{stdout: "+ aaa\n"}}
	b, s := scriptedStopBackend(t, replies)
	err := b.pushWork(pushRec("b"))
	var diverged *BranchDivergedError
	if !errors.As(err, &diverged) {
		t.Fatalf("pushWork = %T %v, want a *BranchDivergedError", err, err)
	}
	if n := s.verbCalls("push"); n != 1 {
		t.Errorf("push calls = %d, want the refused push only", n)
	}
}

// TestPushRecordsThePublishedTip pins that every accepted push records the host
// head at refs/gt/published/<branch>, a refused push records nothing, and a
// failed record is reported to the warning writer without failing the push
// (gt-iiwpry). A push that recreates a published branch origin deleted warns
// naming the branch and head, while a new or still-present branch warns
// nothing. A failed read of the published marker, of origin or of the host head
// keeps the push and writes its own line naming the branch and the error
// (gt-gjbcu2).
func TestPushRecordsThePublishedTip(t *testing.T) {
	t.Parallel()
	rejected := errors.New(" ! [rejected]        b -> b (non-fast-forward)")
	revs := map[string]string{"refs/heads/b": "aaa", "refs/remotes/origin/b": "bbb"}
	cases := []struct {
		name        string
		git         fakePushGit
		wantRefused bool
		wantUpdates string // UpdateRef calls, joined with commas
		wantWarn    string // the warning lines; "" wants none
	}{
		{"clean_push", fakePushGit{revs: map[string]string{"refs/heads/b": "aaa"}}, false, "refs/gt/published/b=aaa", ""},
		{"new_branch_no_published_ref", fakePushGit{revs: map[string]string{"refs/heads/b": "aaa"}}, false, "refs/gt/published/b=aaa", ""},
		{"deleted_remote_branch_recreated", fakePushGit{revs: map[string]string{"refs/heads/b": "aaa", "refs/gt/published/b": "aaa"}}, false, "refs/gt/published/b=aaa", "branch b: origin had no branch before the push and refs/gt/published/b records it published; the push recreated the deleted remote branch at aaa\n"},
		{"published_ref_read_failed_keeps_the_push", fakePushGit{revs: map[string]string{"refs/heads/b": "aaa"}, refExistsErr: errors.New("show-ref failed")}, false, "refs/gt/published/b=aaa", "branch b: could not check whether the remote branch was deleted: reading refs/gt/published/b failed: show-ref failed\n"},
		{"origin_read_failed_keeps_the_push", fakePushGit{revs: map[string]string{"refs/heads/b": "aaa", "refs/gt/published/b": "aaa"}, remoteErr: errors.New("ls-remote failed")}, false, "refs/gt/published/b=aaa", "branch b: could not check whether the remote branch was deleted: reading origin failed: ls-remote failed\n"},
		{"published_branch_still_on_origin", fakePushGit{revs: map[string]string{"refs/heads/b": "aaa", "refs/gt/published/b": "aaa"}, remoteExists: true}, false, "refs/gt/published/b=aaa", ""},
		{"head_read_failed_keeps_the_push", fakePushGit{revs: map[string]string{"refs/gt/published/b": "aaa"}}, false, "", "branch b: could not read the host head for the deleted-branch warning: unknown revision refs/heads/b\nbranch b: recording the published tip failed: unknown revision refs/heads/b\n"},
		{"origin_equal", fakePushGit{pushErr: rejected, revs: map[string]string{"refs/heads/b": "aaa", "refs/remotes/origin/b": "aaa"}}, false, "refs/gt/published/b=aaa", ""},
		{"origin_ahead", fakePushGit{pushErr: rejected, revs: revs, ancestors: map[[2]string]bool{{"aaa", "bbb"}: true}}, false, "refs/gt/published/b=aaa", ""},
		{"local_commits_on_origin_by_patch_identity", fakePushGit{pushErr: rejected, revs: revs, mergeBase: "mmm", localOnly: 1, remoteOnly: 17, cherryOut: "- aaa\n"}, false, "refs/gt/published/b=aaa", ""},
		{"diverged_refusal", fakePushGit{pushErr: rejected, revs: revs, mergeBase: "mmm", localOnly: 2, remoteOnly: 1}, true, "", ""},
		{"record_failure_keeps_the_push", fakePushGit{revs: map[string]string{"refs/heads/b": "aaa"}, updateErr: errors.New("update failed")}, false, "refs/gt/published/b=aaa", "branch b: recording the published tip failed: update failed\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := tc.git
			var warn bytes.Buffer
			pushErr := pushOrAcceptRemoteAheadTo(&g, "", "b", &warn)
			if gotRefused := pushErr != nil; gotRefused != tc.wantRefused {
				t.Fatalf("error = %v, want refused = %v", pushErr, tc.wantRefused)
			}
			if g.pushes != 1 {
				t.Errorf("push calls = %d, want 1", g.pushes)
			}
			if got := strings.Join(g.updates, ","); got != tc.wantUpdates {
				t.Errorf("UpdateRef calls = %q, want %q", got, tc.wantUpdates)
			}
			if got := warn.String(); got != tc.wantWarn {
				t.Errorf("warning = %q, want %q", got, tc.wantWarn)
			}
		})
	}
}

// fakePublishedGit answers Rev from revs and records each UpdateRef call.
type fakePublishedGit struct {
	revs              map[string]string
	revErr, updateErr error
	updates           []string
}

func (f *fakePublishedGit) Rev(ref string) (string, error) { return f.revs[ref], f.revErr }

func (f *fakePublishedGit) UpdateRef(ref, commit string) error {
	f.updates = append(f.updates, ref+"="+commit)
	return f.updateErr
}

// markPublished records the branch head at refs/gt/published/<branch>; a second
// call after the head moved moves it, a Rev failure writes nothing, and an
// UpdateRef failure returns its error (gt-bk46k4).
func TestMarkPublished(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, head, second string
		revErr, updateErr  error
		wantErr            string
		want               []string
	}{
		{"sets_the_ref_to_the_head", "aaa", "", nil, nil, "", []string{"refs/gt/published/b=aaa"}},
		{"second_call_sets_the_new_head", "aaa", "bbb", nil, nil, "", []string{"refs/gt/published/b=aaa", "refs/gt/published/b=bbb"}},
		{"rev_failure_returns_and_writes_nothing", "", "", errors.New("rev failed"), nil, "branch b: mark published tip: rev failed", nil},
		{"update_failure_returns_the_error", "aaa", "", nil, errors.New("update failed"), "branch b: mark published tip: update failed", []string{"refs/gt/published/b=aaa"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := &fakePublishedGit{revs: map[string]string{"refs/heads/b": tc.head}, revErr: tc.revErr, updateErr: tc.updateErr}
			err := markPublished(g, "b")
			if tc.second != "" {
				g.revs["refs/heads/b"] = tc.second
				err = markPublished(g, "b")
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("error = %v, want none", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to name %q", err, tc.wantErr)
			}
			if got, want := strings.Join(g.updates, ","), strings.Join(tc.want, ","); got != want {
				t.Errorf("updates = %q, want %q", got, want)
			}
		})
	}
}

// TestHostTipSuperseded pins that a host head at or behind the published tip is
// superseded, and that a head past it, a missing ref or a failed read is not (gt-bcizpl).
func TestHostTipSuperseded(t *testing.T) {
	t.Parallel()
	published := map[string]string{publishedRef("b"): "bbb"}
	cases := []struct {
		name  string
		git   fakePushGit
		local string
		want  bool
	}{
		{"local_equals_published_tip", fakePushGit{revs: published}, "bbb", true},
		{"local_is_ancestor_of_published_tip", fakePushGit{revs: published, ancestors: map[[2]string]bool{{"aaa", "bbb"}: true}}, "aaa", true},
		{"local_is_past_published_tip", fakePushGit{revs: published, ancestors: map[[2]string]bool{{"bbb", "ccc"}: true}}, "ccc", false},
		{"published_ref_missing", fakePushGit{ancestors: map[[2]string]bool{{"aaa", "bbb"}: true, {"aaa", ""}: true}}, "aaa", false},
		{"ancestry_error", fakePushGit{revs: published, ancestors: map[[2]string]bool{{"aaa", "bbb"}: true}, ancestorEr: errors.New("git failed")}, "aaa", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := tc.git
			if got := hostTipSuperseded(&g, "b", tc.local); got != tc.want {
				t.Errorf("hostTipSuperseded(%q) = %v, want %v", tc.local, got, tc.want)
			}
		})
	}
}

// fakeHostBranchGit scripts fastForwardHost's host-branch calls and records them
// in order, so a row asserts the backup precedes the reset and a refusal moves
// nothing.
type fakeHostBranchGit struct {
	dirty               bool
	updateErr, resetErr error
	head                string   // what Rev answers for the host branch
	calls               []string // "dirty", "backup <ref>=<sha>", "reset <ref>", "rev <ref>"
}

func (f *fakeHostBranchGit) HasUncommittedChanges() (bool, error) {
	f.calls = append(f.calls, "dirty")
	return f.dirty, nil
}
func (f *fakeHostBranchGit) UpdateRef(ref, commit string) error {
	f.calls = append(f.calls, "backup "+ref+"="+commit)
	return f.updateErr
}
func (f *fakeHostBranchGit) ResetHard(ref string) error {
	f.calls = append(f.calls, "reset "+ref)
	return f.resetErr
}
func (f *fakeHostBranchGit) Rev(ref string) (string, error) {
	f.calls = append(f.calls, "rev "+ref)
	return f.head, nil
}

// TestFastForwardHost pins that a superseded host branch is moved to origin's tip
// by a backup ref then a reset, never a push; that a dirty worktree, a failed
// backup, a failed reset and a head that is not origin's tip each refuse, and a
// refusal writes no backup and runs no reset (gt-bcizpl).
func TestFastForwardHost(t *testing.T) {
	t.Parallel()
	const (
		local  = "0123456789abcdef0123" // the backup ref keeps its first 12
		remote = "fedcba9876543210fedc"
		backup = "backup refs/gt/superseded/b/0123456789ab=" + local
	)
	cases := []struct {
		name      string
		git       fakeHostBranchGit
		wantCalls []string
		wantText  []string // the refusal names each of these; nil means no error
	}{
		{"clean_worktree_backs_up_then_resets", fakeHostBranchGit{head: remote}, []string{"dirty", backup, "reset " + remote, "rev refs/heads/b"}, nil},
		{"dirty_worktree_refused", fakeHostBranchGit{dirty: true}, []string{"dirty"}, []string{"branch b", "uncommitted changes"}},
		{"backup_write_fails_no_reset", fakeHostBranchGit{updateErr: errors.New("update-ref failed")}, []string{"dirty", backup}, []string{"branch b"}},
		{"reset_fails_backup_kept", fakeHostBranchGit{resetErr: errors.New("reset failed")}, []string{"dirty", backup, "reset " + remote}, []string{"branch b"}},
		{"read_back_differs_from_remote", fakeHostBranchGit{head: "cccc"}, []string{"dirty", backup, "reset " + remote, "rev refs/heads/b"}, []string{"branch b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := tc.git
			err := fastForwardHost(&g, "b", local, remote)
			if (err != nil) != (tc.wantText != nil) {
				t.Fatalf("error = %v, want a refusal %v", err, tc.wantText != nil)
			}
			for _, want := range tc.wantText {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal = %q, want it to name %q", err.Error(), want)
				}
			}
			if got, want := strings.Join(g.calls, " | "), strings.Join(tc.wantCalls, " | "); got != want {
				t.Errorf("calls = %q, want %q", g.calls, tc.wantCalls)
			}
		})
	}
}

// TestPushMovesASupersededHostBranch pins that a diverged host branch whose tip
// was published and that origin has replaced is moved to origin's tip with the
// old tip backed up, and that every other diverged case is refused with nothing
// moved (gt-bcizpl). A nil host goes through pushOrAcceptRemoteAhead with an
// empty workDir, the case a push with no host worktree still refuses.
func TestPushMovesASupersededHostBranch(t *testing.T) {
	t.Parallel()
	rejected := errors.New(" ! [rejected]        b -> b (non-fast-forward)")
	const (
		local  = "0123456789abcdef0123"
		remote = "fedcba9876543210fedc"
		short  = "0123456789ab"
	)
	diverged := map[string]string{"refs/heads/b": local, "refs/remotes/origin/b": remote}
	published := func(sha string) map[string]string { return withRef(diverged, publishedRef("b"), sha) }
	// refused is the diverged pair with the merge-base and counts a refusal names.
	refused := func(revs map[string]string) fakePushGit {
		return fakePushGit{pushErr: rejected, revs: revs, mergeBase: "mmm", localOnly: 2, remoteOnly: 1}
	}
	backup := "backup refs/gt/superseded/b/" + short + "=" + local
	moved := "branch b: host " + short + " was published and origin's fedcba987654 replaced it; the host branch was moved to origin's tip, the old tip kept at refs/gt/superseded/b/" + short + "\n"
	cases := []struct {
		name      string
		git       fakePushGit
		host      *fakeHostBranchGit // nil: pushOrAcceptRemoteAhead with an empty workDir
		wantErr   bool
		wantCalls string
		wantWarn  string
	}{
		{"published_tip_at_host_head_moves", fakePushGit{pushErr: rejected, revs: published(local)}, &fakeHostBranchGit{head: remote}, false,
			"dirty | " + backup + " | reset " + remote + " | rev refs/heads/b", moved},
		{"published_ref_missing_refused", refused(diverged), &fakeHostBranchGit{head: remote}, true, "", ""},
		{"host_head_past_published_ref_refused", refused(published("aaa")), &fakeHostBranchGit{head: remote}, true, "", ""},
		{"dirty_worktree_refused", refused(published(local)), &fakeHostBranchGit{dirty: true}, true, "dirty", ""},
		{"move_fails_refused", refused(published(local)), &fakeHostBranchGit{resetErr: errors.New("reset failed")}, true,
			"dirty | " + backup + " | reset " + remote, ""},
		{"empty_workdir_refused", refused(published(local)), nil, true, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := tc.git
			var warn bytes.Buffer
			var err error
			if tc.host == nil {
				err = pushOrAcceptRemoteAhead(&g, "", "b")
			} else {
				err = pushAfterRefusal(&g, tc.host, "b", rejected, true, &warn)
			}
			if gotErr := err != nil; gotErr != tc.wantErr {
				t.Fatalf("error = %v, want refused = %v", err, tc.wantErr)
			}
			if tc.wantErr && !errors.As(err, new(*BranchDivergedError)) {
				t.Errorf("error = %v, want a BranchDivergedError", err)
			}
			if tc.host != nil {
				if got := strings.Join(tc.host.calls, " | "); got != tc.wantCalls {
					t.Errorf("host calls = %q, want %q", got, tc.wantCalls)
				}
			}
			if got := warn.String(); got != tc.wantWarn {
				t.Errorf("warning = %q, want %q", got, tc.wantWarn)
			}
			if g.forced {
				t.Error("a force push was asked for")
			}
		})
	}
}
