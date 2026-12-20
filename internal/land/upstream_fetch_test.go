package land

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const upstreamTestURL = "https://upstream.example/repo.git"

// upstreamFetchRepo records each fetch in fetches, a map every handle shares.
// A fetch from upstreamTestURL fails when failUpstream is set; the fixture
// has no such remote, so it succeeds otherwise. Other remotes go to the fixture.
type upstreamFetchRepo struct {
	Repo
	failUpstream bool
	fetches      map[string][]string
}

func (r *upstreamFetchRepo) FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error {
	r.fetches[remote] = append(r.fetches[remote], refspec)
	if remote != upstreamTestURL {
		return r.Repo.FetchRefspecWithTimeout(remote, refspec, timeout)
	}
	if r.failUpstream {
		return errors.New("upstream fetch failed")
	}
	return nil
}

// newUpstreamFixture returns a fixture whose Lander has up set, and a recorder
// handle for calls made outside Land.
func newUpstreamFixture(t *testing.T, up *Upstream, failUpstream bool) (*landFixture, *Lander, *upstreamFetchRepo) {
	t.Helper()
	f := newLandFixture(t)
	l := f.lander()
	fetches := map[string][]string{}
	l.openRepo = func(dir string) Repo {
		return &upstreamFetchRepo{Repo: f.git.Open(dir), failUpstream: failUpstream, fetches: fetches}
	}
	l.Upstream = up
	return f, l, &upstreamFetchRepo{Repo: f.git.Open(f.repo), failUpstream: failUpstream, fetches: fetches}
}

// countingRange returns a passing RangeCheck that calls note on each run.
func countingRange(note func()) RangeCheck {
	return func(CommitReader, string, string) (*Rejection, error) { note(); return nil, nil }
}

func TestUpstreamFetch(t *testing.T) {
	t.Parallel()
	const branch = "release"
	upstream := &Upstream{URL: upstreamTestURL, Branch: branch}

	t.Run("fetches once before the first range check", func(t *testing.T) {
		t.Parallel()
		f, l, rec := newUpstreamFixture(t, upstream, false)
		var runs, fetchedAtCheck int
		l.RangeChecks = []RangeCheck{countingRange(func() {
			runs++
			fetchedAtCheck = len(rec.fetches[upstreamTestURL])
		})}
		_, err := l.Land(t.Context(), f.work)
		got := rec.fetches[upstreamTestURL]
		if err != nil || runs != 1 || fetchedAtCheck != 1 || len(got) != 1 || !strings.Contains(got[0], "+refs/heads/"+branch+":"+UpstreamRef) {
			t.Fatalf("Land = %v, runs = %d, fetches before the check = %d, upstream fetches = %q", err, runs, fetchedAtCheck, got)
		}
	})

	t.Run("failed upstream fetch is an InfraError before any check", func(t *testing.T) {
		t.Parallel()
		f, l, _ := newUpstreamFixture(t, upstream, true)
		var runs int
		l.RangeChecks = []RangeCheck{countingRange(func() { runs++ })}
		before := aheadBeadWrites(t, f.bd)
		_, err := l.Land(t.Context(), f.work)
		wantStage(t, err, "fetch upstream")
		if runs != 0 || aheadBeadWrites(t, f.bd) != before {
			t.Errorf("range check runs = %d, bead writes = %d; want 0, 0", runs, aheadBeadWrites(t, f.bd)-before)
		}
	})

	t.Run("nil upstream fetches only the landing remote", func(t *testing.T) {
		t.Parallel()
		f, l, rec := newUpstreamFixture(t, nil, true)
		_, err := l.Land(t.Context(), f.work)
		must(t, err)
		for remote := range rec.fetches {
			if remote != l.remote() {
				t.Errorf("fetch from %q, want only the landing remote %q", remote, l.remote())
			}
		}
	})

	t.Run("gateAheadCheck returns the InfraError for a failed upstream fetch", func(t *testing.T) {
		t.Parallel()
		f, l, rec := newUpstreamFixture(t, upstream, true)
		var runs int
		l.RangeChecks = []RangeCheck{countingRange(func() { runs++ })}
		wantStage(t, l.gateAheadCheck(rec, f.work, f.base), "fetch upstream")
		if runs != 0 {
			t.Errorf("range check runs = %d, want 0", runs)
		}
	})
}
