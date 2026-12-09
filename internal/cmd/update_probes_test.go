package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// updateProbeRun records each command the probes run and answers with one fixed
// result, so a test can see the exact argv and prove no fetch was issued.
type updateProbeRun struct {
	calls  []string
	output string
	exit   int
	err    error
}

func (f *updateProbeRun) run(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	return f.output, f.exit, f.err
}

// TestUpdateProbeInstalledAndMainSHA: the installed probe answers with the
// build commit and refuses a blank one; the main probe reads the first field
// of the ls-remote line and never runs a fetch.
func TestUpdateProbeInstalledAndMainSHA(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("installed returns the build commit", func(t *testing.T) {
		t.Parallel()
		probes := newUpdateProbes(updateProbeEnv{Commit: func() string { return "abc123def456" }})
		sha, err := probes.InstalledSHA(ctx)
		if err != nil {
			t.Fatalf("installed sha: %v", err)
		}
		if sha != "abc123def456" {
			t.Errorf("installed sha = %q, want the injected commit", sha)
		}
	})

	t.Run("installed refuses an empty commit", func(t *testing.T) {
		t.Parallel()
		probes := newUpdateProbes(updateProbeEnv{Commit: func() string { return "" }})
		if _, err := probes.InstalledSHA(ctx); err == nil {
			t.Error("an empty installed commit reported no error")
		}
	})

	t.Run("main parses the first field of the first line", func(t *testing.T) {
		t.Parallel()
		run := &updateProbeRun{output: "deadbeefdeadbeef\trefs/heads/main\n"}
		probes := newUpdateProbes(updateProbeEnv{TownRoot: "/town", Run: run.run})

		sha, err := probes.MainSHA(ctx)
		if err != nil {
			t.Fatalf("main sha: %v", err)
		}
		if sha != "deadbeefdeadbeef" {
			t.Errorf("main sha = %q, want the first field", sha)
		}
		want := "git --git-dir /town/gastown/.repo.git ls-remote origin refs/heads/main"
		if len(run.calls) != 1 || run.calls[0] != want {
			t.Errorf("ran %v, want [%q]", run.calls, want)
		}
		for _, call := range run.calls {
			if strings.Contains(call, "fetch") {
				t.Errorf("the main probe ran a fetch: %q", call)
			}
		}
	})

	t.Run("main refuses a failed ls-remote", func(t *testing.T) {
		t.Parallel()
		run := &updateProbeRun{exit: 2}
		probes := newUpdateProbes(updateProbeEnv{TownRoot: "/town", Run: run.run})
		if _, err := probes.MainSHA(ctx); err == nil {
			t.Error("a nonzero ls-remote exit reported no error")
		}
	})

	t.Run("main refuses empty output", func(t *testing.T) {
		t.Parallel()
		run := &updateProbeRun{output: "\n"}
		probes := newUpdateProbes(updateProbeEnv{TownRoot: "/town", Run: run.run})
		if _, err := probes.MainSHA(ctx); err == nil {
			t.Error("empty ls-remote output reported no error")
		}
	})

	t.Run("main refuses a run error", func(t *testing.T) {
		t.Parallel()
		run := &updateProbeRun{err: errors.New("git is not installed")}
		probes := newUpdateProbes(updateProbeEnv{TownRoot: "/town", Run: run.run})
		if _, err := probes.MainSHA(ctx); err == nil {
			t.Error("a git run error reported no error")
		}
	})
}

// TestUpdateProbeImagePublished: docker exit 0 is published, exit 1 is not, and
// any other exit or run error is an error; the image tag carries the first nine
// characters of the commit.
func TestUpdateProbeImagePublished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const sha = "0123456789abcdef0123456789abcdef01234567"

	t.Run("exit 0 is published", func(t *testing.T) {
		t.Parallel()
		run := &updateProbeRun{exit: 0}
		probes := newUpdateProbes(updateProbeEnv{Run: run.run})

		published, err := probes.ImagePublished(ctx, sha)
		if err != nil {
			t.Fatalf("image published: %v", err)
		}
		if !published {
			t.Error("docker exit 0 reported not published")
		}
		want := "docker image inspect gastown-polecat:" + sha[:9]
		if len(run.calls) != 1 || run.calls[0] != want {
			t.Errorf("ran %v, want [%q]", run.calls, want)
		}
	})

	t.Run("exit 1 is not published", func(t *testing.T) {
		t.Parallel()
		probes := newUpdateProbes(updateProbeEnv{Run: (&updateProbeRun{exit: 1}).run})
		published, err := probes.ImagePublished(ctx, sha)
		if err != nil {
			t.Fatalf("image published: %v", err)
		}
		if published {
			t.Error("docker exit 1 reported published")
		}
	})

	t.Run("any other exit is an error", func(t *testing.T) {
		t.Parallel()
		probes := newUpdateProbes(updateProbeEnv{Run: (&updateProbeRun{exit: 2}).run})
		if _, err := probes.ImagePublished(ctx, sha); err == nil {
			t.Error("docker exit 2 reported a verdict with no error")
		}
	})

	t.Run("a run error is an error", func(t *testing.T) {
		t.Parallel()
		probes := newUpdateProbes(updateProbeEnv{Run: (&updateProbeRun{err: errors.New("docker is not installed")}).run})
		if _, err := probes.ImagePublished(ctx, sha); err == nil {
			t.Error("a docker run error reported a verdict with no error")
		}
	})

	t.Run("a short sha is used whole", func(t *testing.T) {
		t.Parallel()
		run := &updateProbeRun{exit: 0}
		probes := newUpdateProbes(updateProbeEnv{Run: run.run})

		if _, err := probes.ImagePublished(ctx, "abc"); err != nil {
			t.Fatalf("image published: %v", err)
		}
		want := "docker image inspect gastown-polecat:abc"
		if len(run.calls) != 1 || run.calls[0] != want {
			t.Errorf("ran %v, want [%q]", run.calls, want)
		}
	})
}
