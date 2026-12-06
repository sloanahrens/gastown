package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
)

// fetchRecorder is a daemonGit that answers only FetchRefspecWithTimeout: it
// records each fetch as "remote refspec" and fails the one at index failAt.
type fetchRecorder struct {
	daemonGit
	failAt int
	err    error
	asked  []string
}

func (f *fetchRecorder) FetchRefspecWithTimeout(remote, refspec string, _ time.Duration) error {
	f.asked = append(f.asked, remote+" "+refspec)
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
	const branchFetch = "origin refs/heads/polecat/rictus/gt-729r0q"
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
