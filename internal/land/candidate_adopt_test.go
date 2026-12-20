package land

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// adoptRepo records each fetch, fails the named read, and runs beforeFetch.
type adoptRepo struct {
	Repo
	failTip, failObject, failFetch, failAfterFetch bool
	failTrees                                      bool
	failParentsOf                                  string
	err                                            error
	beforeFetch                                    func()
	fetches                                        []string
	parents                                        map[string][]string
}

func (r *adoptRepo) Parents(commit string) ([]string, error) {
	if commit == r.failParentsOf {
		return nil, r.err
	}
	if p, ok := r.parents[commit]; ok {
		return p, nil
	}
	return r.Repo.Parents(commit)
}

func (r *adoptRepo) TreesIdentical(a, b string) (bool, error) {
	if r.failTrees {
		return false, r.err
	}
	return r.Repo.TreesIdentical(a, b)
}

func (r *adoptRepo) PushRemoteBranchTip(remote, branch string) (string, error) {
	if r.failTip {
		return "", r.err
	}
	return r.Repo.PushRemoteBranchTip(remote, branch)
}

func (r *adoptRepo) HasObject(commit string) (bool, error) {
	if r.failObject || (r.failAfterFetch && len(r.fetches) > 0) {
		return false, r.err
	}
	return r.Repo.HasObject(commit)
}

func (r *adoptRepo) FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error {
	r.fetches = append(r.fetches, refspec)
	if r.failFetch {
		return r.err
	}
	if r.beforeFetch != nil {
		r.beforeFetch()
	}
	return r.Repo.FetchRefspecWithTimeout(remote, refspec, timeout)
}

func TestRemoteCandidateTip(t *testing.T) {
	t.Parallel()
	const branch = "land/gt-abc"
	const refspec = "refs/heads/" + branch
	tests := []struct {
		name       string
		onRemote   bool   // a candidate commit only origin holds
		atBase     bool   // origin's branch is at the clone's base
		moved      bool   // origin's branch moves to another commit during the fetch
		branch     string // "" means branch
		failTip    bool
		failObject bool
		failFetch  bool
		failAfter  bool
		err        error
		wantWhy    string
		fetches    []string
	}{
		{name: "a tip the worktree lacks is fetched and returned", onRemote: true, fetches: []string{refspec}},
		{name: "a tip the worktree holds is returned without a fetch", atBase: true},
		{name: "a missing branch answers its reason", wantWhy: "no candidate branch on the remote"},
		{name: "a branch with a refspec colon is refused", branch: "land/gt-abc:main", wantWhy: `the candidate branch is not a valid name: "land/gt-abc:main"`},
		{name: "a leading-dash branch is refused", branch: "-lead", wantWhy: `the candidate branch is not a valid name: "-lead"`},
		{name: "an unreadable remote ref answers its reason", atBase: true, failTip: true, err: errors.New("ls-remote: refused"), wantWhy: "the remote branch could not be read: ls-remote: refused"},
		{name: "a failed object check answers its reason without a fetch", atBase: true, failObject: true, err: errors.New("cat-file: broken"), wantWhy: "the remote candidate could not be fetched: cat-file: broken"},
		{name: "a failed fetch answers its reason", onRemote: true, failFetch: true, err: errors.New("fetch: refused"), wantWhy: "the remote candidate could not be fetched: fetch: refused", fetches: []string{refspec}},
		{name: "a fetch that leaves the tip absent is refused", moved: true, wantWhy: "the remote candidate tip is not held after the fetch", fetches: []string{refspec}},
		{name: "a failed object check after the fetch answers its reason", onRemote: true, failAfter: true, err: errors.New("cat-file: broken"), wantWhy: "the remote candidate could not be fetched: cat-file: broken", fetches: []string{refspec}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			want, name := f.base, branch
			if tt.branch != "" {
				name = tt.branch
			}
			r := &adoptRepo{Repo: f.git.Open(f.repo), failTip: tt.failTip, failObject: tt.failObject,
				failFetch: tt.failFetch, failAfterFetch: tt.failAfter, err: tt.err}
			if tt.onRemote {
				want = f.git.Commit(t, f.origin, name, "land: candidate", map[string]string{"c.txt": "x\n"})
			} else if tt.atBase {
				f.git.SetRef(t, f.origin, "refs/heads/"+name, want)
			} else if tt.moved {
				want = f.git.Commit(t, f.origin, name, "land: candidate", map[string]string{"c.txt": "x\n"})
				// Unrelated to the candidate, so the fetch does not bring its objects.
				moved := f.git.Commit(t, f.origin, name+"-moved", "land: moved", map[string]string{"c.txt": "y\n"})
				r.beforeFetch = func() { f.git.SetRef(t, f.origin, "refs/heads/"+name, moved) }
			}
			if tt.wantWhy != "" {
				want = ""
			}
			tip, why := remoteCandidateTip(r, "origin", name)
			if tip != want || why != tt.wantWhy {
				t.Fatalf("remoteCandidateTip = (%q, %q); want (%q, %q)", tip, why, want, tt.wantWhy)
			}
			if !slices.Equal(r.fetches, tt.fetches) {
				t.Fatalf("fetches = %v; want %v", r.fetches, tt.fetches)
			}
		})
	}
}

func TestAdoptableCandidate(t *testing.T) {
	t.Parallel()
	const branch = "land/gt-abc"
	tests := []struct {
		name                      string
		tipBody, mergedBody       string
		identical                 bool
		tipParents, mergedParents []string
		bad                       string // "tip", "merged" or "trees": the read that fails
		err                       error
		wantWhy                   string
	}{
		{name: "a remote commit with the same parents and tree under another sha is adoptable"},
		{name: "the identical sha is adoptable", identical: true},
		{name: "a different first parent is refused", tipParents: []string{"p1", "s"}, mergedParents: []string{"p2", "s"}, wantWhy: "the parents differ: p1 s against p2 s"},
		{name: "a different second parent is refused", tipParents: []string{"p", "s1"}, mergedParents: []string{"p", "s2"}, wantWhy: "the parents differ: p s1 against p s2"},
		{name: "a different tree is refused", tipBody: "x\n", mergedBody: "y\n", wantWhy: "the trees differ"},
		{name: "a failed parents read of the tip adopts nothing", bad: "tip", err: errors.New("rev-list: broken")},
		{name: "a failed parents read of the rebuilt merge adopts nothing", bad: "merged", err: errors.New("rev-list: broken")},
		{name: "a failed tree comparison adopts nothing", bad: "trees", err: errors.New("rev-parse: broken"), wantWhy: "the trees could not be compared: rev-parse: broken"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			tip := f.git.Commit(t, f.origin, branch, "land: candidate", map[string]string{"c.txt": tt.tipBody})
			merged := f.git.Commit(t, f.repo, "rebuilt", "land: rebuilt", map[string]string{"c.txt": tt.mergedBody})
			if tt.identical {
				merged = tip
			}
			r := &adoptRepo{Repo: f.git.Open(f.repo), failTrees: tt.bad == "trees", err: tt.err, failParentsOf: map[string]string{"tip": tip, "merged": merged}[tt.bad]}
			if tt.tipParents != nil {
				r.parents = map[string][]string{tip: tt.tipParents, merged: tt.mergedParents}
			}
			wantWhy := tt.wantWhy
			if r.failParentsOf != "" {
				wantWhy = "the parents of " + shortSHA(r.failParentsOf) + " could not be read: " + tt.err.Error()
			}
			wantSHA := map[bool]string{true: "", false: tip}[wantWhy != ""]
			if sha, why := adoptableCandidate(r, "origin", branch, merged); sha != wantSHA || why != wantWhy {
				t.Fatalf("adoptableCandidate = (%q, %q); want (%q, %q)", sha, why, wantSHA, wantWhy)
			}
		})
	}
}
