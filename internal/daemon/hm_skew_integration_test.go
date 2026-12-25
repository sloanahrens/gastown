//go:build integration

package daemon

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

// The real-clone cases of the hm-skew check: git runs for real against a local
// origin, so the clone, the fetch, the commit probe and the diff are the ones a
// production reading makes. Only `hm version` is answered from the test, since
// the test has no installed hm to ask.

// hmSkewInstalledAge is how far in the past the fixture dates the installed
// side: past imagePinsFileAge, the age at which the escalation flags a skew.
const hmSkewInstalledAge = imagePinsFileAge + 24*time.Hour

// hmSkewGitIn runs git in dir with a fixed identity and no user or system
// config, and fails the test on error.
func hmSkewGitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return hmSkewGitInAt(t, time.Time{}, dir, args...)
}

// hmSkewGitInAt is hmSkewGitIn with a committer and author time: a zero when
// leaves both to the clock, anything else dates the commit, so a test can put
// the installed commit past the planner's age threshold.
func hmSkewGitInAt(t *testing.T, when time.Time, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=hm-skew", "GIT_AUTHOR_EMAIL=hm-skew@example.invalid",
		"GIT_COMMITTER_NAME=hm-skew", "GIT_COMMITTER_EMAIL=hm-skew@example.invalid",
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
	)
	if !when.IsZero() {
		date := when.Format(time.RFC3339)
		env = append(env, "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	}
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out.String())
	}
	return strings.TrimSpace(out.String())
}

// hmSkewCommit writes path with content in the rig, commits it and returns the
// new commit's full sha.
func hmSkewCommit(t *testing.T, rig, path, content string) string {
	t.Helper()
	return hmSkewCommitAt(t, rig, path, content, time.Time{})
}

// hmSkewCommitAt is hmSkewCommit with a committer and author time: a zero when
// leaves both to the clock.
func hmSkewCommitAt(t *testing.T, rig, path, content string, when time.Time) string {
	t.Helper()
	full := filepath.Join(rig, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	hmSkewGitInAt(t, when, rig, "add", "--", path)
	hmSkewGitInAt(t, when, rig, "commit", "-q", "-m", "change "+path)
	return hmSkewGitIn(t, rig, "rev-parse", "HEAD")
}

// hmSkewRealTown is a town whose hm rig is a real repository with a local
// origin: rig is the rig's worktree, origin the bare repository it pushes main
// to, and the rig's bare repository (hm/.repo.git) carries the same origin url,
// which is where the skew check reads it. The first commit (the installed hm's)
// is returned as base; it is dated past the planner's age threshold, so a tip
// committed now is a skew the escalation flags, while a one-commit lag dated
// now would sit under the threshold and raise nothing.
func hmSkewRealTown(t *testing.T) (town, rig, origin, base string) {
	t.Helper()
	town = t.TempDir()
	origin = filepath.Join(town, "origin.git")
	rig = filepath.Join(town, "hm", "mayor", "rig")
	mkdirs(t, rig)
	hmSkewGitIn(t, rig, "init", "-q", "-b", "main")
	base = hmSkewCommitAt(t, rig, "README.md", "one\n", time.Now().Add(-hmSkewInstalledAge))
	hmSkewGitIn(t, town, "init", "-q", "--bare", origin)
	hmSkewGitIn(t, rig, "remote", "add", "origin", origin)
	hmSkewGitIn(t, rig, "push", "-q", "origin", "main")
	bare := filepath.Join(town, "hm", ".repo.git")
	hmSkewGitIn(t, town, "init", "-q", "--bare", bare)
	hmSkewGitIn(t, bare, "remote", "add", "origin", origin)
	return town, rig, origin, base
}

// hmSkewRealDaemon is a daemon whose installed hm prints the sha *installed
// points at, and whose git calls are real. Its escalations and clears are
// recorded.
func hmSkewRealDaemon(t *testing.T, town string, installed *string) (*Daemon, *notifyfake.Recorder, *bytes.Buffer) {
	t.Helper()
	rec := notifyfake.New()
	var logs bytes.Buffer
	d := &Daemon{
		logger:   log.New(&logs, "", 0),
		config:   &Config{TownRoot: town},
		notifier: rec,
		clock:    newFixedClock(),
		ctx:      t.Context(),
		execCmd: func(cmd *exec.Cmd) ([]byte, []byte, error) {
			if cmd.Args[0] == hmSkewTestPath {
				_, err := io.WriteString(cmd.Stdout, "hm "+*installed+"\n")
				return nil, nil, err
			}
			return runCmdProcess(cmd)
		},
	}
	d.hmSkew.pathFn = func() string { return hmSkewTestPath }
	// The tests read once and expect the escalation: an unfiled skew already
	// seen once.
	d.hmSkew.unfiled = true
	checkout := t.TempDir()
	d.imagePinsEnsureFn = func(context.Context, string, string, string) (string, error) {
		writeHMPins(t, checkout, *installed)
		return checkout, nil
	}
	// The refresh-bead list answers empty, so no check runs a real bd.
	d.imagePinsBeadRunner = func(context.Context, string, []string, []string) ([]byte, []byte, error) {
		return []byte("[]"), nil, nil
	}
	return d, rec, &logs
}

// TestHMSkewRealCloneEscalatesOnACodeChange: an installed hm at the first
// commit, dated past the planner's age threshold, with origin's main moved by a
// commit that changes a code path, escalates once under hm-skew, and the clone
// the monitor made is the job-owned one.
func TestIntegrationHMSkewRealCloneEscalatesOnACodeChange(t *testing.T) {
	t.Parallel()
	town, rig, _, base := hmSkewRealTown(t)
	tip := hmSkewCommit(t, rig, "internal/cli/cmd_query.go", "package cli\n")
	hmSkewGitIn(t, rig, "push", "-q", "origin", "main")
	installed := base
	d, rec, logs := hmSkewRealDaemon(t, town, &installed)

	d.hmSkewOnce()

	if esc := rec.Escalations(); len(esc) != 1 {
		t.Fatalf("escalations = %+v, logs = %q, want one for a code change behind the installed hm", esc, logs.String())
	}
	if got := rec.Escalations()[0].Escalation.Fingerprint; got != hmSkewAlertKey {
		t.Errorf("fingerprint = %q, want %q", got, hmSkewAlertKey)
	}
	if !strings.Contains(rec.Escalations()[0].Escalation.Description+rec.Escalations()[0].Escalation.Reason, tip[:8]) {
		t.Errorf("alert does not name origin's main %s", tip[:8])
	}
	if _, err := os.Stat(filepath.Join(town, hmSkewCloneDir, ".git")); err != nil {
		t.Errorf("the job-owned clone was not made: %v", err)
	}
}

// TestHMSkewRealCloneIgnoresADocsOnlyChange: the same skew over a commit that
// changes only markdown, docs, test files and testdata (none of which a
// //go:embed directive names) escalates nothing.
func TestIntegrationHMSkewRealCloneIgnoresADocsOnlyChange(t *testing.T) {
	t.Parallel()
	town, rig, _, base := hmSkewRealTown(t)
	hmSkewCommit(t, rig, "docs/guide.md", "guide\n")
	hmSkewCommit(t, rig, "README.md", "two\n")
	hmSkewGitIn(t, rig, "push", "-q", "origin", "main")
	installed := base
	d, rec, logs := hmSkewRealDaemon(t, town, &installed)

	d.hmSkewOnce()

	if esc := rec.Escalations(); len(esc) != 0 {
		t.Errorf("escalations = %+v, logs = %q, want none for a docs-only change", esc, logs.String())
	}
}

// TestIntegrationHMSkewRealCloneReadsTheEmbedDirectives: a commit that changes only
// a testdata file is no skew until a //go:embed directive of the hm source names
// that file, read from the real clone by git grep, and then it is one (gt-pcixw3).
// The installed commit is dated past the planner's age threshold, so the rule
// alone decides each row and the lag never does.
func TestIntegrationHMSkewRealCloneReadsTheEmbedDirectives(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		embed string
		skew  bool
	}{
		{"a directive naming something else", "//go:embed schema.sql\nvar schema string\n", false},
		{"a directive naming the changed testdata file", "//go:embed testdata/x.json\nvar fixture string\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, rig, _, _ := hmSkewRealTown(t)
			old := time.Now().Add(-hmSkewInstalledAge)
			hmSkewCommitAt(t, rig, "internal/foo/embed.go", "package foo\n\nimport _ \"embed\"\n\n"+tc.embed, old)
			hmSkewCommitAt(t, rig, "internal/foo/testdata/x.json", "{}\n", old)
			installed := hmSkewGitIn(t, rig, "rev-parse", "HEAD")
			hmSkewCommit(t, rig, "internal/foo/testdata/x.json", "{\"a\":1}\n")
			hmSkewCommit(t, rig, "internal/foo/bar_test.go", "package foo\n")
			hmSkewGitIn(t, rig, "push", "-q", "origin", "main")
			d, rec, logs := hmSkewRealDaemon(t, town, &installed)

			d.hmSkewOnce()

			if got := len(rec.Escalations()) == 1; got != tc.skew {
				t.Errorf("escalated = %t, want %t (escalations %+v, logs %q)", got, tc.skew, rec.Escalations(), logs.String())
			}
		})
	}
}

// TestHMSkewRealCloneFollowsOriginMain: a clone made by one reading judges the
// tip a later reading names. The first reading alarms on a code change, its
// installed commit dated past the planner's age threshold; once the installed hm
// is at the new tip and that tip only changes docs, the next reading clears the
// alert. A clone that never fetched the new tip could not make that clear.
func TestIntegrationHMSkewRealCloneFollowsOriginMain(t *testing.T) {
	t.Parallel()
	town, rig, _, base := hmSkewRealTown(t)
	codeTip := hmSkewCommit(t, rig, "internal/cli/cmd_query.go", "package cli\n")
	hmSkewGitIn(t, rig, "push", "-q", "origin", "main")
	installed := base
	d, rec, logs := hmSkewRealDaemon(t, town, &installed)
	d.hmSkewOnce()

	docsTip := hmSkewCommit(t, rig, "docs/guide.md", "guide\n")
	hmSkewGitIn(t, rig, "push", "-q", "origin", "main")
	installed = codeTip
	d.hmSkewOnce()

	if n := len(rec.Escalations()); n != 1 {
		t.Errorf("escalations = %d, want the one alarm from the first reading", n)
	}
	clears := rec.Clears()
	if len(clears) != 1 || !strings.Contains(strings.Join(clears[0].Fingerprints, " "), hmSkewAlertKey) {
		t.Errorf("clears = %+v, logs = %q, want one clear under %s once origin main %s only changed docs",
			clears, logs.String(), hmSkewAlertKey, docsTip[:8])
	}
}
