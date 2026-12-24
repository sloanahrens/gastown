//go:build integration

package session

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

// TestIntegrationPushOrAcceptRemoteAhead runs the push step against real git: a
// host clone pushes to a local remote, and a sandbox clone may have moved the
// branch on the remote first. The unit tier pins the same decisions against a
// fake; this pins them against the refusal git actually prints.
func TestIntegrationPushOrAcceptRemoteAhead(t *testing.T) {
	t.Parallel()
	t.Run("first push of a new branch is accepted", func(t *testing.T) {
		t.Parallel()
		remote := cloneReplayRemote(t, []string{"main", "b"})
		host := pushReplayHost(t, remote, "main")
		cloneReplayGit(t, host, "checkout", "-q", "-b", "feature")
		cloneReplayGit(t, host, "commit", "-q", "--allow-empty", "-m", "feature")
		if err := pushOrAcceptRemoteAhead(pushReplayGit(host), host, "feature"); err != nil {
			t.Fatalf("first push of a new branch: %v", err)
		}
		if got, want := cloneReplayGit(t, host, "rev-parse", "refs/gt/published/feature"), cloneReplayGit(t, host, "rev-parse", "HEAD"); got != want {
			t.Errorf("published tip = %s, want the host's HEAD %s", got, want)
		}
	})
	t.Run("a remote ahead of the host is accepted", func(t *testing.T) {
		t.Parallel()
		remote := cloneReplayRemote(t, []string{"main", "b"})
		host := pushReplayHost(t, remote, "b")
		pushReplaySandboxCommit(t, remote, "b")
		g := pushReplayGit(host)
		if err := g.Push("origin", "b", false); err == nil || !strings.Contains(err.Error(), "[rejected]") {
			t.Fatalf("setup: a plain push = %v, want git's [rejected] refusal", err)
		}
		if err := pushOrAcceptRemoteAhead(g, host, "b"); err != nil {
			t.Fatalf("remote ahead: %v", err)
		}
		if got, want := cloneReplayGit(t, host, "rev-parse", "refs/gt/published/b"), cloneReplayGit(t, host, "rev-parse", "HEAD"); got != want {
			t.Errorf("published tip = %s, want the host's HEAD %s", got, want)
		}
	})
	t.Run("a diverged remote is refused and left alone", func(t *testing.T) {
		t.Parallel()
		remote := cloneReplayRemote(t, []string{"main", "b"})
		host := pushReplayHost(t, remote, "b")
		// A real change, not an empty commit: git cherry matches empty patches to
		// each other, so an empty host commit would be on origin by patch identity.
		if err := os.WriteFile(filepath.Join(host, "host.txt"), []byte("host work\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cloneReplayGit(t, host, "add", "host.txt")
		cloneReplayGit(t, host, "commit", "-q", "-m", "host work")
		sandboxTip := pushReplaySandboxCommit(t, remote, "b")
		err := pushOrAcceptRemoteAhead(pushReplayGit(host), host, "b")
		if err == nil || !strings.Contains(err.Error(), "[rejected]") {
			t.Fatalf("diverged push = %v, want the push's own [rejected] refusal", err)
		}
		if tip := pushReplayRemoteTip(t, host, "b"); tip != sandboxTip {
			t.Errorf("remote b = %s, want the sandbox's %s: nothing may be forced", tip, sandboxTip)
		}
		if published := cloneReplayGit(t, host, "for-each-ref", "refs/gt/published/b"); published != "" {
			t.Errorf("refs/gt/published/b = %q, want no record for a refused push", published)
		}
	})
	t.Run("a superseded host branch is moved to the remote tip", func(t *testing.T) {
		t.Parallel()
		remote := cloneReplayRemote(t, []string{"main", "b"})
		host := pushReplayHost(t, remote, "b")
		// The host publishes its first build, as the seat's first spawn does.
		commitReplayFile(t, host, "first.txt", "first build\n", "first build")
		first := cloneReplayGit(t, host, "rev-parse", "HEAD")
		if err := pushOrAcceptRemoteAhead(pushReplayGit(host), host, "b"); err != nil {
			t.Fatalf("publishing the first build: %v", err)
		}
		// The restarted seat rebases onto a moved main and reworks the branch,
		// replacing the first build's patch, then pushes it to origin.
		sandbox := pushReplayHost(t, remote, "main")
		commitReplayFile(t, sandbox, "main.txt", "main moved\n", "main moved")
		cloneReplayGit(t, sandbox, "push", "-q", "origin", "main")
		cloneReplayGit(t, sandbox, "checkout", "-q", "b")
		cloneReplayGit(t, sandbox, "rebase", "-q", "main")
		writeReplayFile(t, sandbox, "first.txt", "first build, reworked\n")
		cloneReplayGit(t, sandbox, "commit", "-q", "-a", "--amend", "--no-edit")
		commitReplayFile(t, sandbox, "rework.txt", "rework\n", "rework")
		remoteTip := cloneReplayGit(t, sandbox, "rev-parse", "HEAD")
		cloneReplayGit(t, sandbox, "push", "-q", "--force", "origin", "b")

		if err := pushOrAcceptRemoteAhead(pushReplayGit(host), host, "b"); err != nil {
			t.Fatalf("restart push: %v", err)
		}
		if got := cloneReplayGit(t, host, "rev-parse", "HEAD"); got != remoteTip {
			t.Errorf("host HEAD = %s, want the remote tip %s", got, remoteTip)
		}
		if got := cloneReplayGit(t, host, "rev-parse", "refs/gt/superseded/b/"+first[:12]); got != first {
			t.Errorf("refs/gt/superseded/b/%s = %s, want the first build %s", first[:12], got, first)
		}
		if tip := pushReplayRemoteTip(t, host, "b"); tip != remoteTip {
			t.Errorf("remote b = %s, want the sandbox's %s: the move must not push", tip, remoteTip)
		}
	})
	t.Run("a deleted published branch is recreated by the push and warned", func(t *testing.T) {
		t.Parallel()
		// "b" first, so the remote's HEAD is main: git refuses to delete the branch a
		// remote has checked out (receive.denyDeleteCurrent).
		remote := cloneReplayRemote(t, []string{"b", "main"})
		host := pushReplayHost(t, remote, "b")
		commitReplayFile(t, host, "seat.txt", "seat work\n", "seat work")
		if err := pushOrAcceptRemoteAhead(pushReplayGit(host), host, "b"); err != nil {
			t.Fatalf("first push: %v", err)
		}
		cloneReplayGit(t, host, "push", "-q", "origin", "--delete", "b")
		commitReplayFile(t, host, "restart.txt", "restart work\n", "restart work")
		head := cloneReplayGit(t, host, "rev-parse", "HEAD")
		var warn bytes.Buffer
		if err := pushOrAcceptRemoteAheadTo(pushReplayGit(host), host, "b", &warn); err != nil {
			t.Fatalf("restart push: %v", err)
		}
		if tip := pushReplayRemoteTip(t, host, "b"); tip != head {
			t.Errorf("remote b = %s, want the recreated branch at host head %s", tip, head)
		}
		if w := warn.String(); !strings.Contains(w, "branch b:") || !strings.Contains(w, "recreated the deleted remote branch") || !strings.Contains(w, head[:12]) {
			t.Errorf("warning = %q, want branch b and the recreated head %s named", w, head[:12])
		}
	})
}

// commitReplayFile writes name into dir and commits it, so a replay branch
// carries a real patch: git cherry matches empty patches to each other.
func commitReplayFile(t *testing.T, dir, name, content, msg string) {
	t.Helper()
	writeReplayFile(t, dir, name, content)
	cloneReplayGit(t, dir, "add", name)
	cloneReplayGit(t, dir, "commit", "-q", "-m", msg)
}

// writeReplayFile writes content to name under dir, leaving the index alone.
func writeReplayFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// pushReplayHost clones remote into a fresh host repo and checks out branch.
func pushReplayHost(t *testing.T, remote, branch string) string {
	t.Helper()
	host := filepath.Join(t.TempDir(), "host")
	cloneReplayGit(t, filepath.Dir(host), "clone", "-q", remote, host)
	cloneReplayGit(t, host, "checkout", "-q", branch)
	return host
}

// pushReplaySandboxCommit clones remote as the sandbox does, commits on branch
// and pushes it, leaving the remote's branch ahead of any host clone made
// before. It returns the sandbox's new tip.
func pushReplaySandboxCommit(t *testing.T, remote, branch string) string {
	t.Helper()
	sandbox := pushReplayHost(t, remote, branch)
	cloneReplayGit(t, sandbox, "commit", "-q", "--allow-empty", "-m", "sandbox work")
	cloneReplayGit(t, sandbox, "push", "-q", "origin", branch)
	return cloneReplayGit(t, sandbox, "rev-parse", "HEAD")
}

// pushReplayGit is the push step's view of a host clone: the git dir of the
// clone, with no work tree, as pushToForgejo builds it.
func pushReplayGit(host string) *git.Git {
	return git.NewGitWithDir(filepath.Join(host, ".git"), "")
}

// pushReplayRemoteTip returns the sha the remote holds for branch.
func pushReplayRemoteTip(t *testing.T, host, branch string) string {
	t.Helper()
	fields := strings.Fields(cloneReplayGit(t, host, "ls-remote", "origin", "refs/heads/"+branch))
	if len(fields) == 0 {
		t.Fatalf("remote has no branch %s", branch)
	}
	return fields[0]
}
