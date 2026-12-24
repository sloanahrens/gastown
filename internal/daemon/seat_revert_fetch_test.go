package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
)

// fetchRecorder is a daemonGit that answers only the two fetch methods: it
// records each fetch as "remote refspec", or "no-tracking remote ref" for
// FetchRefWithoutTracking, and fails the one at index failAt.
type fetchRecorder struct {
	daemonGit
	failAt int
	err    error
	asked  []string
}

func (f *fetchRecorder) FetchRefspecWithTimeout(remote, refspec string, _ time.Duration) error {
	return f.record(remote + " " + refspec)
}

func (f *fetchRecorder) FetchRefWithoutTracking(remote, ref string, _ time.Duration) error {
	return f.record("no-tracking " + remote + " " + ref)
}

func (f *fetchRecorder) record(fetch string) error {
	f.asked = append(f.asked, fetch)
	if len(f.asked)-1 == f.failAt {
		return f.err
	}
	return nil
}

// TestFetchSeatSubmission pins the target fetch ahead of the branch fetch, and
// that a failed fetch is returned wrapped with its ref and stops the sequence.
func TestFetchSeatSubmission(t *testing.T) {
	t.Parallel()
	s := &outbox.Submission{Branch: "polecat/rictus/gt-729r0q", Head: "0123456789abcdef0123456789abcdef01234567", Target: "main"}
	const targetFetch = "origin +refs/heads/main:refs/remotes/origin/main"
	const branchFetch = "no-tracking origin refs/heads/polecat/rictus/gt-729r0q"
	errBoom := errors.New("fetch: boom")
	tests := []struct {
		name      string
		failAt    int
		wantAsked []string
		wantRef   string // the ref the error names; "" when none is returned
	}{
		{"both fetched, target first", -1, []string{targetFetch, branchFetch}, ""},
		{"failed target fetch stops", 0, []string{targetFetch}, "refs/heads/main"},
		{"failed branch fetch returns its error", 1, []string{targetFetch, branchFetch}, "refs/heads/polecat/rictus/gt-729r0q"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := &fetchRecorder{failAt: tc.failAt, err: errBoom}
			err := fetchSeatSubmission(g, s)
			if !slices.Equal(g.asked, tc.wantAsked) {
				t.Errorf("fetches = %q, want %q", g.asked, tc.wantAsked)
			}
			if tc.wantRef == "" {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, errBoom) || !strings.Contains(err.Error(), tc.wantRef) {
				t.Errorf("err = %v, want it to wrap %v and name %s", err, errBoom, tc.wantRef)
			}
		})
	}
}

// TestSeatSubmissionFetchWaitsForTheRigGitLock (gt-a6l4dc): a seat fetch waits for the rig's lock.
func TestSeatSubmissionFetchWaitsForTheRigGitLock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		token, release := make(chan struct{}, 1), make(chan struct{})
		token <- struct{}{}
		d := &Daemon{}
		d.rigGitLocks.Store("gastown", func(fn func() error) error {
			select {
			case <-token:
			case <-t.Context().Done():
			}
			defer func() { token <- struct{}{} }()
			return fn()
		})
		go func() {
			d.underRigGitLock("gastown", func() error {
				select {
				case <-release:
				case <-t.Context().Done():
				}
				return nil
			})
		}()
		synctest.Wait() // goroutine 1 now holds the lock, parked on release
		rec, returned, err := &fetchRecorder{failAt: -1}, false, error(nil)
		go func() {
			err = (&patrolScanHost{d: d}).seatFetch("gastown", rec, &outbox.Submission{Branch: "polecat/dementus/gt-a6l4dc", Target: "main"})
			returned = true
		}()
		synctest.Wait() // goroutine 2 is parked on the lock
		if returned || len(rec.asked) != 0 {
			t.Errorf("fired while the lock was held: returned=%v, fetched %q", returned, rec.asked)
		}
		close(release)
		synctest.Wait()
		want := []string{"origin +refs/heads/main:refs/remotes/origin/main", "no-tracking origin refs/heads/polecat/dementus/gt-a6l4dc"}
		if !returned || !slices.Equal(rec.asked, want) || err != nil {
			t.Errorf("returned=%v, fetches=%q, err=%v; want true, %q, nil", returned, rec.asked, err, want)
		}
	})
}
