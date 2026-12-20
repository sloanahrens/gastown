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
	err                                            error
	beforeFetch                                    func()
	fetches                                        []string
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
