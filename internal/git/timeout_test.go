package git

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// WithTimeout bounds every call that sets no deadline of its own, and leaves
// the original Git alone.
func TestWithTimeoutAppliesTheDefault(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{
		"add -A":                      ok(""),
		"hash-object -w --stdin":      ok("abc\n"),
		"status --porcelain -uall":    ok(""),
		"rev-parse --abbrev-ref HEAD": ok("main\n"),
	})
	base := newTestGit(t, s)
	g := base.WithTimeout(7 * time.Second)
	if err := g.Add("-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.runWithStdin("x", "hash-object", "-w", "--stdin"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Status(); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{"add -A", "hash-object -w --stdin", "status --porcelain -uall"} {
		if c, found := s.sentCall(args); !found || c.timeout != 7*time.Second {
			t.Errorf("%s ran with timeout %v (found %v), want 7s", args, c.timeout, found)
		}
	}
	if _, err := base.CurrentBranch(); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.sentCall("rev-parse --abbrev-ref HEAD"); c.timeout != 0 {
		t.Errorf("the original Git ran with timeout %v; WithTimeout must return a copy", c.timeout)
	}
}

// A method's own deadline wins over the WithTimeout default.
func TestWithTimeoutExplicitDeadlineWins(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{"push origin main": ok(""), "fetch origin main": ok(""), "push origin backup": ok("")})
	g := newTestGit(t, s).WithTimeout(7 * time.Second)
	if err := g.Push("origin", "main", false); err != nil {
		t.Fatal(err)
	}
	if err := g.FetchRefspecWithTimeout("origin", "main", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := g.PushWithTimeout("origin", "backup", false, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]time.Duration{"push origin main": pushTimeout, "fetch origin main": 3 * time.Second, "push origin backup": 2 * time.Minute} {
		if c, found := s.sentCall(args); !found || c.timeout != want {
			t.Errorf("%s ran with timeout %v (found %v), want its own %v", args, c.timeout, found, want)
		}
	}
}

// Without WithTimeout, calls run exactly as before: no deadline where a method
// sets none.
func TestZeroTimeoutIsUnchanged(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{"add -A": ok("")})
	if err := newTestGit(t, s).WithTimeout(0).Add("-A"); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.sentCall("add -A"); c.timeout != 0 {
		t.Errorf("add ran with timeout %v, want none", c.timeout)
	}
}

// A call killed at a WithTimeout deadline fails with an error matching
// ErrTimedOut, whichever run path it took.
func TestWithTimeoutKilledCallMatchesErrTimedOut(t *testing.T) {
	t.Parallel()
	g := (&Git{workDir: t.TempDir(), exec: func(gitCall) (string, string, error) {
		return "", "", errTimedOut
	}}).WithTimeout(time.Second)
	for name, call := range map[string]func() error{
		"Add":    func() error { return g.Add("-A") },
		"Commit": func() error { return g.Commit("m") },
		"Push":   func() error { return g.Push("origin", "main", false) },
		"Fetch":  func() error { return g.FetchRefspecWithTimeout("origin", "main", time.Second) },
		"stdin":  func() error { _, err := g.runWithStdin("x", "hash-object", "--stdin"); return err },
	} {
		err := call()
		if !errors.Is(err, ErrTimedOut) {
			t.Errorf("%s error = %v, want one matching ErrTimedOut", name, err)
		}
		var ge *GitError
		if errors.As(err, &ge) {
			t.Errorf("%s: a timeout must not look like git's own failure: %+v", name, ge)
		}
	}
}

// FetchPruneWithTimeout runs fetch --prune under its own deadline and returns
// git's failure, so the hygiene patrol's bound reaches the fetch (gt-qrh6y5).
func TestFetchPruneWithTimeoutRunsTheBoundedPruneFetch(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{"fetch --prune origin": fail(1, "boom\n")})
	err := newTestGit(t, s).FetchPruneWithTimeout("origin", 3*time.Second)
	var ge *GitError
	if !errors.As(err, &ge) {
		t.Fatalf("FetchPruneWithTimeout error = %v, want git's failure", err)
	}
	if c, found := s.sentCall("fetch --prune origin"); !found || c.timeout != 3*time.Second {
		t.Fatalf("fetch call (found %v) timeout = %v, want 3s", found, c.timeout)
	}
}

// FetchRefWithoutTracking runs the fetch with the refmap emptied, under the
// timeout it was given, and returns git's failure. The argv is exact: an
// unscripted call would also return a GitError, so noUnscripted is what catches
// a wrong argv (gt-mjdmpk). This argv is the gate's proof that the fetch writes
// no tracking ref: internal/git runs no git in the unit tier. git's effect of
// the empty --refmap= is checked by the FetchRefWithoutTracking row of
// gitfake.RunRepoContract, in the integration sweep.
func TestFetchRefWithoutTrackingRunsEmptyRefmapUnderItsTimeout(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{"fetch --no-tags --refmap= origin refs/heads/x": fail(1, "boom\n")})
	err := newTestGit(t, s).FetchRefWithoutTracking("origin", "refs/heads/x", 3*time.Second)
	var ge *GitError
	if !errors.As(err, &ge) || ge.Stderr != "boom" {
		t.Fatalf("FetchRefWithoutTracking error = %v, want git's failure with stderr boom", err)
	}
	s.noUnscripted(t)
	if c, found := s.sentCall("fetch --no-tags --refmap= origin refs/heads/x"); !found || c.timeout != 3*time.Second {
		t.Fatalf("fetch call (found %v) timeout = %v, want 3s", found, c.timeout)
	}
}

// WithEnv adds its environment to every call, beneath a call's own.
func TestWithEnvAddsToEveryCall(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{"add -A": ok(""), "push origin main": ok("")})
	g := newTestGit(t, s).WithEnv([]string{"USER=daemon"})
	if err := g.Add("-A"); err != nil {
		t.Fatal(err)
	}
	if err := g.PushWithEnv("origin", "main", false, []string{"GT_X=1"}); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.sentCall("add -A"); !slices.Equal(c.env, []string{"USER=daemon"}) {
		t.Errorf("add env = %q, want USER=daemon", c.env)
	}
	if c, _ := s.sentCall("push origin main"); !slices.Equal(c.env, []string{"USER=daemon", "GT_X=1"}) {
		t.Errorf("push env = %q, want USER=daemon then the call's GT_X=1", c.env)
	}
}

// ErrTimedOut is the runner's own sentinel, so a runner error and a Git
// error both match it.
func TestErrTimedOutIsTheRunnerSentinel(t *testing.T) {
	t.Parallel()
	if !errors.Is(errTimedOut, ErrTimedOut) || !errors.Is(&timeoutError{command: "add"}, errTimedOut) {
		t.Fatal("ErrTimedOut and the runner's timeout sentinel must match each other")
	}
}

// FetchBranch fetches the branch without tags and under the remote-query
// bound, so a stalled origin fails instead of holding the crew submit path.
func TestFetchBranchIsBoundedAndSkipsTags(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{"fetch --no-tags origin main": ok("")})
	if err := newTestGit(t, s).FetchBranch("origin", "main"); err != nil {
		t.Fatal(err)
	}
	c, found := s.sentCall("fetch --no-tags origin main")
	if !found || c.timeout != remoteQueryTimeout {
		t.Errorf("fetch ran with timeout %v (found %v), want remoteQueryTimeout %v", c.timeout, found, remoteQueryTimeout)
	}
}

// A handle with its own remote bound fetches under it, so the integration
// tier can drive the stalled-remote path without waiting out the production
// bound.
func TestFetchBranchRunsUnderItsOwnBound(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{"fetch --no-tags origin main": ok("")})
	g := newTestGit(t, s)
	g.remoteBound = 3 * time.Second
	if err := g.FetchBranch("origin", "main"); err != nil {
		t.Fatal(err)
	}
	c, found := s.sentCall("fetch --no-tags origin main")
	if !found || c.timeout != 3*time.Second {
		t.Errorf("fetch ran with timeout %v (found %v), want the handle's 3s", c.timeout, found)
	}
}

// A FetchBranch killed at its bound names the remote and the branch, so the
// caller's message says which fetch stalled, and still matches ErrTimedOut.
func TestFetchBranchTimeoutNamesTheRemote(t *testing.T) {
	t.Parallel()
	g := &Git{workDir: t.TempDir(), exec: func(gitCall) (string, string, error) {
		return "", "", errTimedOut
	}}
	err := g.FetchBranch("origin", "polecat/x")
	if !errors.Is(err, ErrTimedOut) {
		t.Fatalf("FetchBranch error = %v, want one matching ErrTimedOut", err)
	}
	for _, want := range []string{"origin", "polecat/x"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("FetchBranch error %q does not name %q", err, want)
		}
	}
}
