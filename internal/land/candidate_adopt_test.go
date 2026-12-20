package land

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// adoptRepo records each fetch and fails the read named by failAt ("tip", "object" or "fetch").
type adoptRepo struct {
	Repo
	failAt  string
	err     error
	fetches []string
}

func (r *adoptRepo) PushRemoteBranchTip(remote, branch string) (string, error) {
	if r.failAt == "tip" {
		return "", r.err
	}
	return r.Repo.PushRemoteBranchTip(remote, branch)
}

func (r *adoptRepo) HasObject(commit string) (bool, error) {
	if r.failAt == "object" {
		return false, r.err
	}
	return r.Repo.HasObject(commit)
}

func (r *adoptRepo) FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error {
	r.fetches = append(r.fetches, refspec)
	if r.failAt == "fetch" {
		return r.err
	}
	return r.Repo.FetchRefspecWithTimeout(remote, refspec, timeout)
}

func TestRemoteCandidateTip(t *testing.T) {
	t.Parallel()
	const branch = "land/gt-abc"
	tests := []struct {
		name    string
		remote  string // "new": a commit only origin holds, fetched on a miss; "held": the clone's seed; "": no branch
		failAt  string
		err     error
		wantWhy string
	}{
		{name: "a tip the worktree lacks is fetched and returned", remote: "new"},
		{name: "a tip the worktree holds is returned without a fetch", remote: "held"},
		{name: "a missing branch answers its reason", wantWhy: "no candidate branch on the remote"},
		{name: "an unreadable remote ref answers its reason", remote: "held", failAt: "tip", err: errors.New("ls-remote: refused"), wantWhy: "the remote branch could not be read: ls-remote: refused"},
		{name: "a failed object check answers its reason without a fetch", remote: "held", failAt: "object", err: errors.New("cat-file: broken"), wantWhy: "the remote candidate could not be fetched: cat-file: broken"},
		{name: "a failed fetch answers its reason", remote: "new", failAt: "fetch", err: errors.New("fetch: refused"), wantWhy: "the remote candidate could not be fetched: fetch: refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			sha := f.base
			if tt.remote == "new" {
				sha = f.git.Commit(t, f.origin, branch, "land: candidate", map[string]string{"c.txt": "x\n"})
			} else if tt.remote == "held" {
				f.git.SetRef(t, f.origin, "refs/heads/"+branch, sha)
			}
			if tt.wantWhy != "" {
				sha = ""
			}
			r := &adoptRepo{Repo: f.git.Open(f.repo), failAt: tt.failAt, err: tt.err}
			tip, why := remoteCandidateTip(r, "origin", branch)
			if tip != sha || why != tt.wantWhy {
				t.Fatalf("remoteCandidateTip = (%q, %q); want (%q, %q)", tip, why, sha, tt.wantWhy)
			}
			wantFetches := []string{"refs/heads/" + branch}
			if tt.remote != "new" {
				wantFetches = nil
			}
			if !slices.Equal(r.fetches, wantFetches) {
				t.Fatalf("fetches = %v; want %v", r.fetches, wantFetches)
			}
		})
	}
}
