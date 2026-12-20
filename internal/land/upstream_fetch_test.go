package land

import (
	"errors"
	"strings"
	"testing"
	"time"
)

type upstreamFetchRepo struct {
	Repo
	failURL string
	fetches map[string][]string
}

func (r *upstreamFetchRepo) FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error {
	r.fetches[remote] = append(r.fetches[remote], refspec)
	if remote == r.failURL {
		return errors.New("upstream fetch failed")
	}
	return r.Repo.FetchRefspecWithTimeout(remote, refspec, timeout)
}
func newUpstreamFixture(t *testing.T, up *Upstream, failURL string) (*landFixture, *Lander, *upstreamFetchRepo) {
	f := newLandFixture(t)
	l := f.lander()
	rec := &upstreamFetchRepo{Repo: f.git.Open(f.repo), failURL: failURL, fetches: map[string][]string{}}
	l.openRepo = func(dir string) Repo {
		return &upstreamFetchRepo{Repo: f.git.Open(dir), failURL: failURL, fetches: rec.fetches}
	}
	l.Upstream = up
	return f, l, rec
}
func rangeCheck(fn func()) RangeCheck {
	return func(CommitReader, string, string) (*Rejection, error) { fn(); return nil, nil }
}
func TestUpstreamFetch(t *testing.T) {
	t.Parallel()
	const url, branch = "https://upstream.example/repo.git", "release"
	t.Run("fetch once before range checks", func(t *testing.T) {
		t.Parallel()
		f, l, rec := newUpstreamFixture(t, &Upstream{URL: url, Branch: branch}, "")
		var runs, seen int
		l.RangeChecks = []RangeCheck{rangeCheck(func() { runs++; seen = len(rec.fetches[url]) })}
		_, err := l.Land(t.Context(), f.work)
		if err != nil || runs != 1 || seen != 1 || len(rec.fetches[url]) != 1 || !strings.Contains(rec.fetches[url][0], "+refs/heads/"+branch+":"+UpstreamRef) {
			t.Fatalf("Land = %v, runs = %d, seen = %d, upstream fetches = %q; want one before the check", err, runs, seen, rec.fetches[url])
		}
	})
	t.Run("failed fetch is InfraError before any check", func(t *testing.T) {
		t.Parallel()
		f, l, _ := newUpstreamFixture(t, &Upstream{URL: url, Branch: branch}, url)
		var runs int
		l.RangeChecks = []RangeCheck{rangeCheck(func() { runs++ })}
		before := aheadBeadWrites(t, f.bd)
		_, err := l.Land(t.Context(), f.work)
		wantStage(t, err, "fetch upstream")
		if runs != 0 || aheadBeadWrites(t, f.bd) != before {
			t.Errorf("runs = %d, bead writes = %d; want 0, 0", runs, aheadBeadWrites(t, f.bd)-before)
		}
	})
	t.Run("nil upstream only landing remote; gateAhead fails", func(t *testing.T) {
		t.Parallel()
		f, l, rec := newUpstreamFixture(t, &Upstream{URL: url, Branch: branch}, url)
		wantStage(t, l.gateAheadCheck(rec, f.work, f.base), "fetch upstream")
		l.Upstream, rec.fetches = nil, map[string][]string{}
		must(t, l.Land(t.Context(), f.work))
		if _, ok := rec.fetches[l.remote()]; len(rec.fetches) != 1 || !ok {
			t.Fatalf("nil Upstream fetched from %q, want only the landing remote %q", rec.fetches, l.remote())
		}
	})
}
