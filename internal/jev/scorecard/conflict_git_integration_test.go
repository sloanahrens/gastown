//go:build integration

package scorecard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// fixtureGitEnv is the caller's environment without the GIT_ variables that
// point git at another repository or config. The fixture then reads only its
// own repository, and the user's global and system git config stays out of it.
func fixtureGitEnv(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	return append(env, extra...)
}

// repoGit runs git in a fixture repository, standing in for the bare clone.
type repoGit struct {
	dir string
}

func (g repoGit) Run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", g.dir}, args...)...)
	cmd.Env = fixtureGitEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}

// fixtureRepo makes a repository whose main branch holds one commit per entry,
// each dated at.
func fixtureRepo(t *testing.T, commits []fixtureCommit) string {
	t.Helper()
	dir := t.TempDir()
	git := func(env []string, args ...string) {
		t.Helper()
		full := append([]string{"-C", dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}, args...)
		cmd := exec.Command("git", full...)
		cmd.Env = fixtureGitEnv(env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	git(nil, "init", "-q")
	git(nil, "symbolic-ref", "HEAD", "refs/heads/main")
	for _, c := range commits {
		for path, text := range c.files {
			full := filepath.Join(dir, path)
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		git(nil, "add", "-A")
		date := c.at.Format(time.RFC3339)
		git([]string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}, "commit", "-q", "-m", "fixture")
	}
	return dir
}

// fixtureCommit is one commit of a fixture repository: the files it writes,
// by path, and its date.
type fixtureCommit struct {
	at    time.Time
	files map[string]string
}

// Sync lets repoGit stand in for the submission battery's bare clone, whose
// Sync fetches the branches before the reads.
func (repoGit) Sync(context.Context) error { return nil }

// TestIntegrationConflictLandedFilesReadsARealFork holds the fake repo's diff
// semantics to git's on the case the fake stands in for: a landing record whose
// base advanced past the bead's fork. Real git must list the bead's own file
// alone, a two-dot range over the same commits must list more, and the fake
// repo must return what git returned (gt-9lpp7).
func TestIntegrationConflictLandedFilesReadsARealFork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 10, 21, 10, 0, 0, 0, time.UTC)
	dir := fixtureRepo(t, []fixtureCommit{
		{at: at, files: map[string]string{"base.txt": "base"}},
		{at: at.Add(time.Minute), files: map[string]string{"a.go": "a"}},
	})
	git := repoGit{dir: dir}
	gitWith := func(args ...string) string {
		t.Helper()
		full := append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}, args...)
		out, err := git.Run(ctx, full...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}

	// gt-b forks from the root, before gt-o's commit landed on main, and its
	// own landing record names the tip gt-o left as the base.
	b := gitWith("rev-parse", "HEAD~1")
	landed := gitWith("rev-parse", "HEAD")
	gitWith("checkout", "-q", "-b", "fork", b)
	if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitWith("add", "-A")
	gitWith("commit", "-q", "-m", "gt-b")
	head := gitWith("rev-parse", "HEAD")

	files := func(spec string) map[string]bool {
		t.Helper()
		out, err := git.Run(ctx, "diff", "--name-only", "--no-renames", spec)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		for _, f := range strings.Split(strings.TrimSpace(out), "\n") {
			if f != "" {
				found[f] = true
			}
		}
		return found
	}
	// The fixture only proves anything if the two ranges part company on it.
	if spanned := files(landed + ".." + head); !spanned["a.go"] {
		t.Fatalf("a two-dot range over the fixture = %v, want it to read gt-o's landing backwards", spanned)
	}
	want := map[string]bool{"b.go": true}
	if got := files(landed + "..." + head); !reflect.DeepEqual(got, want) {
		t.Errorf("git's three-dot range = %v, want %v", got, want)
	}

	town := t.TempDir()
	real := newConflictAdapter(town, func() (ConflictRepo, error) { return git, nil })
	realFiles, err := real.landedFiles(ctx, "gt-b", &land.LandingRecord{Base: landed, Head: head})
	if err != nil {
		t.Fatal(err)
	}

	// The same history in the fake the unit tests read.
	fake, sha := linearHistory([]map[string]string{{"base.txt": "base"}, {"a.go": "a"}})
	fakeHead := fake.fork(t, sha[0], map[string]string{"b.go": "b"})
	fakeAdapter := newConflictAdapter(t.TempDir(), func() (ConflictRepo, error) { return fake, nil })
	fakeFiles, err := fakeAdapter.landedFiles(ctx, "gt-b", &land.LandingRecord{Base: sha[1], Head: fakeHead})
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(realFiles, want) {
		t.Errorf("the landing's files = %v, want %v", realFiles, want)
	}
	if !reflect.DeepEqual(fakeFiles, realFiles) {
		t.Errorf("the fake repo reads %v where git reads %v", fakeFiles, realFiles)
	}
}
