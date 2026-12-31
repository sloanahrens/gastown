package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/events"
	gtgit "github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/git/gitfake"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

func TestGitIdentityEnv_NothingToAddWhenPresent(t *testing.T) {
	t.Parallel()
	base := []string{"HOME=/tmp/fake-home", "USER=fakeuser", "LOGNAME=fakeuser", "SSH_AUTH_SOCK=/tmp/fake-agent.sock"}
	noLookup := func() (*user.User, error) {
		t.Error("identity looked up although HOME, USER and LOGNAME were all set")
		return nil, errors.New("unexpected lookup")
	}
	if got := gitIdentityEnvFrom(base, noLookup); len(got) != 0 {
		t.Errorf("added %q; want nothing when the identity is all there", got)
	}
}

func TestGitIdentityEnv_RecoversMissingIdentity(t *testing.T) {
	t.Parallel()
	// A daemon child that lost USER/LOGNAME (the gh#zt1w failure mode). An
	// empty "USER=" counts as present, so the keys are absent, not empty.
	base := []string{"HOME=/tmp/fake-home", "PATH=/usr/bin"}
	current := func() (*user.User, error) {
		return &user.User{Username: "recovered", HomeDir: "/home/recovered"}, nil
	}
	got := gitIdentityEnvFrom(base, current)
	if want := []string{"USER=recovered", "LOGNAME=recovered"}; !slices.Equal(got, want) {
		t.Errorf("added %q, want %q (HOME was already set)", got, want)
	}
}

func TestGitIdentityEnv_LookupFailureAddsNothing(t *testing.T) {
	t.Parallel()
	got := gitIdentityEnvFrom([]string{"PATH=/usr/bin"}, func() (*user.User, error) {
		return nil, errors.New("no user exists for uid 501")
	})
	if len(got) != 0 {
		t.Errorf("added %q when the lookup failed; want nothing", got)
	}
}

// TestBackupGitDefaultsToRealGit is the wiring guard for backupGitAt's nil
// path: a *git.Git on the repository. The identity and deadline it carries
// are exercised on real git by the integration tier's backup tests.
func TestBackupGitDefaultsToRealGit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if g, ok := (&Daemon{}).backupGitAt(dir, time.Minute).(*gtgit.Git); !ok || g.WorkDir() != dir {
		t.Fatalf("backupGitAt = %T; want a *git.Git on %s", (&Daemon{}).backupGitAt(dir, time.Minute), dir)
	}
}

func TestEnsureGitRepoInitialized_CreatesMissingRepo(t *testing.T) {
	t.Parallel()
	d, f := backupTestDaemon(t)
	gitRepo := filepath.Join(t.TempDir(), "nested", "git")

	if _, err := os.Stat(gitRepo); !os.IsNotExist(err) {
		t.Fatalf("expected %s not to exist yet", gitRepo)
	}
	if err := d.ensureGitRepoInitialized(gitRepo); err != nil {
		t.Fatalf("ensureGitRepoInitialized: %v", err)
	}
	if _, err := os.Stat(filepath.Join(gitRepo, ".git")); err != nil {
		t.Fatalf("expected %s/.git to exist after init: %v", gitRepo, err)
	}
	if branch := f.Open(gitRepo).DefaultBranch(); branch != "main" {
		t.Errorf("new repository's branch = %q, want main", branch)
	}
}

func TestEnsureGitRepoInitialized_NoOpOnExistingRepo(t *testing.T) {
	t.Parallel()
	d, f := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	head, err := f.Open(gitRepo).Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}

	if err := d.ensureGitRepoInitialized(gitRepo); err != nil {
		t.Fatalf("ensureGitRepoInitialized on existing repo: %v", err)
	}
	if headAfter, err := f.Open(gitRepo).Rev("HEAD"); err != nil || headAfter != head {
		t.Errorf("existing repo history changed: before %q, after %q (%v)", head, headAfter, err)
	}
}

func TestEnsureJsonlGitRepoInitialized_SetsBackupConfigOnFreshRepo(t *testing.T) {
	t.Parallel()
	d, f := backupTestDaemon(t)
	gitRepo := t.TempDir()

	if err := d.ensureGitRepoInitialized(gitRepo); err != nil {
		t.Fatalf("ensureGitRepoInitialized: %v", err)
	}
	if got := gitConfigGet(t, f, gitRepo, "http.postBuffer"); got != gitPostBufferBytes {
		t.Errorf("http.postBuffer = %q, want %q", got, gitPostBufferBytes)
	}
	for key, want := range map[string]string{"gc.auto": "0", "maintenance.auto": "false"} {
		if got := gitConfigGet(t, f, gitRepo, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestEnsureJsonlGitRepoInitialized_SetsBackupConfigOnExistingRepo(t *testing.T) {
	t.Parallel()
	// Regression for gt-kxa1: a repo initialized before this fix (or with the
	// config lost some other way) must also get covered, not just fresh inits.
	d, f := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)

	if err := d.ensureGitRepoInitialized(gitRepo); err != nil {
		t.Fatalf("ensureGitRepoInitialized on existing repo: %v", err)
	}
	if got := gitConfigGet(t, f, gitRepo, "http.postBuffer"); got != gitPostBufferBytes {
		t.Errorf("http.postBuffer = %q, want %q", got, gitPostBufferBytes)
	}
	for key, want := range map[string]string{"gc.auto": "0", "maintenance.auto": "false"} {
		if got := gitConfigGet(t, f, gitRepo, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

// failingConfigSetGit fails writes of one config key.
type failingConfigSetGit struct {
	daemonGit
	key string
}

func (g failingConfigSetGit) ConfigSet(key, value string) error {
	if key == g.key {
		return errors.New("config write failed")
	}
	return g.daemonGit.ConfigSet(key, value)
}

func TestJsonlBackupGitConfig_SetFailureNamesKey(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"gc.auto", "maintenance.auto"} {
		d, f := backupTestDaemon(t)
		d.openGitFn = func(dir string) daemonGit {
			return failingConfigSetGit{f.Open(dir).(daemonGit), key}
		}
		if err := d.ensureGitRepoInitialized(t.TempDir()); err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("%s: ensureGitRepoInitialized = %v, want the key named", key, err)
		}
	}
}

func gitConfigGet(t *testing.T, f *gitfake.Fake, gitRepo, key string) string {
	t.Helper()
	v, err := f.Open(gitRepo).(gitfake.WorkTree).ConfigGet(key)
	if err != nil {
		t.Fatalf("config --get %s: %v", key, err)
	}
	return v
}

func TestIsPostBufferPushError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		errMsg string
		want   bool
	}{
		{
			name:   "github chunked-POST rejection",
			errMsg: "git push: error: RPC failed; HTTP 400 curl 22 The requested URL returned error: 400",
			want:   true,
		},
		{
			name:   "bare curl 22 without HTTP 400 substring",
			errMsg: "git push: curl 22 error sending request",
			want:   true,
		},
		{
			name:   "unrelated auth failure",
			errMsg: "git push: fatal: Authentication failed for 'https://github.com/...'",
			want:   false,
		},
		{
			name:   "unrelated network timeout",
			errMsg: "git push: context deadline exceeded",
			want:   false,
		},
		{
			name:   "empty error",
			errMsg: "",
			want:   false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isPostBufferPushError(tt.errMsg); got != tt.want {
				t.Errorf("isPostBufferPushError(%q) = %v, want %v", tt.errMsg, got, tt.want)
			}
		})
	}
}

func TestPostBufferHint_NamesCauseAndFix(t *testing.T) {
	t.Parallel()
	hint := postBufferHint("2.9 MiB")
	if !contains(hint, "http.postBuffer") {
		t.Errorf("hint should name http.postBuffer, got: %s", hint)
	}
	if !contains(hint, "2.9 MiB") {
		t.Errorf("hint should include the pack size when known, got: %s", hint)
	}
}

func TestPostBufferHint_OkWithoutPackSize(t *testing.T) {
	t.Parallel()
	hint := postBufferHint("")
	if !contains(hint, "http.postBuffer") {
		t.Errorf("hint should still name http.postBuffer with no pack size, got: %s", hint)
	}
}

func TestCommitAndPushJsonlBackup_NoRemoteIsError(t *testing.T) {
	t.Parallel()
	// Regression for gt-kme: a JSONL backup repo with commits but no configured
	// remote used to be reported as a silent success ("skipping push"), even
	// though the data never left the machine. It must now be a hard error so
	// the daemon's consecutive-failure escalation fires.
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)

	dbDir := filepath.Join(gitRepo, "testdb")
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatal(err)
	}
	writeNLines(t, filepath.Join(dbDir, "issues.jsonl"), 5)

	err := d.commitAndPushJsonlBackup(gitRepo, []string{"testdb"}, map[string]int{"testdb": 5}, nil, nil)
	if err == nil {
		t.Fatal("expected an error when no remote is configured, got nil")
	}
	if !contains(err.Error(), "remote") {
		t.Errorf("expected error to mention the missing remote, got: %v", err)
	}

	// The commit itself should still have happened locally.
	if subject := backupSubjects(t, d, gitRepo)[0]; !contains(subject, "backup") {
		t.Errorf("expected a local backup commit despite the push failure, got %q", subject)
	}
}

func TestDiscoverJsonlBackupDatabases(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()

	makeDbDir := func(name string) {
		if err := os.MkdirAll(filepath.Join(dataDir, name, ".dolt"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	makeDbDir("gt")
	makeDbDir("hq")
	makeDbDir("testdb_scratch") // excluded: test prefix
	makeDbDir("doctest_foo")    // excluded: test prefix
	if err := os.MkdirAll(filepath.Join(dataDir, ".doltcfg"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "not-a-db"), 0755); err != nil {
		t.Fatal(err) // no .dolt subdir — should be excluded
	}
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}

	got := discoverJsonlBackupDatabases(dataDir)
	want := []string{"gt", "hq"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got %v, want %v", got, want)
			break
		}
	}
}

func TestDiscoverJsonlBackupDatabases_MissingDataDir(t *testing.T) {
	t.Parallel()
	got := discoverJsonlBackupDatabases(filepath.Join(t.TempDir(), "does-not-exist"))
	if got != nil {
		t.Errorf("expected nil for missing data dir, got %v", got)
	}
}

func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if eq := strings.IndexByte(kv, '='); eq > 0 {
			m[kv[:eq]] = kv[eq+1:]
		}
	}
	return m
}

func TestIsTestPollution(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		record   map[string]interface{}
		expected bool
	}{
		{
			name:     "normal issue",
			record:   map[string]interface{}{"id": "gt-abc1", "title": "Fix login bug"},
			expected: false,
		},
		{
			name:     "title starts with Test Issue",
			record:   map[string]interface{}{"id": "gt-xyz2", "title": "Test Issue for validation"},
			expected: true,
		},
		{
			name:     "title starts with test issue lowercase",
			record:   map[string]interface{}{"id": "gt-xyz2", "title": "test issue for validation"},
			expected: true,
		},
		{
			name:     "short test id bd-1",
			record:   map[string]interface{}{"id": "bd-1", "title": "Something"},
			expected: true,
		},
		{
			name:     "short test id bd-99",
			record:   map[string]interface{}{"id": "bd-99", "title": "Something"},
			expected: true,
		},
		{
			name:     "test-style id bd-abc12",
			record:   map[string]interface{}{"id": "bd-abc12", "title": "Something"},
			expected: true,
		},
		{
			name:     "testdb prefix id",
			record:   map[string]interface{}{"id": "testdb_foo", "title": "Something"},
			expected: true,
		},
		{
			name:     "beads_t prefix id",
			record:   map[string]interface{}{"id": "beads_t123", "title": "Something"},
			expected: true,
		},
		{
			name:     "beads_pt prefix id",
			record:   map[string]interface{}{"id": "beads_pt456", "title": "Something"},
			expected: true,
		},
		{
			name:     "doctest prefix id",
			record:   map[string]interface{}{"id": "doctest_foo", "title": "Something"},
			expected: true,
		},
		{
			name:     "title starts with test_",
			record:   map[string]interface{}{"id": "gt-ok1", "title": "test_something"},
			expected: true,
		},
		{
			name:     "real title test_artifact_formats with prose",
			record:   map[string]interface{}{"id": "gt-slug1", "title": "test_artifact_formats: the cell-limit sheet test builds 10,000 cells"},
			expected: false,
		},
		{
			name:     "real title test_write_route_roles with prose",
			record:   map[string]interface{}{"id": "gt-slug2", "title": "test_write_route_roles rows share one app"},
			expected: false,
		},
		{
			name:     "real bead titled test the pager",
			record:   map[string]interface{}{"id": "gt-ok1", "title": "test the pager"},
			expected: false,
		},
		{
			name:     "real bead titled Test coverage for X",
			record:   map[string]interface{}{"id": "gt-ok2", "title": "Test coverage for the hook dispatcher"},
			expected: false,
		},
		{
			name:     "generated test issue title",
			record:   map[string]interface{}{"id": "gt-ok3", "title": "Test issue 3"},
			expected: true,
		},
		{
			name:     "normal id with test in middle",
			record:   map[string]interface{}{"id": "gt-test1", "title": "Normal title"},
			expected: false,
		},
		{
			name:     "longer legitimate id bd-abcde12",
			record:   map[string]interface{}{"id": "bd-abcde12", "title": "Something"},
			expected: true,
		},
		{
			name:     "legitimate bd id bd-abcdef",
			record:   map[string]interface{}{"id": "bd-abcdef", "title": "Something"},
			expected: false,
		},
		{
			name:     "wisp id mentioned in title of normal bead",
			record:   map[string]interface{}{"id": "gt-nzlr1", "title": "Follow-up (om major on gt-wisp-abc)"},
			expected: false,
		},
		{
			name:     "wisp id",
			record:   map[string]interface{}{"id": "gt-wisp-abc", "title": "Something"},
			expected: true,
		},
		{
			name:     "lowercase usage prefix is a real bead",
			record:   map[string]interface{}{"id": "hq-6f2nz", "title": "usage: Headroom reports the percent"},
			expected: false,
		},
		{
			name:     "--help mentioned in a real title",
			record:   map[string]interface{}{"id": "gt-hlp1", "title": "--help claims gh pr create is blocked"},
			expected: false,
		},
		{
			name:     "Usage: CLI help output",
			record:   map[string]interface{}{"id": "gt-use1", "title": "Usage: bd create"},
			expected: true,
		},
		{
			name:     "bare --help title",
			record:   map[string]interface{}{"id": "gt-hlp2", "title": "--help"},
			expected: true,
		},
		{
			name:     "empty record",
			record:   map[string]interface{}{},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isTestPollution(tt.record)
			if got != tt.expected {
				t.Errorf("isTestPollution(%v) = %v, want %v", tt.record, got, tt.expected)
			}
		})
	}
}

func TestFilterTestPollution(t *testing.T) {
	t.Parallel()
	// Build JSONL with mix of good and bad records.
	good1, _ := json.Marshal(map[string]interface{}{"id": "gt-abc1", "title": "Fix bug"})
	good2, _ := json.Marshal(map[string]interface{}{"id": "gt-def2", "title": "Add feature"})
	bad1, _ := json.Marshal(map[string]interface{}{"id": "bd-1", "title": "test thing"})
	bad2, _ := json.Marshal(map[string]interface{}{"id": "gt-xyz3", "title": "Test Issue 42"})

	input := string(good1) + "\n" + string(bad1) + "\n" + string(good2) + "\n" + string(bad2) + "\n"

	filtered, removed, err := filterTestPollutionStream(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if removed != 2 {
		t.Errorf("expected 2 removed, got %d", removed)
	}

	// Verify only good records remain.
	lines := splitNonEmpty(string(filtered))
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines after filter, got %d: %v", len(lines), lines)
	}

	// Verify the good records are preserved.
	for _, line := range lines {
		var rec map[string]interface{}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("failed to parse filtered line: %v", err)
		}
		if isTestPollution(rec) {
			t.Errorf("test pollution record survived filtering: %v", rec)
		}
	}
}

func TestFilterTestPollution_NoRemoval(t *testing.T) {
	t.Parallel()
	good1, _ := json.Marshal(map[string]interface{}{"id": "gt-abc1", "title": "Fix bug"})
	good2, _ := json.Marshal(map[string]interface{}{"id": "gt-def2", "title": "Add feature"})
	input := string(good1) + "\n" + string(good2) + "\n"

	filtered, removed, err := filterTestPollutionStream(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if removed != 0 {
		t.Errorf("expected 0 removed, got %d", removed)
	}

	lines := splitNonEmpty(string(filtered))
	if len(lines) != 2 {
		t.Errorf("expected 2 lines, got %d", len(lines))
	}
}

func TestFilterTestPollution_EmptyInput(t *testing.T) {
	t.Parallel()
	filtered, removed, err := filterTestPollutionStream(strings.NewReader(""))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if removed != 0 {
		t.Errorf("expected 0 removed, got %d", removed)
	}
	if len(filtered) != 0 {
		t.Errorf("expected empty output, got %q", filtered)
	}
}

// longLineIssuesJSONL is an export with a 2 MiB line in the middle, one
// pollution record before it, and real records on either side. A 1 MiB scanner
// cap stops at the long line, so the records after it are dropped and — because
// a pollution record was removed — the truncated buffer is written back over
// the export.
func longLineIssuesJSONL() (content string, records []string) {
	records = []string{
		`{"id":"gt-aaa1","title":"First real bead"}`,
		`{"id":"gt-bbb2","title":"Second real bead"}`,
		`{"id":"gt-ddd4","title":"Long notes bead","description":"` + strings.Repeat("x", 2*1024*1024) + `"}`,
		`{"id":"gt-eee5","title":"Last real bead"}`,
	}
	polluted := `{"id":"gt-ccc3","title":"test_something"}`

	lines := []string{records[0], records[1], polluted, records[2], records[3]}
	return strings.Join(lines, "\n") + "\n", records
}

func TestFilterTestPollution_LongLineKeepsEveryOtherRecord(t *testing.T) {
	t.Parallel()
	input, records := longLineIssuesJSONL()

	filtered, removed, err := filterTestPollutionStream(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}
	lines := splitNonEmpty(string(filtered))
	if len(lines) != len(records) {
		t.Fatalf("kept %d records, want %d — a record after the long line was dropped", len(lines), len(records))
	}
	for _, want := range records {
		if !slices.Contains(lines, want) {
			t.Errorf("record missing after filtering: %.60s", want)
		}
	}
}

// errAfterReader yields data, then a hard read error — a read that fails
// mid-stream is not end of input.
type errAfterReader struct {
	data []byte
	err  error
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

func TestFilterTestPollutionStream_ReadErrorIsReported(t *testing.T) {
	t.Parallel()
	readErr := errors.New("input/output error")
	r := &errAfterReader{
		data: []byte(`{"id":"gt-aaa1","title":"First real bead"}` + "\n"),
		err:  readErr,
	}

	filtered, _, err := filterTestPollutionStream(r)
	if !errors.Is(err, readErr) {
		t.Fatalf("err = %v, want %v — a read error must not read as end of input", err, readErr)
	}
	if filtered != nil {
		t.Errorf("filtered = %q, want nil: a partial read is not a whole-file result", filtered)
	}
}

func TestApplyPollutionFilter_LongLineKeepsEveryOtherRecord(t *testing.T) {
	t.Parallel()
	repo := filepath.Join(t.TempDir(), "backup")
	issuesPath := filepath.Join(repo, "gt", "issues.jsonl")
	if err := os.MkdirAll(filepath.Dir(issuesPath), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	input, records := longLineIssuesJSONL()
	if err := os.WriteFile(issuesPath, []byte(input), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	d := &Daemon{logger: log.New(io.Discard, "", 0)}
	if got := d.applyPollutionFilter(repo, []string{"gt"}); got["gt"] != 1 || len(got) != 1 {
		t.Errorf("applyPollutionFilter = %v, want only gt=1", got)
	}

	data, err := os.ReadFile(issuesPath)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	lines := splitNonEmpty(string(data))
	if len(lines) != len(records) {
		t.Fatalf("file has %d records, want %d — the export was truncated", len(lines), len(records))
	}
	for _, want := range records {
		if !slices.Contains(lines, want) {
			t.Errorf("record missing from the rewritten export: %.60s", want)
		}
	}
}

func TestApplyPollutionFilter_ReadErrorLeavesFileUntouched(t *testing.T) {
	t.Parallel()
	repo := filepath.Join(t.TempDir(), "backup")
	issuesPath := filepath.Join(repo, "gt", "issues.jsonl")
	// A directory where the file belongs: open succeeds and the first read
	// fails, which is the mid-stream read error the filter must report rather
	// than mistake for end of input.
	if err := os.MkdirAll(issuesPath, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	sentinel := filepath.Join(issuesPath, "keep")
	if err := os.WriteFile(sentinel, []byte("untouched"), 0644); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}

	var logs strings.Builder
	d := &Daemon{logger: log.New(&logs, "", 0)}
	if got := d.applyPollutionFilter(repo, []string{"gt"}); len(got) != 0 {
		t.Errorf("applyPollutionFilter = %v, want nothing removed on a read error", got)
	}
	if !strings.Contains(logs.String(), "issues.jsonl left untouched") {
		t.Errorf("read error was not reported; log = %q", logs.String())
	}
	fi, err := os.Stat(issuesPath)
	if err != nil || !fi.IsDir() {
		t.Fatalf("issues.jsonl was replaced on a read error (stat err=%v)", err)
	}
	if b, err := os.ReadFile(sentinel); err != nil || string(b) != "untouched" {
		t.Errorf("content under issues.jsonl changed: %q (err=%v)", b, err)
	}
}

func TestApplyPollutionFilter_MissingExportSkipsQuietly(t *testing.T) {
	t.Parallel()
	repo := filepath.Join(t.TempDir(), "backup")

	var logs strings.Builder
	d := &Daemon{logger: log.New(&logs, "", 0)}
	if got := d.applyPollutionFilter(repo, []string{"gt"}); len(got) != 0 {
		t.Errorf("applyPollutionFilter = %v, want nothing removed", got)
	}
	if logs.Len() != 0 {
		t.Errorf("a database with no export logged: %q", logs.String())
	}
}

// pollutionFilterLog runs applyPollutionFilter over lines as one gt issues
// export, requires every line dropped, and returns the log.
func pollutionFilterLog(t *testing.T, lines []string) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "backup")
	if err := os.MkdirAll(filepath.Join(repo, "gt"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "gt", "issues.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	var logs strings.Builder
	d := &Daemon{logger: log.New(&logs, "", 0)}
	if got := d.applyPollutionFilter(repo, []string{"gt"}); got["gt"] != len(lines) {
		t.Fatalf("applyPollutionFilter = %v, want gt=%d", got, len(lines))
	}
	return logs.String()
}

// The log names up to maxPollutionIDsLogged dropped ids, "(no id)" for an id-less record, and no title.
func TestPollutionFilterNamesWhatItDrops(t *testing.T) {
	t.Parallel()
	polluted := func(id string) string {
		return `{"id":"` + id + `","title":"Test issue TITLE-MARKER"}`
	}
	var many []string
	for i := 1; i <= 25; i++ {
		many = append(many, polluted(fmt.Sprintf("gt-p%02d", i)))
	}
	two := pollutionFilterLog(t, many[:2])
	capped := pollutionFilterLog(t, many)
	noID := pollutionFilterLog(t, []string{`{"title":"Test issue TITLE-MARKER"}`})

	if !strings.Contains(two, `"gt-p01", "gt-p02"`) {
		t.Errorf("log does not name both dropped ids: %q", two)
	}
	if n := strings.Count(capped, `"gt-p`); n != maxPollutionIDsLogged || !strings.Contains(capped, `"gt-p20", and 5 more`) {
		t.Errorf("log names %d ids, want %d then \"and 5 more\": %q", n, maxPollutionIDsLogged, capped)
	}
	if !strings.Contains(noID, `"(no id)"`) {
		t.Errorf("record with no string id is not named (no id): %q", noID)
	}
	if all := two + capped + noID; strings.Contains(all, "TITLE-MARKER") {
		t.Errorf("a dropped record's title reached the log: %q", all)
	}
}

// The log names an empty id as "", a 64-byte id whole, and cuts a longer id to
// its first maxPollutionIDBytes bytes followed by "...".
func TestPollutionFilterBoundsAndKeepsEveryID(t *testing.T) {
	t.Parallel()
	polluted := func(id string) string {
		return `{"id":"` + id + `","title":"Test issue 1"}`
	}
	empty := pollutionFilterLog(t, []string{polluted("")})
	exact := pollutionFilterLog(t, []string{polluted(strings.Repeat("a", 64))})
	long := pollutionFilterLog(t, []string{polluted(strings.Repeat("b", 200))})

	if !strings.Contains(empty, `dropped ""`) {
		t.Errorf("record with id \"\" is not logged as \"\": %q", empty)
	}
	if !strings.Contains(exact, `"`+strings.Repeat("a", 64)+`"`) || strings.Contains(exact, "...") {
		t.Errorf("64-byte id is not logged whole: %q", exact)
	}
	if !strings.Contains(long, `"`+strings.Repeat("b", 64)+`..."`) || strings.Contains(long, strings.Repeat("b", 65)) {
		t.Errorf("200-byte id is not cut to 64 bytes and \"...\": %q", long)
	}
}

// The per-shard loop keeps filtering the shards it can read: a shard that fails
// is named and the others still lose their pollution, so one unreadable file
// does not quietly disable the filter for the whole export.
func TestApplyPollutionFilter_OneUnreadableShardStillFiltersTheRest(t *testing.T) {
	t.Parallel()
	repo := filepath.Join(t.TempDir(), "backup")
	dbDir := filepath.Join(repo, "gt")
	// Shard 1 cannot be read — a directory where the file belongs — so only
	// shard 2 is filtered.
	if err := os.MkdirAll(filepath.Join(dbDir, "issues.jsonl"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	good := `{"id":"gt-aaa1","title":"First real bead"}`
	polluted := `{"id":"gt-bbb2","title":"Test issue 7"}`
	second := filepath.Join(dbDir, "issues.2.jsonl")
	if err := os.WriteFile(second, []byte(good+"\n"+polluted+"\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	var logs strings.Builder
	d := &Daemon{logger: log.New(&logs, "", 0)}
	removed := d.applyPollutionFilter(repo, []string{"gt"})
	if removed["gt"] != 1 || len(removed) != 1 {
		t.Errorf("applyPollutionFilter = %v, want only gt=1, from the shard it could read", removed)
	}
	if !strings.Contains(logs.String(), "issues.jsonl left untouched") {
		t.Errorf("the unreadable shard was not named; log = %q", logs.String())
	}
	data, err := os.ReadFile(second)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(data) != good+"\n" {
		t.Errorf("issues.2.jsonl = %q, want only the real record", data)
	}
}

// A shard the post-scrub check cannot read, and a database whose export it
// cannot find, leave the export unverified instead of reading as clean: the
// caller passes the databases this cycle exported, so nothing to read is the
// export missing rather than a database that never had one.
func TestVerifyNoPollution_UnreadableShardIsAnError(t *testing.T) {
	t.Parallel()
	repo := filepath.Join(t.TempDir(), "backup")
	if err := os.MkdirAll(filepath.Join(repo, "gt", "issues.2.jsonl"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	d := &Daemon{logger: log.New(io.Discard, "", 0)}

	if got, err := d.verifyNoPollution(repo, []string{"gt"}); err == nil || got != 0 || !strings.Contains(err.Error(), "issues.2.jsonl") {
		t.Errorf("verifyNoPollution = (%d, %v), want an error naming the shard it could not read", got, err)
	}
	if got, err := d.verifyNoPollution(repo, []string{"missing"}); err == nil || got != 0 {
		t.Errorf("verifyNoPollution = (%d, %v), want an error for a database with no export", got, err)
	}
	// A directory with no issues shard in it is no export either.
	if err := os.MkdirAll(filepath.Join(repo, "empty"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if got, err := d.verifyNoPollution(repo, []string{"empty"}); err == nil || got != 0 {
		t.Errorf("verifyNoPollution = (%d, %v), want an error for a database with no issues shard", got, err)
	}
}

// A removed count above the export's total cannot come from one export; the
// recount reports it and leaves the count alone rather than clamp it.
func TestRecountAfterFilter_RejectsRemovedAboveTotal(t *testing.T) {
	t.Parallel()
	counts := map[string]int{"gt": 7}
	if err := recountAfterFilter(counts, map[string]int{"gt": 8}); err == nil {
		t.Fatal("recountAfterFilter returned nil error for more records removed than exported")
	}
	if counts["gt"] != 7 {
		t.Errorf("counts[gt] = %d, want the untouched 7", counts["gt"])
	}
}

// A rejected removal leaves every count as it arrived, not just its own. The
// recount used to adjust each database as it reached it, so which counts a
// rejected tick had already changed came down to map order — the counts it
// returned were neither the old ones nor the new ones.
func TestRecountAfterFilter_RejectsWithoutAdjustingAnyCount(t *testing.T) {
	t.Parallel()
	counts := map[string]int{"hq": 100, "gt": 50, "longeye": 20, "beads": 8, "other": 9}
	// hq's removal is fine on its own; "beads" could not have come from one
	// export. Map order still decides which is reached first, so a wider map
	// makes the partly adjusted result near-certain under the old loop rather
	// than a coin flip — the assertion is on the whole map because that is the
	// state the caller is left holding.
	removed := map[string]int{"hq": 1, "gt": 2, "longeye": 3, "other": 4, "beads": 9}
	if err := recountAfterFilter(counts, removed); err == nil {
		t.Fatal("recountAfterFilter returned nil error for more records removed than exported")
	}
	want := map[string]int{"hq": 100, "gt": 50, "longeye": 20, "beads": 8, "other": 9}
	if !maps.Equal(counts, want) {
		t.Errorf("counts = %v, want %v — a rejected recount must leave every count alone", counts, want)
	}
}

// TestRecountAfterFilterKeepsCountMetric is the gt-tx0ia regression: counts[db]
// is the exportDatabaseToJsonl total (issues plus the supplemental tables), and
// the recount must stay on that metric. It used to overwrite the count with the
// issues.jsonl line count, so a filter tick committed a different number than a
// clean tick over the same data.
func TestRecountAfterFilterKeepsCountMetric(t *testing.T) {
	t.Parallel()
	// hq: 30 issue lines (one filtered) + 70 supplemental rows = 100 exported
	// before the filter. gt had nothing filtered and keeps its count, as does a
	// database the filter never saw.
	counts := map[string]int{"hq": 100, "gt": 50, "other": 9}
	if err := recountAfterFilter(counts, map[string]int{"hq": 1}); err != nil {
		t.Fatalf("recountAfterFilter: %v", err)
	}
	want := map[string]int{"hq": 99, "gt": 50, "other": 9}
	if !maps.Equal(counts, want) {
		t.Errorf("counts = %v, want %v — the unfiltered total minus the removed issue lines", counts, want)
	}
}

// TestJSONLSupplementalExportBudget pins the supplemental bound to one shared
// budget per database rather than a timeout per table: six tables at five
// minutes each held a database for half an hour, well past a 15-minute tick.
func TestJSONLSupplementalExportBudget(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	if got := d.jsonlSupplementalExportBudget(); got != jsonlSupplementalExportTimeout {
		t.Errorf("default budget = %s, want %s", got, jsonlSupplementalExportTimeout)
	}
	if jsonlSupplementalExportTimeout <= jsonlExportTimeout {
		t.Errorf("supplemental budget = %s, want more than the issues bound %s for the largest table (events)",
			jsonlSupplementalExportTimeout, jsonlExportTimeout)
	}
	if jsonlSupplementalExportTimeout >= defaultJsonlGitBackupInterval {
		t.Errorf("supplemental budget = %s, want a bounded value well inside the %s tick",
			jsonlSupplementalExportTimeout, defaultJsonlGitBackupInterval)
	}
	d.jsonlSupplementalTimeout = time.Minute
	if got := d.jsonlSupplementalExportBudget(); got != time.Minute {
		t.Errorf("budget with an override = %s, want the test's 1m", got)
	}
}

func TestRunJSONLExport_DeadlineKillNamesTableAndTimeout(t *testing.T) {
	t.Parallel()
	// A run that fails under an expired deadline is the mid-run kill: the run
	// returns an error and ctx.Err() reports DeadlineExceeded. The run is a
	// stand-in, so the test needs no dolt binary.
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	timeout := jsonlSupplementalExportTimeout
	cmd := jsonlExportCommand(ctx, false, "", 0, "", "", "select 1", t.TempDir())
	killed := func(c *exec.Cmd) error {
		_, _ = c.Stderr.Write([]byte("table locked\n"))
		// exec.CommandContext reports the context's error for a run its
		// deadline killed.
		return ctx.Err()
	}

	_, err := runJSONLExportWith(ctx, killed, cmd, "events", timeout)
	if err == nil {
		t.Fatal("runJSONLExport returned nil for a killed run")
	}
	for _, want := range []string{"events", "5m0s", "timeout", "table locked"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %q does not wrap the deadline cause", err)
	}
}

// A run that succeeds hands back its stdout and no error.
func TestRunJSONLExportReturnsStdoutOfASuccessfulRun(t *testing.T) {
	t.Parallel()
	cmd := jsonlExportCommand(context.Background(), false, "", 0, "", "", "select 1", t.TempDir())
	ok := func(c *exec.Cmd) error {
		_, _ = c.Stdout.Write([]byte("{\"rows\":[]}"))
		return nil
	}
	out, err := runJSONLExportWith(context.Background(), ok, cmd, "events", jsonlSupplementalExportTimeout)
	if err != nil || string(out) != "{\"rows\":[]}" {
		t.Fatalf("runJSONLExportWith = %q, %v; want the run's stdout and no error", out, err)
	}
}

func TestJSONLExportFailure(t *testing.T) {
	t.Parallel()
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	cause := errors.New("signal: killed")

	tests := []struct {
		name       string
		ctx        context.Context
		stderr     string
		wantAll    []string
		wantAbsent string
	}{
		{"deadline kill names table and timeout", expired, "", []string{"events", "5m0s", "signal: killed"}, ""},
		{"deadline kill keeps stderr", expired, " table locked\n", []string{"5m0s", "signal: killed", "table locked"}, ""},
		{"plain failure keeps stderr, no timeout blame", context.Background(), "table locked\n", []string{"signal: killed", "table locked"}, "timeout"},
		{"plain failure without stderr is the bare error", context.Background(), "", []string{"signal: killed"}, "timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := jsonlExportFailure(tt.ctx, cause, tt.stderr, "events", jsonlSupplementalExportTimeout)
			for _, want := range tt.wantAll {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if tt.wantAbsent != "" && strings.Contains(err.Error(), tt.wantAbsent) {
				t.Errorf("error %q contains %q", err, tt.wantAbsent)
			}
			if !errors.Is(err, cause) {
				t.Errorf("error %q does not wrap the cause", err)
			}
		})
	}
}

func TestJSONLExportCommand_PasswordIsNotInArgv(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t-dolt-password"

	cmd := jsonlExportCommand(context.Background(), true, "127.0.0.1", 3307, "root", secret, "SELECT 1", t.TempDir())

	for _, arg := range cmd.Args {
		if arg == secret {
			t.Fatalf("password appears in argv: %v", cmd.Args)
		}
	}
	if slices.Contains(cmd.Args, "-p") {
		t.Errorf("argv still passes -p: %v", cmd.Args)
	}
	if got := envValue(cmd.Env, "DOLT_CLI_PASSWORD"); got != secret {
		t.Errorf("DOLT_CLI_PASSWORD = %q, want the configured password", got)
	}
	entries := 0
	for _, e := range cmd.Env {
		if strings.HasPrefix(e, "DOLT_CLI_PASSWORD=") {
			entries++
		}
	}
	if entries != 1 {
		t.Errorf("DOLT_CLI_PASSWORD appears %d times in the child env, want exactly 1", entries)
	}
}

// An enabled manager names the server the export reads, whatever the town says.
func TestJSONLDoltTargetUsesManagerWhenEnabled(t *testing.T) {
	t.Parallel()
	manager := &DoltServerManager{config: &DoltServerConfig{
		Enabled:  true,
		Host:     "manager.dolt.internal",
		Port:     4406,
		User:     "daemon",
		Password: "manager-secret",
	}}
	town := &doltserver.Config{Host: "town.dolt.internal", Port: 3307, User: "town", Password: "town-secret"}

	useServer, host, port, user, password := jsonlDoltTarget(manager, town)

	if !useServer {
		t.Fatal("jsonlDoltTarget with an enabled manager = embedded mode, want the manager's server")
	}
	if host != "manager.dolt.internal" || port != 4406 || user != "daemon" || password != "manager-secret" {
		t.Errorf("jsonlDoltTarget = (%q, %d, %q, %q), want the manager's (host, port, user, password)",
			host, port, user, password)
	}
}

// With no manager, a town endpoint is the server the export reads: reading the
// data files under a server whose locks the process can see fails there.
func TestJSONLDoltTargetUsesTownEndpointWithoutManager(t *testing.T) {
	t.Parallel()
	const townPort = 3307
	tests := []struct {
		name                           string
		host, user, password           string
		wantHost, wantUser, wantPasswd string
	}{
		{"the town names a container host", "dolt.container.internal", "backup", "town-secret",
			"dolt.container.internal", "backup", "town-secret"},
		{"the town names a port and no host or user", "", "", "",
			"127.0.0.1", "root", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := &doltserver.Config{Host: tt.host, Port: townPort, User: tt.user, Password: tt.password}

			useServer, host, port, user, password := jsonlDoltTarget(nil, town)

			if !useServer {
				t.Fatal("jsonlDoltTarget with a town endpoint = embedded mode, want the town's server")
			}
			if host != tt.wantHost || port != townPort || user != tt.wantUser || password != tt.wantPasswd {
				t.Errorf("jsonlDoltTarget = (%q, %d, %q, %q), want (%q, %d, %q, %q)",
					host, port, user, password, tt.wantHost, townPort, tt.wantUser, tt.wantPasswd)
			}
		})
	}
}

// With neither a manager nor a town endpoint there is no server to read
// through, so the export keeps its embedded fallback.
func TestJSONLDoltTargetEmbeddedWhenTownNamesNoEndpoint(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		town *doltserver.Config
	}{
		{"no town config", nil},
		{"a town that names a host but no port", &doltserver.Config{Host: "dolt.container.internal"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			useServer, host, port, user, password := jsonlDoltTarget(nil, tt.town)

			if useServer {
				t.Errorf("jsonlDoltTarget = server %q:%d (user %q), want embedded mode", host, port, user)
			}
			if port != 0 || user != "" || password != "" {
				t.Errorf("jsonlDoltTarget in embedded mode = (%q, %d, %q, %q), want no target values",
					host, port, user, password)
			}
		})
	}
}

// Whichever target jsonlDoltTarget chooses, the command it builds keeps the
// password out of argv.
func TestJSONLExportCommandNeverPutsThePasswordInArgv(t *testing.T) {
	t.Parallel()
	const managerSecret = "m4nager-password"
	const townSecret = "t0wn-password"
	tests := []struct {
		name   string
		target func() (bool, string, int, string, string)
		secret string
	}{
		{"the manager's target", func() (bool, string, int, string, string) {
			return jsonlDoltTarget(&DoltServerManager{config: &DoltServerConfig{
				Enabled: true, Port: 4406, Password: managerSecret,
			}}, nil)
		}, managerSecret},
		{"the town's target", func() (bool, string, int, string, string) {
			return jsonlDoltTarget(nil, &doltserver.Config{Port: 3307, Password: townSecret})
		}, townSecret},
		{"no endpoint", func() (bool, string, int, string, string) {
			return jsonlDoltTarget(nil, nil)
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			useServer, host, port, user, password := tt.target()
			cmd := jsonlExportCommand(context.Background(), useServer, host, port, user, password, "SELECT 1", t.TempDir())

			for _, arg := range cmd.Args {
				if tt.secret != "" && strings.Contains(arg, tt.secret) {
					t.Fatalf("password appears in argv: %v", cmd.Args)
				}
			}
			if slices.Contains(cmd.Args, "-p") {
				t.Errorf("argv still passes -p: %v", cmd.Args)
			}
			if got := envValue(cmd.Env, "DOLT_CLI_PASSWORD"); got != tt.secret {
				t.Errorf("DOLT_CLI_PASSWORD = %q, want %q from the chosen target", got, tt.secret)
			}
		})
	}
}

// jsonlExportTestDaemon is a daemon whose town config the test writes, with the
// export's process run replaced by run.
func jsonlExportTestDaemon(t *testing.T, doltJSON string, run func(context.Context, *exec.Cmd, string, time.Duration) ([]byte, error)) *Daemon {
	t.Helper()
	d := &Daemon{logger: log.New(io.Discard, "", 0), config: &Config{TownRoot: t.TempDir()}}
	if err := os.MkdirAll(filepath.Join(d.config.TownRoot, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTownJSON(t, d, doltJSON)
	d.jsonlExportRunFn = run
	return d
}

// The export reads the town's own endpoint per export: a town with no daemon
// manager still names the Dolt the backup must read in mayor/town.json, and
// deleting that read takes the export back to the data files.
func TestExportTableToJsonlUsesTheTownEndpoint(t *testing.T) {
	t.Parallel()
	const (
		host = "dolt.backup.internal"
		port = 5507
	)
	var got *exec.Cmd
	d := jsonlExportTestDaemon(t, `{"host":"`+host+`","port":`+strconv.Itoa(port)+`}`,
		func(_ context.Context, cmd *exec.Cmd, _ string, _ time.Duration) ([]byte, error) {
			got = cmd
			return []byte(`{"rows":[]}`), nil
		})

	if _, err := d.exportTableToJsonl(d.resolveJsonlTarget(), "issues", beadsql.BackupTable("testdb", "issues"), t.TempDir(), t.TempDir(), time.Minute); err != nil {
		t.Fatalf("exportTableToJsonl: %v", err)
	}
	if got == nil {
		t.Fatal("the export ran no command")
	}
	for _, want := range [][]string{{"--host", host}, {"--port", strconv.Itoa(port)}} {
		i := slices.Index(got.Args, want[0])
		if i < 0 || i+1 >= len(got.Args) || got.Args[i+1] != want[1] {
			t.Fatalf("argv = %v, want %s %s from the town's config", got.Args, want[0], want[1])
		}
	}
	if !slices.Contains(got.Env, "DOLT_CLI_PASSWORD=") {
		t.Errorf("export environment carries no DOLT_CLI_PASSWORD")
	}
}

// A town whose dolt.external_container is set but unusable must refuse the
// export: doltserver says a caller never reads it as unset and picks a target
// of its own.
func TestExportTableToJsonlRefusesUnusableTownDoltConfig(t *testing.T) {
	t.Parallel()
	d := jsonlExportTestDaemon(t, `{"port":5507,"external_container":"gt dolt"}`,
		func(context.Context, *exec.Cmd, string, time.Duration) ([]byte, error) {
			t.Error("the export ran a command for a town whose dolt config it cannot read")
			return nil, nil
		})

	_, err := d.exportTableToJsonl(d.resolveJsonlTarget(), "issues", beadsql.BackupTable("testdb", "issues"), t.TempDir(), t.TempDir(), time.Minute)

	if err == nil {
		t.Fatal("exportTableToJsonl accepted an unusable dolt.external_container")
	}
	if !strings.Contains(err.Error(), "dolt.external_container") {
		t.Errorf("error %q does not name the unusable field", err)
	}
}

// A server-backed export that fails is not retried against the data files:
// reading Dolt's on-disk state can lag its commits, which is the export the
// town's endpoint exists to avoid. The cycle keeps the stale file and reports
// the failure.
func TestExportTableToJsonlFailsWithoutEmbeddedFallback(t *testing.T) {
	t.Parallel()
	serverErr := errors.New("dolt server unreachable")
	calls := 0
	d := jsonlExportTestDaemon(t, `{"host":"dolt.backup.internal","port":5507}`,
		func(context.Context, *exec.Cmd, string, time.Duration) ([]byte, error) {
			calls++
			return nil, serverErr
		})

	_, err := d.exportTableToJsonl(d.resolveJsonlTarget(), "issues", beadsql.BackupTable("testdb", "issues"), t.TempDir(), t.TempDir(), time.Minute)

	if !errors.Is(err, serverErr) {
		t.Fatalf("exportTableToJsonl error = %v, want the server's %v", err, serverErr)
	}
	if calls != 1 {
		t.Errorf("the export ran %d commands, want one attempt and no embedded fallback", calls)
	}
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			return strings.TrimPrefix(e, prefix)
		}
	}
	return ""
}

func TestSpikeThreshold(t *testing.T) {
	t.Parallel()
	// nil config → default
	if got := spikeThreshold(nil); got != defaultSpikeThreshold {
		t.Errorf("expected %v, got %v", defaultSpikeThreshold, got)
	}

	// nil SpikeThreshold → default
	config := &JsonlGitBackupConfig{}
	if got := spikeThreshold(config); got != defaultSpikeThreshold {
		t.Errorf("expected %v, got %v", defaultSpikeThreshold, got)
	}

	// custom threshold
	threshold := 0.10
	config.SpikeThreshold = &threshold
	if got := spikeThreshold(config); got != 0.10 {
		t.Errorf("expected 0.10, got %v", got)
	}

	// invalid threshold (> 1.0) → default
	invalid := 1.5
	config.SpikeThreshold = &invalid
	if got := spikeThreshold(config); got != defaultSpikeThreshold {
		t.Errorf("expected default for invalid threshold, got %v", got)
	}

	// zero threshold → default
	zero := 0.0
	config.SpikeThreshold = &zero
	if got := spikeThreshold(config); got != defaultSpikeThreshold {
		t.Errorf("expected default for zero threshold, got %v", got)
	}
}

func TestFormatSpikeReport(t *testing.T) {
	t.Parallel()
	spikes := []spikeInfo{
		{DB: "prod_beads", File: "prod_beads/issues.jsonl", Previous: 100, Current: 150, Delta: 0.50,
			Baseline: "prod_beads: 100 (HEAD), 90 (HEAD~1)"},
		{DB: "dev_beads", File: "dev_beads/issues.jsonl", Previous: 200, Current: 50, Delta: 0.75,
			Baseline: "dev_beads: 200 (cached)"},
	}
	report := formatSpikeReport(spikes)
	if report == "" {
		t.Fatal("expected non-empty report")
	}
	// Verify it mentions both databases.
	if got := report; !contains(got, "prod_beads") || !contains(got, "dev_beads") {
		t.Errorf("report should mention both databases: %s", got)
	}
	if !contains(report, "JUMP") {
		t.Errorf("report should mention JUMP for increase: %s", report)
	}
	if !contains(report, "DROP") {
		t.Errorf("report should mention DROP for decrease: %s", report)
	}
	// Both counts' sources must be named, so a reviewer can tell where the
	// previous level came from without re-deriving the baseline (gt-tj-he).
	for _, want := range []string{
		"previous 100 from prod_beads: 100 (HEAD), 90 (HEAD~1)",
		"current  150 from prod_beads/issues.jsonl",
		"previous 200 from dev_beads: 200 (cached)",
		"prod_beads/issues.jsonl",
	} {
		if !contains(report, want) {
			t.Errorf("report missing %q: %s", want, report)
		}
	}
}

// noFloor and noGrowthCap judge every jump: the threshold tests below use
// baselines far under defaultSpikeFloor on purpose, so they pass the documented
// zero values rather than the defaults (0 is valid: "judges every jump").
const (
	noFloor     = 0
	noGrowthCap = 0
)

func TestVerifyExportCounts_NoBaselineFailsLoud(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	// Commits exist but none carry per-database counts, and there is no cache —
	// history this detector cannot read. verifyExportCounts must fail loud
	// instead of silently treating the export as a first export (gt-tj-he).
	// (A repo with NO commits at all is a different case: see
	// TestVerifyExportCounts_FreshRepoBootstraps.)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)

	_, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 100}, 0.20, noFloor, noGrowthCap)
	if err == nil {
		t.Fatal("expected error when no spike baseline can be computed, got nil")
	}
	if !errors.Is(err, errNoSpikeBaseline) {
		t.Errorf("expected errNoSpikeBaseline, got %v", err)
	}
}

func TestRecomputeSpikeBaseline_FreshRepoBootstraps(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	// A freshly initialized backup repo has no commits at all (what
	// ensureGitRepoInitialized leaves behind: `git init`, no seed commit).
	// There is no level to compare against and no spike is possible without
	// one, so this is a bootstrap — not errNoSpikeBaseline, which would halt
	// the first run and thereby prevent the very commit that seeds history
	// (gt-tj-he).
	gitRepo := t.TempDir()
	initEmptyGitRepo(t, d, gitRepo)

	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if !errors.Is(err, errSpikeBaselineBootstrap) {
		t.Fatalf("expected errSpikeBaselineBootstrap, got sb=%+v err=%v", sb, err)
	}
}

func TestVerifyExportCounts_FreshRepoBootstraps(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	// First run on a fresh town must not be blocked: with no baseline, halting
	// leaves the patrol permanently inert (no baseline → no commit → never a
	// baseline). The run proceeds and its commit seeds the next run's baseline.
	gitRepo := t.TempDir()
	initEmptyGitRepo(t, d, gitRepo)

	spikes, err := d.verifyExportCounts(gitRepo, []string{"hq"}, map[string]int{"hq": 1271}, 0.50, spikeFloor(nil), spikeGrowthCap(nil))
	if err != nil {
		t.Fatalf("fresh repo must bootstrap, got error: %v", err)
	}
	if len(spikes) != 0 {
		t.Fatalf("expected no spikes on the first run, got %v", spikes)
	}

	// The run commits (that is what bootstrapping unblocks), and the next run
	// derives its baseline from that commit.
	os.MkdirAll(filepath.Join(gitRepo, "hq"), 0755)
	commitBackup(t, d, gitRepo, "hq", 1271)

	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n, ok := spikeBaselineCount(sb, "hq"); !ok || n != 1271 {
		t.Errorf("baseline after the bootstrap commit = %d (ok=%v), want 1271", n, ok)
	}
}

func TestRecomputeSpikeBaseline_CommitHistoryOutranksWarmCache(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	// Steady state: recompute rewrites the cache every tick, so it is warm on
	// essentially every run while history carries the newest commit. A cached
	// level must never shadow a committed one — an earlier revision seeded the
	// cache at age 0 and appended the commit entry beside it, so the stale
	// cached level won the sort and the baseline sat one cycle behind forever
	// (gt-tj-he).
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "hq"), 0755)
	commitBackup(t, d, gitRepo, "hq", 1266)
	commitBackup(t, d, gitRepo, "hq", 1271)

	// Cache as written by the previous run, i.e. before the 1271 commit landed.
	stale := &spikeBaseline{
		Window:   defaultSpikeBaselineWindow,
		Computed: time.Now().Format(time.RFC3339),
		Counts: map[string][]spikeCommit{
			"hq": {{Db: "hq", N: 1266, Age: 0, Source: spikeSourceCommit, Version: countMetricVersion}},
		},
	}
	if err := saveSpikeBaselineHistory(gitRepo, stale); err != nil {
		t.Fatalf("save cache: %v", err)
	}

	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n, ok := spikeBaselineCount(sb, "hq"); !ok || n != 1271 {
		t.Fatalf("baseline = %d (ok=%v), want the committed 1271, not the cached 1266", n, ok)
	}
	entries := sb.Counts["hq"]
	if len(entries) != 2 {
		t.Fatalf("expected both commits in the window, got %d entries: %+v", len(entries), entries)
	}
	for _, e := range entries {
		if e.Source == spikeSourceCache {
			t.Errorf("a readable commit history must contribute no cached entries, got %+v", e)
		}
	}
}

// TestVerifyExportCounts_ZeroBaselineGrowth: a database whose committed level
// is 0 has no ratio to divide by — |current-0|/0 is +Inf, which beat every
// threshold — and since a halted tick commits nothing, the level stayed 0, so
// every later run halted on the same non-measurement and the database could
// never back up at all. Growth is measured against the small-change
// floor instead: finite, and a bulk load into an empty database still halts for
// an operator to accept.
func TestVerifyExportCounts_ZeroBaselineGrowth(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
	commitBackup(t, d, gitRepo, "testdb", 0)

	spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 25}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 1 {
		t.Fatalf("0 → 25 = %+v, want one spike: growth past the floor from empty is the bulk load an operator confirms", spikes)
	}
	if math.IsInf(spikes[0].Delta, 0) || math.IsNaN(spikes[0].Delta) {
		t.Errorf("delta = %v; a zero baseline must not divide to a non-finite ratio", spikes[0].Delta)
	}
	if spikes[0].Previous != 0 || spikes[0].Current != 25 {
		t.Errorf("spike = %+v, want 0 → 25", spikes[0])
	}

	// Below the floor the same growth is an ordinary small change, so a database
	// that fills a few records at a time backs up unattended.
	spikes, err = d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 15}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 0 {
		t.Errorf("0 → 15 = %+v, want no spike below the small-change floor", spikes)
	}

	// Once a level is committed the guard measures as usual again.
	commitBackup(t, d, gitRepo, "testdb", 25)
	spikes, err = d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 120}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 1 || spikes[0].Previous != 25 || spikes[0].Current != 120 {
		t.Errorf("25 → 120 = %+v, want one spike measured against 25", spikes)
	}
}

// TestVerifyExportCounts_SpikeFloor is gt-5tpas2: the floor gates jumps only. A
// jump is judged when its baseline holds at least spike_floor records. 21 -> 43
// and 500 -> 1024 are the same 104.8% increase; only the second is a spike,
// because its baseline reaches the 500-record floor. A jump under the floor is
// still judged once it adds more than the growth cap (2000 records). A drop is
// judged at any baseline, so a database that loses its records halts whatever
// its size, and a zero baseline keeps its own absolute-growth guard.
func TestVerifyExportCounts_SpikeFloor(t *testing.T) {
	t.Parallel()
	const floor = defaultSpikeFloor
	tests := []struct {
		name      string
		prev      int
		current   int
		wantSpike bool
	}{
		{name: "21 to 43 under the floor", prev: 21, current: 43, wantSpike: false},
		{name: "500 to 1024 at the floor, same ratio", prev: 500, current: 1024, wantSpike: true},
		{name: "600 to 1300 over the floor", prev: 600, current: 1300, wantSpike: true},
		{name: "400 to 800, jump under the floor", prev: 400, current: 800, wantSpike: false},
		{name: "400 to 2400, under the floor, growth at the cap", prev: 400, current: 2400, wantSpike: false},
		{name: "400 to 2401, under the floor, growth past the cap", prev: 400, current: 2401, wantSpike: true},
		{name: "600 to 100, drop from a large baseline", prev: 600, current: 100, wantSpike: true},
		{name: "400 to 50, drop from under the floor", prev: 400, current: 50, wantSpike: true},
		{name: "15 to 0, drop to zero from under the floor", prev: 15, current: 0, wantSpike: true},
		{name: "0 to 25, zero baseline is exempt", prev: 0, current: 25, wantSpike: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _ := backupTestDaemon(t)
			gitRepo := t.TempDir()
			initGitRepo(t, d, gitRepo)
			os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
			commitBackup(t, d, gitRepo, "testdb", tt.prev)

			spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": tt.current}, defaultSpikeThreshold, floor, defaultSpikeGrowthCap)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tt.wantSpike {
				if len(spikes) != 0 {
					t.Fatalf("%d -> %d = %+v, want no spike under the %d-record floor", tt.prev, tt.current, spikes, floor)
				}
				return
			}
			if len(spikes) != 1 {
				t.Fatalf("%d -> %d = %+v, want one spike", tt.prev, tt.current, spikes)
			}
			if spikes[0].Previous != tt.prev || spikes[0].Current != tt.current {
				t.Errorf("spike = %+v, want %d -> %d", spikes[0], tt.prev, tt.current)
			}
		})
	}
}

// TestSpikeFloor covers the config read: unset and invalid read as the default,
// zero judges every change.
func TestSpikeFloor(t *testing.T) {
	t.Parallel()
	if got := spikeFloor(nil); got != defaultSpikeFloor {
		t.Errorf("spikeFloor(nil) = %d, want %d", got, defaultSpikeFloor)
	}
	negative, zero, configured := -1, 0, 250
	for _, tt := range []struct {
		name string
		cfg  *JsonlGitBackupConfig
		want int
	}{
		{name: "unset", cfg: &JsonlGitBackupConfig{}, want: defaultSpikeFloor},
		{name: "negative", cfg: &JsonlGitBackupConfig{SpikeFloor: &negative}, want: defaultSpikeFloor},
		{name: "zero", cfg: &JsonlGitBackupConfig{SpikeFloor: &zero}, want: 0},
		{name: "configured", cfg: &JsonlGitBackupConfig{SpikeFloor: &configured}, want: 250},
	} {
		if got := spikeFloor(tt.cfg); got != tt.want {
			t.Errorf("%s: spikeFloor = %d, want %d", tt.name, got, tt.want)
		}
	}
}

// TestVerifyExportCounts_DropBelowTenthAlwaysHalts is gt-5tpas2: a drop to under
// a tenth of its baseline halts at any baseline size, whatever the threshold. The
// 95% and 100% thresholds would pass a 90% drop on the ratio alone, so those rows
// show the near-zero rule is what halts them.
func TestVerifyExportCounts_DropBelowTenthAlwaysHalts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		prev      int
		current   int
		threshold float64
	}{
		{name: "5 to 0 at the default threshold", prev: 5, current: 0, threshold: defaultSpikeThreshold},
		{name: "50 to 4 at the default threshold", prev: 50, current: 4, threshold: defaultSpikeThreshold},
		{name: "5000 to 499 at a 95% threshold", prev: 5000, current: 499, threshold: 0.95},
		{name: "5000 to 0 at a 100% threshold", prev: 5000, current: 0, threshold: 1.0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _ := backupTestDaemon(t)
			gitRepo := t.TempDir()
			initGitRepo(t, d, gitRepo)
			os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
			commitBackup(t, d, gitRepo, "testdb", tt.prev)

			spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": tt.current}, tt.threshold, defaultSpikeFloor, defaultSpikeGrowthCap)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(spikes) != 1 {
				t.Fatalf("%d -> %d at threshold %.2f = %+v, want one spike", tt.prev, tt.current, tt.threshold, spikes)
			}
		})
	}
}

// TestSpikeGrowthCap covers the config read: unset and invalid read as the
// default, zero judges every under-floor jump.
func TestSpikeGrowthCap(t *testing.T) {
	t.Parallel()
	if got := spikeGrowthCap(nil); got != defaultSpikeGrowthCap {
		t.Errorf("spikeGrowthCap(nil) = %d, want %d", got, defaultSpikeGrowthCap)
	}
	negative, zero, configured := -1, 0, 300
	for _, tt := range []struct {
		name string
		cfg  *JsonlGitBackupConfig
		want int
	}{
		{name: "unset", cfg: &JsonlGitBackupConfig{}, want: defaultSpikeGrowthCap},
		{name: "negative", cfg: &JsonlGitBackupConfig{SpikeGrowthCap: &negative}, want: defaultSpikeGrowthCap},
		{name: "zero", cfg: &JsonlGitBackupConfig{SpikeGrowthCap: &zero}, want: 0},
		{name: "configured", cfg: &JsonlGitBackupConfig{SpikeGrowthCap: &configured}, want: 300},
	} {
		if got := spikeGrowthCap(tt.cfg); got != tt.want {
			t.Errorf("%s: spikeGrowthCap = %d, want %d", tt.name, got, tt.want)
		}
	}
}

// acceptHintSubject returns the commit subject a halt escalation tells the
// operator to land.
func acceptHintSubject(t *testing.T, reason string) string {
	t.Helper()
	_, rest, ok := strings.Cut(reason, "-m ")
	if !ok {
		t.Fatalf("the halt escalation names no commit to land:\n%s", reason)
	}
	subject, err := strconv.Unquote(strings.TrimSpace(rest))
	if err != nil {
		t.Fatalf("the named commit subject is not a quoted string (%v): %q", err, rest)
	}
	return subject
}

// TestSyncJsonlGitBackupZeroBaselineGrowthHaltsWithTheAcceptPath: what a halt
// names must be a subject the baseline parser reads, or accepting the export is
// a command that leaves the patrol halted — the failure gt-ttqq8 is about. The
// escalation carries the counts this run measured, under the metric the writer
// itself records, so landing it is the level the next tick compares against.
func TestSyncJsonlGitBackupZeroBaselineGrowthHaltsWithTheAcceptPath(t *testing.T) {
	t.Parallel()
	lines := 25
	var logs strings.Builder
	d, rec, gitRepo := metricChangeDaemon(t, seedSubjectPrefix+"hq=0", &lines, &logs)

	d.syncJsonlGitBackup()

	open := rec.OpenEscalations(alertKeyJSONLSpike)
	if len(open) != 1 {
		t.Fatalf("open spike escalations = %+v, want one", open)
	}
	subject := acceptHintSubject(t, open[0].Reason)
	if got := parseCommitCounts(subject)["hq"]; got != 25 {
		t.Errorf("the accept subject %q names hq=%d, want the level this run measured (25)", subject, got)
	}
	if v := parseCommitVersion(subject); v != countMetricVersion {
		t.Errorf("the accept subject %q reads as metric version %d, want %d", subject, v, countMetricVersion)
	}
	if subjects := backupSubjects(t, d, gitRepo); len(subjects) != 1 {
		t.Errorf("a halted tick committed: %q", subjects)
	}
}

func TestVerifyExportCounts_FirstExport(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	// History exists for db1, but db2 is being exported for the first time:
	// it is absent from the baseline window and must be skipped, not spiked.
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "db1"), 0755)
	commitBackup(t, d, gitRepo, "db1", 100)

	spikes, err := d.verifyExportCounts(gitRepo, []string{"db2"}, map[string]int{"db2": 100}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 0 {
		t.Errorf("expected no spikes on first export of a new db, got %v", spikes)
	}
}

func TestVerifyExportCounts_WithinThreshold(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
	commitBackup(t, d, gitRepo, "testdb", 100)

	// 130 records = 30% increase. With 0.20 threshold and 2x asymmetric
	// multiplier for increases, effective threshold is 0.40, so 30% is fine.
	spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 130}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 0 {
		t.Errorf("expected no spikes for 30%% increase (effective threshold 40%%), got %v", spikes)
	}
}

func TestVerifyExportCounts_ExceedsThreshold(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
	commitBackup(t, d, gitRepo, "testdb", 100)

	// 200 records = 100% jump. Even with 2x asymmetric multiplier (effective
	// threshold 0.40), 100% exceeds it.
	spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 200}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 1 {
		t.Fatalf("expected 1 spike, got %d", len(spikes))
	}
	if spikes[0].DB != "testdb" {
		t.Errorf("expected spike for testdb, got %s", spikes[0].DB)
	}
	if spikes[0].Previous != 100 || spikes[0].Current != 200 {
		t.Errorf("expected 100→200, got %d→%d", spikes[0].Previous, spikes[0].Current)
	}
}

func TestVerifyExportCounts_Drop(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
	commitBackup(t, d, gitRepo, "testdb", 100)

	// 60 records = 40% drop. Drops use the base threshold (no 2x multiplier)
	// because losing data is more suspicious than gaining it.
	spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 60}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 1 {
		t.Fatalf("expected 1 spike for drop, got %d", len(spikes))
	}
	if spikes[0].Delta < 0.3 {
		t.Errorf("expected delta > 0.3, got %f", spikes[0].Delta)
	}
}

func TestVerifyExportCounts_SmallAbsoluteChangeIgnored(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
	commitBackup(t, d, gitRepo, "testdb", 10)

	// 5 records = 50% drop, but only 5 records absolute change.
	// Below minAbsoluteDelta (20), so should NOT spike.
	spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 5}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 0 {
		t.Errorf("expected no spikes for small absolute change (<20 records), got %v", spikes)
	}
}

// TestVerifyExportCounts_NearZeroDropIsJudged is gt-5tpas2: the small-change
// guard never excuses a drop that keeps under a tenth of its baseline, even
// when the baseline is under minAbsoluteDelta. 19 -> 1 keeps 5% and is judged;
// 19 -> 2 keeps just over a tenth and stays under the small-change guard.
func TestVerifyExportCounts_NearZeroDropIsJudged(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		prev      int
		current   int
		wantSpike bool
	}{
		{name: "19 to 1, keeps under a tenth", prev: 19, current: 1, wantSpike: true},
		{name: "19 to 2, keeps a tenth, small change", prev: 19, current: 2, wantSpike: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _ := backupTestDaemon(t)
			gitRepo := t.TempDir()
			initGitRepo(t, d, gitRepo)
			os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
			commitBackup(t, d, gitRepo, "testdb", tt.prev)

			spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": tt.current}, defaultSpikeThreshold, 0, 0)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tt.wantSpike {
				if len(spikes) != 0 {
					t.Fatalf("%d -> %d = %+v, want no spike under the small-change guard", tt.prev, tt.current, spikes)
				}
				return
			}
			if len(spikes) != 1 {
				t.Fatalf("%d -> %d = %+v, want one spike", tt.prev, tt.current, spikes)
			}
			if spikes[0].Previous != tt.prev || spikes[0].Current != tt.current {
				t.Errorf("spike = %+v, want %d -> %d", spikes[0], tt.prev, tt.current)
			}
		})
	}
}

func TestVerifyExportCounts_AsymmetricThreshold(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
	commitBackup(t, d, gitRepo, "testdb", 100)

	// 70 records = 30% drop at 0.20 threshold → should spike (drops use base threshold)
	spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 70}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 1 {
		t.Fatalf("expected 1 spike for 30%% drop at 20%% threshold, got %d", len(spikes))
	}

	// 130 records = 30% increase at 0.20 threshold → should NOT spike (increases use 2x = 0.40)
	spikes, err = d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 130}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 0 {
		t.Errorf("expected no spike for 30%% increase at 40%% effective threshold, got %v", spikes)
	}
}

func TestVerifyExportCounts_StaleBaselineRecovery(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	// The gt-tj-he scenario: a spike halt blocked the commit that would have
	// refreshed the baseline, so the repo's newest committed level is stale
	// (1000) while the export already holds 400. The baseline window must be
	// re-derived, and the halted level must survive via the cache so the next
	// run does not re-halt forever against the stale value.
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
	commitBackup(t, d, gitRepo, "testdb", 1000)

	// First run after the halt: 400 vs committed 1000 = 60% drop → spikes.
	counts := map[string]int{"testdb": 400}
	spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, counts, 0.50, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 1 {
		t.Fatalf("expected 1 spike on first detection, got %d", len(spikes))
	}

	// The recompute persisted the committed window to the in-repo cache; the
	// export is NOT committed (halt), so history still says 1000.
	cache := loadSpikeBaselineHistory(gitRepo)
	if cache == nil || len(cache.Counts["testdb"]) == 0 {
		t.Fatal("expected rolling baseline cache to be written")
	}
	if n, ok := spikeBaselineCount(cache, "testdb"); !ok || n != 1000 {
		t.Errorf("expected cached window head 1000, got %d (ok=%v)", n, ok)
	}

	// Commit the new level — the next backup commit records db=400.
	commitBackup(t, d, gitRepo, "testdb", 400)

	// Second run: same count (400), with the cache left exactly as the first
	// run wrote it (that is the steady state — recompute rewrites the cache
	// every tick, so it is warm on the next run). The baseline is re-derived
	// from history and now tracks the committed 400 → stable, no spike.
	// Without the re-derivation this re-halts against the stale 1000 forever.
	spikes, err = d.verifyExportCounts(gitRepo, []string{"testdb"}, counts, 0.50, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 0 {
		t.Fatalf("expected no spikes after the new level is committed, got %v", spikes)
	}
	// Pin the level that made it stable: the committed 400, not the stale
	// cached 1000 the halted run wrote.
	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n, ok := spikeBaselineCount(sb, "testdb"); !ok || n != 400 {
		t.Errorf("baseline = %d (ok=%v), want the committed 400", n, ok)
	}
}

func TestVerifyExportCounts_HaltWithoutCommitRebaselinesFromCache(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	// Follow-up run while the halt is still in place: the newest committed
	// level is still 1000 and the cache was just refreshed with the same
	// committed window, so the detector still sees 400 vs 1000 and must
	// spike again — a genuine unresolved halt keeps alerting (it is
	// de-duplicated by the alert mechanism, not by a stale baseline).
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755)
	commitBackup(t, d, gitRepo, "testdb", 1000)

	spikes, err := d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 400}, 0.50, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 1 {
		t.Fatalf("expected 1 spike, got %d", len(spikes))
	}

	// Still halted: no new commit, cache carries the same window.
	spikes, err = d.verifyExportCounts(gitRepo, []string{"testdb"}, map[string]int{"testdb": 400}, 0.50, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 1 {
		t.Errorf("expected 1 spike while the halt is unresolved, got %d", len(spikes))
	}
}

func TestRecomputeSpikeBaseline_RollingWindow(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "db1"), 0755)
	for _, n := range []int{100, 110, 120, 130, 140, 150, 160, 170, 180} {
		commitBackup(t, d, gitRepo, "db1", n)
	}

	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := sb.Window; got != defaultSpikeBaselineWindow {
		t.Errorf("window = %d, want %d", got, defaultSpikeBaselineWindow)
	}
	entries := sb.Counts["db1"]
	if len(entries) != defaultSpikeBaselineWindow {
		t.Fatalf("expected %d window entries, got %d", defaultSpikeBaselineWindow, len(entries))
	}
	// Newest first: 180 (most recent commit) through 110 (oldest in window).
	want := []int{180, 170, 160, 150, 140, 130, 120, 110}
	for i, w := range want {
		if entries[i].N != w {
			t.Errorf("entry %d = %d, want %d", i, entries[i].N, w)
		}
	}
}

func TestRecomputeSpikeBaseline_CacheSeedsAcrossHalt(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	// History exists but carries no counts (a repo whose count-bearing commits
	// were reset), while a cache written by an earlier run holds the last known
	// levels. The cache is the only remaining source, so it seeds the window
	// instead of leaving the patrol halted with nothing to compare against
	// (gt-tj-he).
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)

	cache := &spikeBaseline{
		Window:   defaultSpikeBaselineWindow,
		Computed: time.Now().Format(time.RFC3339),
		Counts: map[string][]spikeCommit{
			"db1": {{Db: "db1", N: 1271, Age: 0, Version: countMetricVersion}},
		},
	}
	if err := saveSpikeBaselineHistory(gitRepo, cache); err != nil {
		t.Fatalf("save cache: %v", err)
	}

	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	n, ok := spikeBaselineCount(sb, "db1")
	if !ok || n != 1271 {
		t.Errorf("expected cached level 1271, got %d (ok=%v)", n, ok)
	}
}

func TestCachedSpikeBaseline_RelabelsDedupesAndTrims(t *testing.T) {
	t.Parallel()
	// The cache is untrusted input: a truncated or hand-edited file must not be
	// able to make "the newest level" depend on sort internals. Entries come
	// back re-labeled as cache-sourced, re-based so the newest is age 0,
	// de-duplicated by age, and trimmed to the window depth (gt-tj-he).
	dir := t.TempDir()
	cache := &spikeBaseline{
		Window:   3,
		Computed: "2026-01-01T00:00:00Z",
		Counts: map[string][]spikeCommit{
			"db1": {
				{Db: "db1", N: 1000, Age: 5},
				{Db: "db1", N: 900, Age: 6},
				{Db: "db1", N: 1, Age: 6}, // duplicate age: dropped, first wins
				{Db: "db1", N: 800, Age: 7},
				{Db: "db1", N: 700, Age: 8}, // past the window depth: trimmed
			},
		},
	}
	if err := saveSpikeBaselineHistory(dir, cache); err != nil {
		t.Fatalf("save cache: %v", err)
	}

	sb := cachedSpikeBaseline(dir)
	if sb == nil {
		t.Fatal("expected a window built from the cache")
	}
	entries := sb.Counts["db1"]
	want := []spikeCommit{
		{Db: "db1", N: 1000, Age: 0, Source: spikeSourceCache},
		{Db: "db1", N: 900, Age: 1, Source: spikeSourceCache},
		{Db: "db1", N: 800, Age: 2, Source: spikeSourceCache},
	}
	if len(entries) != len(want) {
		t.Fatalf("expected %d entries, got %d: %+v", len(want), len(entries), entries)
	}
	for i, w := range want {
		if entries[i].N != w.N || entries[i].Age != w.Age || entries[i].Source != w.Source {
			t.Errorf("entry %d = %+v, want N=%d Age=%d Source=%s", i, entries[i], w.N, w.Age, w.Source)
		}
	}
	if n, ok := spikeBaselineCount(sb, "db1"); !ok || n != 1000 {
		t.Errorf("baseline head = %d (ok=%v), want 1000", n, ok)
	}

	if sb := cachedSpikeBaseline(t.TempDir()); sb != nil {
		t.Errorf("expected nil for a repo with no cache, got %+v", sb)
	}
}

func TestRecomputeSpikeBaseline_NoneAvailable(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo) // only the non-count "init" commit

	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if !errors.Is(err, errNoSpikeBaseline) {
		t.Fatalf("expected errNoSpikeBaseline, got sb=%+v err=%v", sb, err)
	}
}

func TestParseCommitCounts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		subject string
		want    map[string]int
	}{
		{"backup 2026-01-02 09:00: hq=1271 beads=42", map[string]int{"hq": 1271, "beads": 42}},
		{"backup 2026-01-02 09:00: hq=1271 [FAILED: beads]", map[string]int{"hq": 1271}},
		{"init", nil},
		{"", nil},
		// A name failing validDBName (a dot), a non-numeric value, a bare "="
		// field, and "FAILED:" (no '=') are all rejected.
		{"backup 2026-01-02 09:00: bad.name=5 x=notanum =3 [FAILED: y]", nil},
	}
	for _, tt := range tests {
		got := parseCommitCounts(tt.subject)
		if len(got) != len(tt.want) {
			t.Errorf("parseCommitCounts(%q) = %v, want %v", tt.subject, got, tt.want)
			continue
		}
		for k, v := range tt.want {
			if got[k] != v {
				t.Errorf("parseCommitCounts(%q)[%q] = %d, want %d", tt.subject, k, got[k], v)
			}
		}
	}
}

func TestSpikeBaselineHistorySaveLoad(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// No cache file → nil.
	if sb := loadSpikeBaselineHistory(dir); sb != nil {
		t.Errorf("expected nil, got %+v", sb)
	}

	// Save and load.
	sb := &spikeBaseline{
		Window:   defaultSpikeBaselineWindow,
		Computed: "2026-01-01T00:00:00Z",
		Counts: map[string][]spikeCommit{
			"db1": {{Db: "db1", N: 100, Age: 0}},
			"db2": {{Db: "db2", N: 200, Age: 0}},
		},
	}
	if err := saveSpikeBaselineHistory(dir, sb); err != nil {
		t.Fatalf("save failed: %v", err)
	}
	got := loadSpikeBaselineHistory(dir)
	if got == nil {
		t.Fatal("expected non-nil after save")
	}
	if n, ok := spikeBaselineCount(got, "db1"); !ok || n != 100 {
		t.Errorf("db1: got %d (ok=%v), want 100", n, ok)
	}
	if n, ok := spikeBaselineCount(got, "db2"); !ok || n != 200 {
		t.Errorf("db2: got %d (ok=%v), want 200", n, ok)
	}

	// The cache file must be git-ignored so it never lands in the backup repo.
	if git, _ := os.ReadFile(filepath.Join(dir, ".gitignore")); !strings.Contains(string(git), spikeBaselineCacheFile) {
		t.Errorf("expected .gitignore to mention %s, got %q", spikeBaselineCacheFile, git)
	}
}

func TestSpikeHistoryDetail(t *testing.T) {
	t.Parallel()
	sb := &spikeBaseline{
		Window: 3,
		Counts: map[string][]spikeCommit{
			"db1": {
				{Db: "db1", N: 1271, Age: 0},
				{Db: "db1", N: 1266, Age: 1},
				{Db: "db1", N: 1250, Age: 2},
			},
		},
	}
	got := spikeHistoryDetail(sb, "db1")
	want := "db1: 1271 (HEAD), 1266 (HEAD~1), 1250 (HEAD~2)"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if s := spikeHistoryDetail(nil, "db1"); s != "" {
		t.Errorf("nil baseline should render empty, got %q", s)
	}

	// A cache-sourced entry carries no position in the current commit graph, so
	// it must not be labeled with a HEAD offset (gt-tj-he).
	cached := &spikeBaseline{
		Window: 3,
		Counts: map[string][]spikeCommit{
			"db1": {
				{Db: "db1", N: 1271, Age: 0, Source: spikeSourceCache},
				{Db: "db1", N: 1266, Age: 1, Source: spikeSourceCache},
			},
		},
	}
	if got, want := spikeHistoryDetail(cached, "db1"), "db1: 1271 (cached), 1266 (cached)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestCountFileLines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.jsonl")

	writeNLines(t, path, 42)

	got, err := countFileLines(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 42 {
		t.Errorf("expected 42 lines, got %d", got)
	}
}

func TestCountFileLines_LongLineIsCounted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "issues.jsonl")

	long := `{"id":"gt-ddd4","title":"Long notes bead","description":"` + strings.Repeat("x", 2*1024*1024) + `"}`
	content := `{"id":"gt-aaa1","title":"First"}` + "\n" + long + "\n" + `{"id":"gt-eee5","title":"Last"}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	got, err := countFileLines(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 3 {
		t.Errorf("countFileLines = %d, want 3 — a long line hid the lines after it", got)
	}
}

func TestCountFileLines_Empty(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.jsonl")
	os.WriteFile(path, []byte(""), 0644)

	got, err := countFileLines(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 0 {
		t.Errorf("expected 0 lines, got %d", got)
	}
}

func TestParseLineCount(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input    string
		expected int
		wantErr  bool
	}{
		{"42", 42, false},
		{"  42 filename.jsonl", 42, false},
		{"  0", 0, false},
		{"", 0, true},
		{"abc", 0, true},
	}
	for _, tt := range tests {
		got, err := parseLineCount(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("parseLineCount(%q): error = %v, wantErr %v", tt.input, err, tt.wantErr)
		}
		if got != tt.expected {
			t.Errorf("parseLineCount(%q) = %d, want %d", tt.input, got, tt.expected)
		}
	}
}

// --- helpers ---

func splitNonEmpty(s string) []string {
	var result []string
	for _, line := range splitLines(s) {
		if line != "" {
			result = append(result, line)
		}
	}
	return result
}

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsHelper(s, substr))
}

func containsHelper(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// backupTestDaemon returns a daemon whose git is a fresh gitfake world, and
// the world.
func backupTestDaemon(t *testing.T) (*Daemon, *gitfake.Fake) {
	t.Helper()
	// The notifier records the alerts and clears a verify raises, so a test
	// that does not look at them never reaches `gt escalate`.
	// A paged read of the events table stages its pages under the town root.
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), notifier: notifyfake.New()}
	f := useGitfake(t, d)
	open := d.openGitFn
	d.openGitFn = func(dir string) daemonGit { return cleanCountsGit{open(dir)} }
	return d, f
}

// cleanCountsGit answers CountObjects with a reading under the loose bound, as
// git always reports counts; a test needing another reading wraps openGitFn.
type cleanCountsGit struct{ daemonGit }

func (cleanCountsGit) CountObjects() (string, error) { return countObjects("0", "0"), nil }

func initGitRepo(t *testing.T, d *Daemon, dir string) {
	t.Helper()
	initEmptyGitRepo(t, d, dir)
	// Need at least one commit for HEAD to exist.
	readme := filepath.Join(dir, "README")
	if err := os.WriteFile(readme, []byte("init\n"), 0644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, d, dir, "init")
}

// initEmptyGitRepo initializes a git repo with no commits — what
// ensureGitRepoInitialized leaves behind on a fresh town. recomputeSpikeBaseline
// treats that state as a bootstrap, so tests must be able to produce it
// (gt-tj-he).
func initEmptyGitRepo(t *testing.T, d *Daemon, dir string) {
	t.Helper()
	if err := d.backupGitAt(dir, 0).InitRepo("main"); err != nil {
		t.Fatalf("git init: %v", err)
	}
}

func commitAll(t *testing.T, d *Daemon, dir, msg string) {
	t.Helper()
	g := d.backupGitAt(dir, 0)
	if err := g.Add("-A"); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if err := g.CommitWithAuthor(msg, "Test <test@example.com>"); err != nil {
		t.Fatalf("git commit: %v", err)
	}
}

// backupSubjects lists the backup repository's commit subjects, newest first.
func backupSubjects(t *testing.T, d *Daemon, dir string) []string {
	t.Helper()
	entries, err := d.backupGitAt(dir, 0).LogAll(64)
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	subjects := make([]string, len(entries))
	for i, e := range entries {
		subjects[i] = e.Subject
	}
	return subjects
}

// nLines is the export text writeNLines writes, for a test that seeds a commit
// with it as well as a worktree.
func nLines(n int) string {
	var buf []byte
	for i := 0; i < n; i++ {
		line, _ := json.Marshal(map[string]interface{}{"id": "rec-" + itoa(i), "title": "Record " + itoa(i)})
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}
	return string(buf)
}

func writeNLines(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.WriteFile(path, []byte(nLines(n)), 0644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

func itoa(i int) string {
	return strconv.Itoa(i)
}

// writeTableRows writes dir's export of table and returns the rows written; event reads derive from n events rows.
func writeTableRows(t *testing.T, dir, table string, n int) int {
	t.Helper()
	path := filepath.Join(dir, table+".jsonl")
	if table == "event_count" {
		if err := os.WriteFile(path, []byte(fmt.Sprintf("{\"n\":%d}\n", n)), 0644); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
		return 1
	}
	if table != "events" && table != eventsSizesTable && table != "event_last" {
		writeNLines(t, path, n)
		return n
	}
	lines := make([]string, 0, n)
	for i := range n {
		lines = append(lines, eventsLine(fmt.Sprintf("00000000-0000-0000-0000-%012d", i), "2026-10-21 12:00:00"))
	}
	if table == "event_last" {
		written, err := writeEventsLast(dir, lines)
		if err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
		return written
	}
	if table == eventsSizesTable {
		sizes, err := eventsSizeLines(lines)
		if err != nil {
			t.Fatalf("sizing the events rows: %v", err)
		}
		lines = sizes
	}
	body := ""
	if len(lines) > 0 {
		body = strings.Join(lines, "\n") + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	return len(lines)
}

// fakeRowCount is the rows a fake exports for table. The page-size read carries
// the events rows, so it counts those.
func fakeRowCount(rows map[string]int, table string) int {
	if table == eventsSizesTable || table == "event_last" || table == "event_count" {
		return rows["events"]
	}
	return rows[table]
}

func TestBackupFakesServeAPagedRead(t *testing.T) {
	t.Parallel()
	const rows = 3
	clk := func() *clockwork.FakeClock {
		return clockwork.NewFakeClockAt(time.Date(2026, 10, 21, 12, 5, 0, 0, time.UTC))
	}
	counts := map[string]int{"events": rows}
	for _, tc := range []struct {
		name string
		fake func(t *testing.T) jsonlTableExporter
	}{
		{"tableRowsFake", func(t *testing.T) jsonlTableExporter { return tableRowsFake(t, counts, nil) }},
		{"samplesExportFake", func(t *testing.T) jsonlTableExporter { return samplesExportFake(t, clk(), counts, time.Second, nil) }},
		{"ratioExportFake", func(t *testing.T) jsonlTableExporter { return ratioExportFake(t, clk(), counts, nil, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := backupTestDaemon(t)
			dir := t.TempDir()
			read := d.eventsPageReader("gt", "/data", time.Minute, tc.fake(t))

			// A page size of the row count makes the read ask for a second page,
			// so the last row has to serve as a keyset.
			served := false
			n, err := d.exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", dir, rows,
				func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
					if served {
						// The query is built from the keyset before the fake
						// runs; the fake has no further rows to report.
						_, err := beadsql.BackupEventsPage("gt", afterCreatedAt, afterID, limit).Inline()
						return nil, err
					}
					served = true
					return read(afterCreatedAt, afterID, limit)
				})
			if err != nil {
				t.Fatalf("paged read over %s: %v", tc.name, err)
			}
			if got := eventsExportLines(t, dir); n != rows || len(got) != rows {
				t.Errorf("paged read wrote %d rows, the export holds %q; want %d rows", n, got, rows)
			}

			// The page-size read answers from the same rows, one size row each.
			sizeDir := t.TempDir()
			if _, err := tc.fake(t)(eventsSizesTable, beadsql.BackupEventsAfterSizes("gt", "", rows), sizeDir, "/data", time.Minute); err != nil {
				t.Fatalf("size read over %s: %v", tc.name, err)
			}
			if got, err := readEventLines(filepath.Join(sizeDir, eventsSizesTable+".jsonl")); err != nil || len(got) != rows {
				t.Errorf("size read over %s = %q (%v), want %d rows", tc.name, got, err, rows)
			}
		})
	}
}

// seedSubjectPrefix is the head of a backup commit subject written under the
// current count metric ("backup <ts> m<V>: "), for tests that seed history ahead
// of a tick.
var seedSubjectPrefix = fmt.Sprintf("backup 2026-01-01 00:00 m%d: ", countMetricVersion)

// commitBackup writes dbDir/issues.jsonl with n lines and commits it with a
// backup-style subject line ("backup <ts> m<V>: <db>=<n>"), matching
// commitAndPushJsonlBackup — the rolling spike baseline derives its window from
// these subject lines (gt-tj-he). The subject carries the current
// countMetricVersion (seedSubjectPrefix), so the commit enters the window; a
// test of older history writes its subject with commitAll instead.
func commitBackup(t *testing.T, d *Daemon, gitRepo, db string, n int) {
	t.Helper()
	writeNLines(t, filepath.Join(gitRepo, db, "issues.jsonl"), n)
	commitAll(t, d, gitRepo, fmt.Sprintf("%s%s=%d", seedSubjectPrefix, db, n))
}

func TestEscalationTitle_SingleLineUnchanged(t *testing.T) {
	t.Parallel()
	got := escalationTitle("jsonl_git_backup", "git push failed 3 consecutive times")
	want := "jsonl_git_backup: git push failed 3 consecutive times"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEscalationTitle_MultilineCollapsedToFirstLine(t *testing.T) {
	t.Parallel()
	// This is the gt-qna failure mode: the daemon hands escalate() the full
	// go-test failure output (many lines). The title must never contain a
	// newline — bd 1.0.3+ rejects newline-containing flag values, which was
	// silently dropping every one of these escalations.
	message := "main branch test failures:\ngastown: gate \"test\": exit status 1\n--- FAIL: TestFoo (0.01s)\n    foo_test.go:42: assertion failed"
	got := escalationTitle("main_branch_test", message)
	if strings.Contains(got, "\n") {
		t.Fatalf("title must not contain a newline, got %q", got)
	}
	want := "main_branch_test: main branch test failures:"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestEscalationTitle_CarriageReturnEndsTheLine: notify.Escalation.Validate
// refuses a description containing "\r" as well as "\n", so a title cut only
// at "\n" let a message with a bare carriage return (a progress line from git
// or go test) through to a refusal, and the escalation was never filed.
func TestEscalationTitle_CarriageReturnEndsTheLine(t *testing.T) {
	t.Parallel()
	for name, message := range map[string]string{
		"bare CR":      "push failed\rretrying 2/3",
		"CRLF":         "push failed\r\nretrying 2/3",
		"CR before LF": "push failed\rretrying\nmore",
		"LF before CR": "push failed\nretrying\rmore",
	} {
		got := escalationTitle("jsonl_git_backup", message)
		if want := "jsonl_git_backup: push failed"; got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
		if err := (notify.Escalation{Description: got}).Validate(); err != nil {
			t.Errorf("%s: title %q is not a valid escalation description: %v", name, got, err)
		}
	}
}

func TestEscalationTitle_TruncatedToMaxLen(t *testing.T) {
	t.Parallel()
	longLine := strings.Repeat("x", maxEscalationTitleLen*2)
	got := escalationTitle("source", longLine)
	if n := len([]rune(got)); n > maxEscalationTitleLen {
		t.Fatalf("title length %d exceeds max %d", n, maxEscalationTitleLen)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("truncated title should end with ellipsis, got %q", got)
	}
}

// TestDefaultEscalationTimeout verifies the per-attempt timeout is long enough
// to survive slot-starvation (the condition that produced gt-tlwv drops).
func TestDefaultEscalationTimeout(t *testing.T) {
	t.Parallel()
	if defaultEscalationTimeout != 60*time.Second {
		t.Errorf("defaultEscalationTimeout = %v, want 60s", defaultEscalationTimeout)
	}
}

// TestEscalateMakesOneAttempt verifies that a notifier that fails its first call
// gives the returned error after exactly one attempt: no retry, no time passing on
// the daemon's clock, and one escalation_dropped feed line holding the message
// (the operator's 2026-11-20 rule: a retry on a timer is a defect).
func TestEscalateMakesOneAttempt(t *testing.T) {
	t.Parallel()
	flaky := &flakyEscalations{Recorder: notifyfake.New(), failures: 1}
	clk := newFixedClock()
	townRoot := t.TempDir()
	d := &Daemon{
		logger:   log.New(io.Discard, "", 0),
		config:   &Config{TownRoot: townRoot},
		notifier: flaky,
		clock:    clk,
	}

	// The clock is advanced by runOnClock, so a retry that slept on it would run to
	// its end and fail the assertions below instead of hanging the test.
	var err error
	runOnClock(t, clk, time.Second, func() { err = d.escalateAlertErr("k", "main_branch_test", "test failed") })
	if err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("escalateAlertErr = %v, want the notifier's error", err)
	}
	if flaky.attempts != 1 {
		t.Errorf("escalation attempts = %d, want 1", flaky.attempts)
	}
	if waited := clk.Since(testEpoch); waited != 0 {
		t.Errorf("time passed on the daemon's clock = %s, want none (no backoff)", waited)
	}
	data, err := os.ReadFile(filepath.Join(townRoot, ".events.jsonl"))
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	var dropped []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("event line %q: %v", line, err)
		}
		if record["type"] == events.TypeEscalationDropped {
			payload, _ := record["payload"].(map[string]any)
			dropped = append(dropped, payload)
		}
	}
	if len(dropped) != 1 || dropped[0]["message"] != "test failed" {
		t.Errorf("escalation_dropped lines = %v, want one holding the message", dropped)
	}
}

// TestEscalateCancelledBaseSendsNothing: the pass that owns the send has
// already ended, so escalateAlertSeverityCtx abandons it before reaching the
// notifier. Nothing is recorded and no escalation_dropped line is written: the
// alert's state is left for the next pass to decide, rather than spent on a
// send nobody is waiting for.
func TestEscalateCancelledBaseSendsNothing(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rec := notifyfake.New()
	d := &Daemon{
		logger:   log.New(io.Discard, "", 0),
		config:   &Config{TownRoot: townRoot},
		notifier: rec,
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := d.escalateAlertSeverityCtx(ctx, "HIGH", "k", "main_branch_test", "test failed"); !errors.Is(err, context.Canceled) {
		t.Fatalf("escalateAlertSeverityCtx = %v, want context.Canceled", err)
	}
	if got := rec.Escalations(); len(got) != 0 {
		t.Errorf("escalations = %d, want none: a canceled caller sends nothing", len(got))
	}
	data, err := os.ReadFile(filepath.Join(townRoot, ".events.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read events: %v", err)
	}
	if strings.Contains(string(data), events.TypeEscalationDropped) {
		t.Errorf("events hold an escalation_dropped line:\n%s", data)
	}
}

// flakyEscalations fails the first failures escalations, then records the
// rest.
type flakyEscalations struct {
	*notifyfake.Recorder
	failures int
	attempts int
}

func (f *flakyEscalations) Escalate(ctx context.Context, e notify.Escalation) error {
	f.attempts++
	if f.failures > 0 {
		f.failures--
		return errors.New("gt escalate: exit status 1 (<no output>)")
	}
	return f.Recorder.Escalate(ctx, e)
}

// TestEscalate_FallsBackToFeedOnPermanentFailure verifies that when gt
// escalate always fails, the full message is logged to the feed (not just
// the title).
func TestEscalate_FallsBackToFeedOnPermanentFailure(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	eventsFile := filepath.Join(townRoot, ".events.jsonl")
	if err := os.WriteFile(filepath.Join(townRoot, "daemon"), nil, 0o644); err != nil {
		t.Fatalf("write daemon: %v", err)
	}

	// Every escalation fails, as gt does when bd cannot reach its database.
	rec := notifyfake.New()
	rec.Fail(notifyfake.KindEscalate, errors.New("gt escalate: exit status 1 (bd: database not found)"))

	logger := log.New(io.Discard, "", 0)
	clk := newFixedClock()
	d := &Daemon{
		logger: logger,
		config: &Config{
			TownRoot: townRoot,
		},
		notifier: rec,
		clock:    clk,
	}

	testMessage := "main branch test failures:\ngastown: gate \"test\": exit status 1"
	runOnClock(t, clk, time.Second, func() { d.escalate("main_branch_test", testMessage) })

	// Verify the events file received the escalation_dropped event with the
	// full message (not just the title).
	data, err := os.ReadFile(eventsFile)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("expected events output, got empty file")
	}

	// The file has one JSON object per line; find the escalation_dropped event.
	// Event struct: {"ts":"...","source":"daemon","type":"escalation_dropped","actor":"daemon","payload":{...}}
	var found bool
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		var record map[string]interface{}
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			continue
		}
		if record["type"] != "escalation_dropped" {
			continue
		}
		found = true

		// The message is inside the payload map.
		payload, ok := record["payload"].(map[string]interface{})
		if !ok {
			t.Fatalf("expected 'payload' field in event record, got keys: %v", keys(record))
		}
		msg, ok := payload["message"].(string)
		if !ok {
			t.Fatalf("expected 'message' field in payload, got keys: %v", keys(payload))
		}
		if msg != testMessage {
			t.Errorf("event message = %q, want %q", msg, testMessage)
		}

		// The title should be truncated to the first line.
		title, ok := payload["title"].(string)
		if !ok {
			t.Fatalf("expected 'title' field in payload")
		}
		if strings.Contains(title, "\n") {
			t.Errorf("title should not contain newline: %q", title)
		}
		if title != "main_branch_test: main branch test failures:" {
			t.Errorf("title = %q, want 'main_branch_test: main branch test failures:'", title)
		}
		break
	}
	if !found {
		t.Fatal("did not find escalation_dropped event in events file")
	}
}

// TestEscalate_TimedOutAttemptsAreLoggedAsTimeouts: notify.CLI reports a
// killed gt escalate as an error wrapping context.DeadlineExceeded, with gt's
// output after it. escalateAlertErr must recognise the wrapped deadline, log
// each attempt as a timeout, and record the final drop in the feed
// as "context deadline exceeded" rather than as an ordinary failure.
func TestEscalate_TimedOutAttemptsAreLoggedAsTimeouts(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rec := notifyfake.New()
	rec.Fail(notifyfake.KindEscalate, fmt.Errorf("gt escalate: %w (signal: killed)", context.DeadlineExceeded))
	var logs bytes.Buffer
	clk := newFixedClock()
	d := &Daemon{
		logger:   log.New(&logs, "", 0),
		config:   &Config{TownRoot: townRoot},
		notifier: rec,
		clock:    clk,
	}

	var err error
	runOnClock(t, clk, time.Second, func() { err = d.escalateAlertErr("k", "main_branch_test", "test failed") })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("escalateAlertErr = %v, want the wrapped deadline", err)
	}
	want := fmt.Sprintf("escalate(main_branch_test): attempt 1/1 timed out after %s", defaultEscalationTimeout)
	if !strings.Contains(logs.String(), want) {
		t.Errorf("log lacks %q:\n%s", want, logs.String())
	}
	if strings.Contains(logs.String(), "failed:") {
		t.Errorf("a timed-out attempt was logged as an ordinary failure:\n%s", logs.String())
	}

	data, err := os.ReadFile(filepath.Join(townRoot, ".events.jsonl"))
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	var dropped []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("event line %q: %v", line, err)
		}
		if record["type"] == events.TypeEscalationDropped {
			payload, _ := record["payload"].(map[string]any)
			dropped = append(dropped, payload)
		}
	}
	if len(dropped) != 1 {
		t.Fatalf("escalation_dropped events = %d, want 1 (the final drop):\n%s", len(dropped), data)
	}
	if got := dropped[0]["error"]; got != "context deadline exceeded" {
		t.Errorf("dropped error = %q, want %q", got, "context deadline exceeded")
	}
	if got := dropped[0]["message"]; got != "test failed" {
		t.Errorf("dropped message = %q, want %q", got, "test failed")
	}
}

// keys returns the map keys for debugging.
func keys(m map[string]interface{}) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

// ageIndexLock writes an index.lock in gitRepo aged by age, standing in for a
// lock a killed git process orphaned, and returns its path.
func ageIndexLock(t *testing.T, gitRepo string, age time.Duration) string {
	t.Helper()
	lockPath := gitIndexLockPath(gitRepo)
	if err := os.WriteFile(lockPath, nil, 0644); err != nil {
		t.Fatalf("writing %s: %v", lockPath, err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(lockPath, when, when); err != nil {
		t.Fatalf("aging %s: %v", lockPath, err)
	}
	return lockPath
}

func TestIsIndexLockExistsError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		errMsg string
		want   bool
	}{
		{"git fatal", "fatal: Unable to create '/repo/.git/index.lock': File exists.", true},
		{"git alternative phrasing", "fatal: Unable to create '/repo/.git/index.lock': File exists.\n\nAnother git process seems to be running in this repository", true},
		{"missing file", "fatal: pathspec 'x' did not match any files", false},
		{"index lock named but unrelated", "error: index.lock is not a valid object name", false},
		{"push auth failure", "fatal: Authentication failed for 'https://github.com/x/y'", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isIndexLockExistsError(errors.New(tt.errMsg)); got != tt.want {
				t.Errorf("isIndexLockExistsError(%q) = %v, want %v", tt.errMsg, got, tt.want)
			}
		})
	}
	if isIndexLockExistsError(nil) {
		t.Error("isIndexLockExistsError(nil) = true, want false")
	}
}

// lockTestRepo returns a directory laid out like the backup repository
// (a .git directory to hold index.lock); nothing runs git in it.
func lockTestRepo(t *testing.T) string {
	t.Helper()
	gitRepo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(gitRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return gitRepo
}

func TestClearStaleIndexLock_RespectsGrace(t *testing.T) {
	t.Parallel()
	d := &Daemon{logger: log.New(io.Discard, "", 0)}

	t.Run("stale is removed", func(t *testing.T) {
		gitRepo := lockTestRepo(t)
		lockPath := ageIndexLock(t, gitRepo, 2*gitIndexLockGracePeriod)
		if !d.clearStaleIndexLock(gitRepo, gitIndexLockGracePeriod) {
			t.Fatal("expected a lock older than the grace period to be cleared")
		}
		if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
			t.Errorf("lock still present, stat err = %v", err)
		}
	})

	t.Run("fresh is left for its owner", func(t *testing.T) {
		gitRepo := lockTestRepo(t)
		lockPath := ageIndexLock(t, gitRepo, 0)
		if d.clearStaleIndexLock(gitRepo, gitIndexLockGracePeriod) {
			t.Fatal("a lock younger than the grace period must not be cleared")
		}
		if _, err := os.Stat(lockPath); err != nil {
			t.Errorf("fresh lock should still exist: %v", err)
		}
	})

	t.Run("absent is a no-op", func(t *testing.T) {
		gitRepo := lockTestRepo(t)
		if d.clearStaleIndexLock(gitRepo, gitIndexLockGracePeriod) {
			t.Error("no lock on disk should report nothing cleared")
		}
	})
}

func TestClearIndexLockModifiedSince_OnlyRecent(t *testing.T) {
	t.Parallel()
	// A lock written after a command started is that command's own orphan.
	d := &Daemon{logger: log.New(io.Discard, "", 0)}

	gitRepo := lockTestRepo(t)
	started := time.Now().Add(-time.Second)
	lockPath := ageIndexLock(t, gitRepo, 0)
	if !d.clearIndexLockModifiedSince(gitRepo, started) {
		t.Fatal("expected a lock written after the command started to be cleared")
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Errorf("lock still present, stat err = %v", err)
	}

	// A lock predating the command belongs to somebody else.
	gitRepo2 := lockTestRepo(t)
	lockPath2 := ageIndexLock(t, gitRepo2, time.Hour)
	if d.clearIndexLockModifiedSince(gitRepo2, time.Now()) {
		t.Fatal("a lock older than the command must not be cleared")
	}
	if _, err := os.Stat(lockPath2); err != nil {
		t.Errorf("pre-existing lock should still exist: %v", err)
	}
}

// indexLockErr is what git says when index.lock is held.
var indexLockErr = errors.New("git add: fatal: Unable to create '/repo/.git/index.lock': File exists.")

func TestRunGitIndexOp_RecoversFromStaleLock(t *testing.T) {
	t.Parallel()
	// A lock orphaned by a dead tick must not fail the next one.
	gitRepo := lockTestRepo(t)
	lockPath := ageIndexLock(t, gitRepo, 2*gitIndexLockGracePeriod)

	d := &Daemon{logger: log.New(io.Discard, "", 0)}
	calls := 0
	err := d.runGitIndexOp(gitRepo, "git add", func() error {
		calls++
		if _, err := os.Stat(lockPath); err == nil {
			return indexLockErr
		}
		return nil
	})
	if err != nil || calls != 1 {
		t.Fatalf("runGitIndexOp = %v after %d call(s); want the stale lock cleared before the one call", err, calls)
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Errorf("stale lock should be gone, stat err = %v", err)
	}
}

func TestRunGitIndexOp_LeavesFreshLock(t *testing.T) {
	t.Parallel()
	// A lock with a live owner is not an orphan: failing is correct, and the
	// lock must survive so the real owner can finish. The lock may have
	// appeared just before the command, so it is retried once.
	gitRepo := lockTestRepo(t)
	lockPath := ageIndexLock(t, gitRepo, 0)

	d := &Daemon{logger: log.New(io.Discard, "", 0)}
	calls := 0
	err := d.runGitIndexOp(gitRepo, "git add", func() error {
		calls++
		return indexLockErr
	})
	if !errors.Is(err, indexLockErr) || calls != 2 {
		t.Fatalf("runGitIndexOp = %v after %d call(s); want the lock error after one retry", err, calls)
	}
	if _, statErr := os.Stat(lockPath); statErr != nil {
		t.Errorf("a live owner's lock must not be removed: %v", statErr)
	}
}

func TestRunGitIndexOp_ClearsTheLockATimedOutCommandLeft(t *testing.T) {
	t.Parallel()
	// gt-1aj2: a command killed on its deadline cannot release its own lock,
	// so the lock it wrote is cleared at once and the timeout returned.
	gitRepo := lockTestRepo(t)
	d := &Daemon{logger: log.New(io.Discard, "", 0)}
	calls := 0
	err := d.runGitIndexOp(gitRepo, "git add", func() error {
		calls++
		ageIndexLock(t, gitRepo, 0)
		return fmt.Errorf("git add: %w", gtgit.ErrTimedOut)
	})
	if !errors.Is(err, gtgit.ErrTimedOut) || calls != 1 {
		t.Fatalf("runGitIndexOp = %v after %d call(s); want the timeout, not retried", err, calls)
	}
	if _, statErr := os.Stat(gitIndexLockPath(gitRepo)); !os.IsNotExist(statErr) {
		t.Errorf("the timed-out command's lock should be cleared, stat err = %v", statErr)
	}
}

func TestRunGitIndexOp_OtherFailuresAreNotRetried(t *testing.T) {
	t.Parallel()
	gitRepo := lockTestRepo(t)
	d := &Daemon{logger: log.New(io.Discard, "", 0)}
	calls := 0
	failure := errors.New("git add: fatal: pathspec 'x' did not match any files")
	if err := d.runGitIndexOp(gitRepo, "git add", func() error { calls++; return failure }); !errors.Is(err, failure) || calls != 1 {
		t.Fatalf("runGitIndexOp = %v after %d call(s); want the failure, not retried", err, calls)
	}
}

// TestCommitAndPushJsonlBackup_RefusesWhenUnstagingAWithheldDatabaseFails: a
// failed unstage must abort the commit. The withheld database's export was
// rejected by the spike guard, and a commit that still carried it would advance
// the baseline past the halt.
func TestCommitAndPushJsonlBackup_RefusesWhenUnstagingAWithheldDatabaseFails(t *testing.T) {
	t.Parallel()
	d, f := backupTestDaemon(t)
	root := t.TempDir()
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	f.Commit(t, remote, "main", "seed", map[string]string{"README": "init\n"})
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)
	if err := os.MkdirAll(filepath.Join(gitRepo, "hq"), 0755); err != nil {
		t.Fatal(err)
	}
	writeNLines(t, filepath.Join(gitRepo, "hq", "issues.jsonl"), 1300)

	d.openGitFn = func(dir string) daemonGit {
		return unstagingFailsGit{daemonGit: f.Open(dir).(daemonGit)}
	}

	err := d.commitAndPushJsonlBackup(gitRepo, []string{"hq"}, map[string]int{"hq": 1300}, nil, []string{"hq"})
	if err == nil || !strings.Contains(err.Error(), "unstaging withheld databases") {
		t.Fatalf("commitAndPushJsonlBackup = %v, want the failed unstage named", err)
	}
	if subjects := backupSubjects(t, d, gitRepo); len(subjects) != 1 {
		t.Errorf("commits = %q; want the seed alone — the withheld export must not land", subjects)
	}
}

// TestCommitAndPushJsonlBackup_ExhaustedLocalBudgetFailsFast is the gt-ttqq8
// regression for the phase deadline: the local commands share one, so
// time.Until(localDeadline) reaches zero once an earlier one has spent it, and
// the git runner sets a context timeout only above zero (internal/git/exec.go)
// — the commit after that ran with no deadline at all. A commit that hangs
// holds jsonlGitBackupRunning, and every later backup trigger skips while it
// does. The phase refuses the command instead, from the first it cannot bound.
func TestCommitAndPushJsonlBackup_ExhaustedLocalBudgetFailsFast(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	if err := os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755); err != nil {
		t.Fatal(err)
	}
	writeNLines(t, filepath.Join(gitRepo, "testdb", "issues.jsonl"), 5)

	d.jsonlLocalPhaseTimeout = -time.Second

	err := d.commitAndPushJsonlBackup(gitRepo, []string{"testdb"}, map[string]int{"testdb": 5}, nil, nil)
	if err == nil {
		t.Fatal("a spent local phase budget must fail the tick, got nil")
	}
	if !contains(err.Error(), "git add") || !contains(err.Error(), "budget") {
		t.Errorf("error = %v; want the first unbindable command and the budget named", err)
	}
	if subjects := backupSubjects(t, d, gitRepo); len(subjects) != 1 {
		t.Errorf("commits = %q; want the init commit alone — a spent phase runs no git command", subjects)
	}
}

// TestCommitHoldsBackOnlyEvents is the gt-6nwdbk regression: a partial database
// with a count commits its issues file and holds back only its events files,
// where main unstaged the whole database.
func TestCommitHoldsBackOnlyEvents(t *testing.T) {
	t.Parallel()
	seed := map[string]string{"gt/issues.jsonl": "issues 1\n", "gt/events.jsonl": "events 1\n", "gt/events.export-state.json": "{\"v\":1}\n"}
	next := map[string]string{"gt/issues.jsonl": "issues 2, longer\n", "gt/events.jsonl": "events 2, longer\n", "gt/events.2.jsonl": "events shard two\n", "gt/events.export-state.json": "{\"v\":1,\"rows\":9}\n", "gt/.events-incoming/events.jsonl": "staged read\n"}
	tests := []struct {
		name           string
		counts         map[string]int
		failed, spiked []string
		committed      []string // the paths HEAD must carry from next
	}{
		{"a partial database with a count commits its issues file", map[string]int{"gt": 5}, nil, nil, []string{"gt/issues.jsonl"}},
		{"a partial database with no count is unstaged whole", map[string]int{}, nil, nil, nil},
		{"a partial database that also failed is unstaged whole", map[string]int{"gt": 5}, []string{"gt"}, nil, nil},
		{"a partial database that also spiked is unstaged whole", map[string]int{"gt": 5}, nil, []string{"gt"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, f := backupTestDaemon(t)
			remote := filepath.Join(t.TempDir(), "origin.git")
			f.InitBare(t, remote)
			f.Commit(t, remote, "main", "seed", seed)
			gitRepo := filepath.Join(t.TempDir(), "repo")
			f.Clone(t, remote, gitRepo)
			if err := os.MkdirAll(filepath.Join(gitRepo, "gt", eventsIncomingDir), 0755); err != nil {
				t.Fatal(err)
			}
			for p, content := range next {
				if err := os.WriteFile(filepath.Join(gitRepo, p), []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}

			if err := d.commitAndPushJsonlBackup(gitRepo, []string{"gt"}, tt.counts, tt.failed, tt.spiked, "gt"); err != nil {
				t.Fatalf("commitAndPushJsonlBackup: %v", err)
			}
			sizes, err := d.backupGitAt(gitRepo, 0).TreeFileSizes("HEAD")
			if err != nil {
				t.Fatalf("tree sizes: %v", err)
			}
			// seed's paths are all in next, so next names every path HEAD carries.
			for p := range next {
				want := int64(len(seed[p]))
				if slices.Contains(tt.committed, p) {
					want = int64(len(next[p]))
				}
				if got := sizes[p]; got != want {
					t.Errorf("HEAD carries %s at %d bytes, want %d", p, got, want)
				}
			}
		})
	}
}

// TestPartialWithheldPaths is the table of the paths a partial database holds back.
func TestPartialWithheldPaths(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		list func() ([]string, error)
		want []string
	}{
		{"every shard, in list order", func() ([]string, error) { return []string{"/repo/gt/events.jsonl", "/repo/gt/events.2.jsonl"}, nil }, []string{"gt/events.jsonl", "gt/events.2.jsonl", "gt/events.export-state.json", "gt/.events-incoming"}},
		{"no shard still names the state file and the incoming directory", func() ([]string, error) { return nil, nil }, []string{"gt/events.export-state.json", "gt/.events-incoming"}},
		{"a listing error names the whole database", func() ([]string, error) { return nil, errors.New("listing failed") }, []string{"gt", "gt.jsonl"}},
	}
	for _, tt := range tests {
		if got := partialWithheldPaths("gt", tt.list); !slices.Equal(got, tt.want) {
			t.Errorf("%s: partialWithheldPaths = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// TestStageGit_ReReadsTheBudgetForEachAttempt: runGitIndexOp retries an op that
// lost a race for the index lock, so a budget read once for the phase would let
// the retry outlive the deadline — and the command it then runs carries no
// deadline at all.
func TestStageGit_ReReadsTheBudgetForEachAttempt(t *testing.T) {
	t.Parallel()
	gitRepo := lockTestRepo(t)
	d := &Daemon{logger: log.New(io.Discard, "", 0)}

	reads, calls := 0, 0
	remaining := func() time.Duration {
		reads++
		if reads == 1 {
			return time.Minute
		}
		return -time.Second
	}
	err := d.stageGit(gitRepo, "git add", remaining, func(daemonGit) error {
		calls++
		return indexLockErr // the lock appeared between the check and git's attempt
	})
	if err == nil || !contains(err.Error(), "budget") {
		t.Fatalf("stageGit = %v; want the retried command refused on a spent budget", err)
	}
	if reads != 2 {
		t.Errorf("the budget was read %d time(s), want once per attempt", reads)
	}
	if calls != 1 {
		t.Errorf("the op ran %d time(s); the refused retry must not run it", calls)
	}
}

// commitAndPushJsonlBackup commits the exported files with the counts in the
// subject and pushes the branch to origin.
func TestCommitAndPushJsonlBackup_CommitsAndPushes(t *testing.T) {
	t.Parallel()
	d, f := backupTestDaemon(t)
	root := t.TempDir()
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	f.Commit(t, remote, "main", "seed", map[string]string{"README": "init\n"})
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)
	if err := os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755); err != nil {
		t.Fatal(err)
	}
	writeNLines(t, filepath.Join(gitRepo, "testdb", "issues.jsonl"), 5)

	if err := d.commitAndPushJsonlBackup(gitRepo, []string{"testdb", "gone"}, map[string]int{"testdb": 5}, []string{"gone"}, nil); err != nil {
		t.Fatalf("commitAndPushJsonlBackup: %v", err)
	}
	subject := backupSubjects(t, d, gitRepo)[0]
	if !strings.HasPrefix(subject, "backup ") || !strings.Contains(subject, ": testdb=5 [FAILED: gone]") {
		t.Errorf("commit subject = %q; want the counts and the failed database", subject)
	}
	head, _ := f.Open(gitRepo).Rev("HEAD")
	if tip := f.Ref(remote, "refs/heads/main"); tip != head {
		t.Errorf("origin main = %s, want the backup commit %s", tip, head)
	}

	// Nothing new to back up: no second commit, and origin already has HEAD, so
	// nothing to push either.
	if err := d.commitAndPushJsonlBackup(gitRepo, []string{"testdb"}, map[string]int{"testdb": 5}, nil, nil); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if again, _ := f.Open(gitRepo).Rev("HEAD"); again != head {
		t.Errorf("an unchanged export committed again (%s)", again)
	}
}

// TestCommitAndPushJsonlBackup_RetriesUnpushedCommitWhenNothingStaged is the
// gt-fxm2i regression for the push half of the bug: a tick that committed and
// failed to push used to be reported as success by the next tick, whose
// identical exports staged nothing. The push must be retried, and its failure
// still surfaced, so syncJsonlGitBackup keeps the failure counter and its alert.
func TestCommitAndPushJsonlBackup_RetriesUnpushedCommitWhenNothingStaged(t *testing.T) {
	t.Parallel()
	d, f := backupTestDaemon(t)
	root := t.TempDir()

	// origin carries an unrelated history, so every push is rejected
	// non-fast-forward — the shape of "commit made, push fails".
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	f.Commit(t, remote, "main", "remote-only", map[string]string{"remote.txt": "x\n"})

	gitRepo := filepath.Join(root, "repo")
	if err := os.MkdirAll(gitRepo, 0755); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, d, gitRepo)
	f.AddRemote(t, gitRepo, "origin", remote)
	if err := os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755); err != nil {
		t.Fatal(err)
	}
	writeNLines(t, filepath.Join(gitRepo, "testdb", "issues.jsonl"), 5)

	// Tick 1: commits locally, fails to push.
	if err := d.commitAndPushJsonlBackup(gitRepo, []string{"testdb"}, map[string]int{"testdb": 5}, nil, nil); err == nil {
		t.Fatal("tick 1: expected the push to fail, got nil")
	}
	subjects := backupSubjects(t, d, gitRepo)
	if len(subjects) != 2 || !strings.HasPrefix(subjects[0], "backup ") {
		t.Fatalf("tick 1 subjects = %q, want an init commit and one backup commit", subjects)
	}

	// Tick 2: identical exports, nothing staged. The unpushed commit must be
	// retried — reported as a failure, not a success.
	if err := d.commitAndPushJsonlBackup(gitRepo, []string{"testdb"}, map[string]int{"testdb": 5}, nil, nil); err == nil {
		t.Fatal("tick 2: an unpushed commit must not be reported as success")
	}
	if again := backupSubjects(t, d, gitRepo); len(again) != len(subjects) {
		t.Errorf("tick 2 added a commit: %q", again)
	}
}

// TestCommitAndPushJsonlBackup_PushesUnpushedCommitWhenNothingStaged is the
// other half of gt-fxm2i: once origin accepts the previously unpushed commit,
// the push-less tick reports success, which is what lets syncJsonlGitBackup
// reset its failure counter and clear the push alert.
func TestCommitAndPushJsonlBackup_PushesUnpushedCommitWhenNothingStaged(t *testing.T) {
	t.Parallel()
	d, f := backupTestDaemon(t)
	root := t.TempDir()
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	f.Commit(t, remote, "main", "seed", map[string]string{"README": "init\n"})
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)
	if err := os.MkdirAll(filepath.Join(gitRepo, "testdb"), 0755); err != nil {
		t.Fatal(err)
	}

	// A backup commit that never reached origin — the state a failed push
	// leaves behind.
	commitBackup(t, d, gitRepo, "testdb", 5)
	head, err := f.Open(gitRepo).Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if tip := f.Ref(remote, "refs/heads/main"); tip == head {
		t.Fatal("fixture: the backup commit should not be on origin yet")
	}

	if err := d.commitAndPushJsonlBackup(gitRepo, []string{"testdb"}, map[string]int{"testdb": 5}, nil, nil); err != nil {
		t.Fatalf("tick with an unpushed commit: %v", err)
	}
	if tip := f.Ref(remote, "refs/heads/main"); tip != head {
		t.Errorf("origin main = %s, want the previously unpushed commit %s", tip, head)
	}
}

// TestIsOversizeFilePushError pins the classifier the recovery hangs off:
// GitHub's per-file refusal is recognized, and the other push failures the
// backup sees are not — a non-fast-forward rejection is not a reason to
// replace the unpushed range. Each phrase is the refusal itself, so a lone
// fragment of one is not a match either: arming this recovery drops commits.
func TestIsOversizeFilePushError(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		errMsg string
		want   bool
	}{
		{"GH001", "git push: remote: error: GH001: Large files detected. You may want to try Git Large File Storage - https://git-lfs.github.com.", true},
		{"per-file limit", "git push: remote: error: File hq/events.jsonl is 100.08 MB; this exceeds GitHub's file size limit of 100.00 MB", true},
		{"bare GH001", "git push: remote: error: GH001: something else entirely", false},
		{"bare fragment", "git push: remote: error: Large files detected.", false},
		{"non-fast-forward", "git push: To /tmp/origin.git\n ! [rejected]        main -> main (non-fast-forward)", false},
		{"auth failure", "git push: fatal: Authentication failed for 'https://github.com/x/y'", false},
		{"postBuffer 400", "git push: error: RPC failed; HTTP 400 curl 22 The requested URL returned error: 400", false},
		{"timeout", "git push: context deadline exceeded", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isOversizeFilePushError(tt.errMsg); got != tt.want {
				t.Errorf("isOversizeFilePushError(%q) = %v, want %v", tt.errMsg, got, tt.want)
			}
		})
	}
}

// oversizeBackupFixture is a backup repository cloned from a remote whose main
// is at the returned seed commit, with a file limit small enough for a test to
// exceed — mirrored on both sides, so the remote refuses exactly what the
// daemon considers too large.
func oversizeBackupFixture(t *testing.T) (d *Daemon, f *gitfake.Fake, gitRepo, remote, seed string, limit int64) {
	t.Helper()
	d, f = backupTestDaemon(t)
	limit = 1024
	d.jsonlPushFileLimit = limit
	f.SetPushFileLimit(limit)
	root := t.TempDir()
	remote = filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	f.Commit(t, remote, "main", "seed", map[string]string{"README": "init\n"})
	gitRepo = filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)
	seed = f.Ref(remote, "refs/heads/main")
	return d, f, gitRepo, remote, seed, limit
}

// TestCommitAndPushJsonlBackup_ReplacesUnpushedHistoryOverAnOversizeFile is
// the gt-q30zx regression, and the acceptance criterion of that bead.
//
// A tick whose export was just fixed still cannot push: the remote weighs the
// objects the push sends, and the commit made before the export sharded its
// tables keeps its over-limit blob reachable from HEAD. The tick
// must replace that unpushed range with one commit on origin's tip, whose tree
// holds no such file, and push it.
func TestCommitAndPushJsonlBackup_ReplacesUnpushedHistoryOverAnOversizeFile(t *testing.T) {
	t.Parallel()
	d, f, gitRepo, remote, seed, limit := oversizeBackupFixture(t)
	dbDir := filepath.Join(gitRepo, "hq")
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatal(err)
	}

	// The history this bead is about, as two unpushed commits: the export
	// before sharding wrote one over-limit file, the sharded export after it
	// writes only files the limit accepts.
	big := bytes.Repeat([]byte("x"), int(limit)*2)
	if err := os.WriteFile(filepath.Join(dbDir, "events.jsonl"), big, 0644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, d, gitRepo, "backup 2026-10-16 10:00 m2: hq=1")
	if err := os.WriteFile(filepath.Join(dbDir, "events.jsonl"), []byte("x\n"), 0644); err != nil {
		t.Fatal(err)
	}
	writeNLines(t, filepath.Join(dbDir, "issues.jsonl"), 5)
	commitAll(t, d, gitRepo, "backup 2026-10-16 10:15 m2: hq=5")

	// The tick re-exports the same sharded files, so it has nothing to commit:
	// only the push can fail, and it fails until the unpushed range is gone.
	if err := d.commitAndPushJsonlBackup(gitRepo, []string{"hq"}, map[string]int{"hq": 5}, nil, nil); err != nil {
		t.Fatalf("a tick whose unpushed history holds an over-limit file should recover, got: %v", err)
	}

	head, err := f.Open(gitRepo).Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if tip := f.Ref(remote, "refs/heads/main"); tip != head {
		t.Fatalf("origin main = %s, want the replacing commit %s", tip, head)
	}
	// Exactly one commit carries the export now, parented on origin's tip: the
	// range holding the over-limit blob went rather than being pushed.
	if parents := f.Parents(head); len(parents) != 1 || parents[0] != seed {
		t.Fatalf("the replacing commit's parents = %v, want origin's tip %s alone", parents, seed)
	}
	sizes, err := d.backupGitAt(gitRepo, 0).TreeFileSizes("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if len(sizes) == 0 {
		t.Fatal("the replacing commit's tree is empty")
	}
	for path, size := range sizes {
		if size > limit {
			t.Errorf("%s is %d bytes in the pushed tree, over the %d-byte limit the remote refuses", path, size, limit)
		}
	}
	// The replacing commit keeps this tick's subject, counts and metric
	// version included: the spike baseline is read back out of these lines.
	if subject := backupSubjects(t, d, gitRepo)[0]; !strings.HasPrefix(subject, "backup ") || !strings.Contains(subject, ": hq=5") {
		t.Errorf("commit subject = %q; want this tick's counts", subject)
	}
}

// TestCommitAndPushJsonlBackup_KeepsHistoryWhenTheExportIsStillOversize is the
// other half of gt-q30zx: replacing the unpushed range only helps when the
// tree being committed fits. A file still over the limit means the export is
// what needs fixing, so the recovery must decline, name the file, and leave
// the branch where it is rather than flatten the history into another refusal.
func TestCommitAndPushJsonlBackup_KeepsHistoryWhenTheExportIsStillOversize(t *testing.T) {
	t.Parallel()
	d, f, gitRepo, remote, seed, limit := oversizeBackupFixture(t)
	dbDir := filepath.Join(gitRepo, "hq")
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("x"), int(limit)*2)
	if err := os.WriteFile(filepath.Join(dbDir, "events.jsonl"), big, 0644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, d, gitRepo, "backup 2026-10-16 10:00 m2: hq=1")
	commit, err := f.Open(gitRepo).Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}

	err = d.commitAndPushJsonlBackup(gitRepo, []string{"hq"}, map[string]int{"hq": 1}, nil, nil)
	if err == nil {
		t.Fatal("a push refused for an over-limit file must stay a failure while the export holds it")
	}
	if !strings.Contains(err.Error(), "hq/events.jsonl") || !strings.Contains(err.Error(), fmt.Sprintf("%d bytes", len(big))) {
		t.Errorf("error = %v; want it to name the over-limit file and its size", err)
	}
	if head, _ := f.Open(gitRepo).Rev("HEAD"); head != commit {
		t.Errorf("HEAD = %s, want the unpushed commit %s left alone", head, commit)
	}
	if tip := f.Ref(remote, "refs/heads/main"); tip != seed {
		t.Errorf("origin main = %s, want it still at the seed %s", tip, seed)
	}
}

// TestOverLimitFilesBoundary pins the daemon's size check to the boundary the
// remote uses: a file of exactly limit bytes is one a push carries, so only a
// bigger one is over the limit — read the other way round, the recovery
// declines the drop that would let the push through.
func TestOverLimitFilesBoundary(t *testing.T) {
	t.Parallel()
	const limit = 1024
	for _, tt := range []struct {
		name  string
		sizes map[string]int64
		want  []string
	}{
		{"under the limit", map[string]int64{"hq/issues.jsonl": limit - 1}, nil},
		{"at the limit", map[string]int64{"hq/issues.jsonl": limit}, nil},
		{"over the limit", map[string]int64{"hq/issues.jsonl": limit + 1},
			[]string{fmt.Sprintf("hq/issues.jsonl (%d bytes)", limit+1)}},
		{"both, in path order", map[string]int64{"hq/issues.jsonl": limit + 1, "hq/events.jsonl": limit + 2},
			[]string{fmt.Sprintf("hq/events.jsonl (%d bytes)", limit+2), fmt.Sprintf("hq/issues.jsonl (%d bytes)", limit+1)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := overLimitFiles(tt.sizes, limit); !slices.Equal(got, tt.want) {
				t.Errorf("overLimitFiles(%v, %d) = %q, want %q", tt.sizes, limit, got, tt.want)
			}
		})
	}
}

// TestCommitAndPushJsonlBackup_RecoversWhenTheExportSitsAtTheLimit is the
// boundary half of the recovery's size guard: a tree whose largest
// file is exactly the limit is one the remote accepts, so the tick must
// replace the unpushed range and push rather than decline as though the export
// were too big.
func TestCommitAndPushJsonlBackup_RecoversWhenTheExportSitsAtTheLimit(t *testing.T) {
	t.Parallel()
	d, f, gitRepo, remote, seed, limit := oversizeBackupFixture(t)
	dbDir := filepath.Join(gitRepo, "hq")
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatal(err)
	}
	// The over-limit blob sits in the commit below; the tree on top of it
	// holds a file of exactly the limit.
	if err := os.WriteFile(filepath.Join(dbDir, "events.jsonl"), bytes.Repeat([]byte("x"), int(limit)*2), 0644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, d, gitRepo, "backup 2026-10-16 10:00 m2: hq=1")
	if err := os.WriteFile(filepath.Join(dbDir, "events.jsonl"), bytes.Repeat([]byte("y"), int(limit)), 0644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, d, gitRepo, "backup 2026-10-16 10:15 m2: hq=1")

	if err := d.commitAndPushJsonlBackup(gitRepo, []string{"hq"}, map[string]int{"hq": 1}, nil, nil); err != nil {
		t.Fatalf("a tick whose tree sits exactly at the limit should recover, got: %v", err)
	}
	head, err := f.Open(gitRepo).Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if tip := f.Ref(remote, "refs/heads/main"); tip != head {
		t.Fatalf("origin main = %s, want the replacing commit %s", tip, head)
	}
	if parents := f.Parents(head); len(parents) != 1 || parents[0] != seed {
		t.Fatalf("the replacing commit's parents = %v, want origin's tip %s alone", parents, seed)
	}
}

// TestRecoverOversizeBackupPush_DeclinesWhenOriginTipIsUnknown pins the first
// guard: without origin/<branch>'s tip there is no telling which commits are
// unpushed, so the range under HEAD stays.
func TestRecoverOversizeBackupPush_DeclinesWhenOriginTipIsUnknown(t *testing.T) {
	t.Parallel()
	d, f, gitRepo, _, _, _ := oversizeBackupFixture(t)
	head, err := f.Open(gitRepo).Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	err = d.recoverOversizeBackupPush(gitRepo, "release", "backup 2026-10-16 10:00 m2: hq=1")
	if err == nil || !strings.Contains(err.Error(), "origin/release's tip is not known locally") {
		t.Fatalf("error = %v, want the unknown origin tip named", err)
	}
	if now, _ := f.Open(gitRepo).Rev("HEAD"); now != head {
		t.Errorf("HEAD = %s, want the untouched %s", now, head)
	}
}

// TestRecoverOversizeBackupPush_DeclinesWhenOriginAlreadyCarriesHead pins the
// guard against a refusal that is not about the unpushed range at all: with
// origin's tip at HEAD there is nothing for a replacing commit to carry.
func TestRecoverOversizeBackupPush_DeclinesWhenOriginAlreadyCarriesHead(t *testing.T) {
	t.Parallel()
	d, f, gitRepo, _, _, _ := oversizeBackupFixture(t)
	head, err := f.Open(gitRepo).Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	f.SetRef(t, gitRepo, "refs/remotes/origin/main", head)
	err = d.recoverOversizeBackupPush(gitRepo, "main", "backup 2026-10-16 10:00 m2: hq=1")
	if err == nil || !strings.Contains(err.Error(), "already carries HEAD") {
		t.Fatalf("error = %v, want the refusal declined", err)
	}
	if now, _ := f.Open(gitRepo).Rev("HEAD"); now != head {
		t.Errorf("HEAD = %s, want the untouched %s", now, head)
	}
}

// TestRecoverOversizeBackupPush_DeclinesWhenOriginHoldsUnaccountedCommits is
// the gt-63sz hazard: origin's branch moved on without this clone, so the
// commits HEAD cannot account for would go with a replacement the clone has no
// standing to make. HEAD and origin both stay where they are.
func TestRecoverOversizeBackupPush_DeclinesWhenOriginHoldsUnaccountedCommits(t *testing.T) {
	t.Parallel()
	d, f, gitRepo, remote, _, _ := oversizeBackupFixture(t)
	ahead := f.Commit(t, remote, "main", "operator commit", map[string]string{"README": "operator\n"})
	f.SetRef(t, gitRepo, "refs/remotes/origin/main", ahead)
	head, err := f.Open(gitRepo).Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	err = d.recoverOversizeBackupPush(gitRepo, "main", "backup 2026-10-16 10:00 m2: hq=1")
	if err == nil || !strings.Contains(err.Error(), "cannot account for") {
		t.Fatalf("error = %v, want the unaccounted range declined", err)
	}
	if now, _ := f.Open(gitRepo).Rev("HEAD"); now != head {
		t.Errorf("HEAD = %s, want the untouched %s", now, head)
	}
	if tip := f.Ref(remote, "refs/heads/main"); tip != ahead {
		t.Errorf("origin main = %s, want it still at the operator commit %s", tip, ahead)
	}
}

// TestSyncJsonlGitBackup_AllExportsFailedEscalates is the gt-fxm2i regression
// for the export phase: when every database fails to export, the cycle must
// escalate, not merely log — matching the init and no-databases paths.
func TestSyncJsonlGitBackup_AllExportsFailedEscalates(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	rec := notifyfake.New()
	d := &Daemon{
		logger:   log.New(&logs, "", 0),
		config:   &Config{TownRoot: townRoot},
		notifier: rec,
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, Databases: []string{"hq", "gt"}},
		}},
	}
	useGitfake(t, d)
	d.jsonlExportFn = func(db, gitRepo, dataDir string, scrub bool) (int, error) {
		return 0, errors.New("dolt: database not found")
	}

	d.syncJsonlGitBackup()

	got := rec.Escalations()
	if len(got) != 1 || got[0].Escalation.Fingerprint != alertKeyJSONLExport {
		t.Fatalf("escalations = %+v, want one under %s", got, alertKeyJSONLExport)
	}
	reason := got[0].Escalation.Reason
	if !strings.Contains(reason, "hq") || !strings.Contains(reason, "gt") {
		t.Errorf("escalation reason = %q, want both failed databases named", reason)
	}
}

// TestSyncJsonlGitBackupFilterTickDoesNotHalt is the gt-tx0ia regression: a
// tick that filters one bead must commit the same count metric as the clean tick
// before it. The filter tick used to commit the issues.jsonl line count against
// a baseline holding the all-tables total, which the spike guard read as a 70%
// drop, so the backup halted and the baseline could never advance.
//
// The tick is asserted to commit, and the assertion is on that commit: a filter
// tick whose export is byte-identical to the previous one commits nothing, so
// checking whatever commits happen to exist passes without ever reading a
// filter-tick count.
func TestSyncJsonlGitBackupFilterTickDoesNotHalt(t *testing.T) {
	t.Parallel()
	const (
		cleanIssues   = 30 // real issue rows in the clean tick
		supplemental  = 70 // rows across the supplemental tables per tick
		cleanCount    = cleanIssues + supplemental
		pollutedTitle = "Test Issue 42"
	)
	// The filter tick exports one more real issue row as well as the stray test
	// bead, so its filtered export still differs from the previous commit and
	// the tick commits a count to check. Without the extra row the two exports
	// are byte-identical, the tick has nothing to commit, and the count metric
	// this test exists to guard is never exercised.
	realIssues := cleanIssues
	filteredCount := cleanIssues + 1 + supplemental

	d, f := backupTestDaemon(t)
	root := t.TempDir()
	townRoot := filepath.Join(root, "town")
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	// The seed commit carries a count so the spike guard has a baseline.
	f.Commit(t, remote, "main", fmt.Sprintf("%shq=%d", seedSubjectPrefix, cleanCount), map[string]string{"README": "init\n"})
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)

	rec := notifyfake.New()
	d.config = &Config{TownRoot: townRoot}
	d.notifier = rec
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, GitRepo: gitRepo, Databases: []string{"hq"}},
	}}

	// polluted adds one test-titled bead to the export, as a tick with a stray
	// test bead does. exportDatabaseToJsonl counts it, like every other row.
	polluted := false
	d.jsonlExportFn = func(db, repo, dataDir string, scrub bool) (int, error) {
		dbDir := filepath.Join(repo, db)
		if err := os.MkdirAll(dbDir, 0755); err != nil {
			return 0, err
		}
		writeNLines(t, filepath.Join(dbDir, "issues.jsonl"), realIssues)
		total := realIssues
		if polluted {
			bad, _ := json.Marshal(map[string]interface{}{"id": "hq-bad1", "title": pollutedTitle})
			fh, err := os.OpenFile(filepath.Join(dbDir, "issues.jsonl"), os.O_APPEND|os.O_WRONLY, 0644)
			if err != nil {
				return 0, err
			}
			_, err = fh.Write(append(bad, '\n'))
			fh.Close()
			if err != nil {
				return 0, err
			}
			total++
		}
		writeNLines(t, filepath.Join(dbDir, "comments.jsonl"), supplemental)
		return total + supplemental, nil
	}

	d.syncJsonlGitBackup()
	if got := rec.Escalations(); len(got) != 0 {
		t.Fatalf("clean tick escalated: %+v", got)
	}
	beforeTick := backupSubjects(t, d, gitRepo)
	if first := beforeTick[0]; !strings.Contains(first, fmt.Sprintf(": hq=%d", cleanCount)) {
		t.Fatalf("clean tick subject = %q, want hq=%d", first, cleanCount)
	}

	// The same data plus one real issue row and one pollution bead the filter
	// removes. The filter leaves the committed export holding the extra real
	// row and no test bead, so the tick commits.
	realIssues = cleanIssues + 1
	polluted = true
	d.syncJsonlGitBackup()

	for _, e := range rec.Escalations() {
		if e.Escalation.Fingerprint == alertKeyJSONLSpike {
			t.Fatalf("filter tick halted on a spike: %s", e.Escalation.Reason)
		}
	}
	subjects := backupSubjects(t, d, gitRepo)
	if len(subjects) != len(beforeTick)+1 {
		t.Fatalf("filter tick made %d commit(s), want exactly 1 — with no commit the count metric goes unchecked", len(subjects)-len(beforeTick))
	}
	// The count is the export total minus the filtered bead: the pre-filter
	// total (31 issues + 70 supplemental) less the 1 removed. The issues.jsonl
	// line count left on disk is 31, and that is what the tick used to commit —
	// a 69% drop from the 100 baseline, which halted the backup.
	if got, want := subjects[0], fmt.Sprintf(": hq=%d", filteredCount); !strings.Contains(got, want) {
		t.Errorf("filter tick subject = %q, want %s — the exported total less the filtered bead, not the issues.jsonl line count", got, want)
	}
	data, err := os.ReadFile(filepath.Join(gitRepo, "hq", "issues.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), pollutedTitle) {
		t.Error("the pollution filter did not remove the test bead; the tick did not exercise the filter path")
	}
}

// TestTriggerJsonlGitBackup_SkipsWhenNotDue is the regression test for
// gt-ima2/gt-gxpwc applied to jsonl_git_backup: with a recent last-run record
// on disk, the trigger must decline to start a cycle rather than firing on
// every tick (or every restart) regardless of the persisted schedule.
func TestTriggerJsonlGitBackup_SkipsWhenNotDue(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := savePatrolLastRun(townRoot, "jsonl_git_backup", time.Now()); err != nil {
		t.Fatalf("seed last run: %v", err)
	}

	var buf strings.Builder
	d := &Daemon{
		logger: log.New(&buf, "", 0),
		config: &Config{TownRoot: townRoot},
		patrolConfig: &DaemonPatrolConfig{
			Patrols: &PatrolsConfig{
				JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true},
			},
		},
	}

	d.triggerJsonlGitBackup()
	if d.jsonlGitBackupRunning.Load() {
		t.Error("a declined trigger must not set the running guard")
	}
	if !contains(buf.String(), "not due") {
		t.Errorf("expected a not-due log line, got: %q", buf.String())
	}
}

// partialExportFaults decides what a tick's exports do: every database named in
// failing returns the deadline error, every database named in partial writes a
// short issues file and two events shards and returns a partial-export error
// with held as its reported count (and skips the issues file when noIssues
// names it), and the others export ten rows each. A caller flips the maps
// between ticks to drive a failure, a recovery and a relapse through one daemon.
type partialExportFaults struct {
	failing  map[string]bool
	partial  map[string]bool
	started  map[string]time.Time
	held     map[string]int
	noIssues map[string]bool
}

// partialExportDaemon wires a daemon over a fake remote with a seeded baseline
// and two databases, hq and gt.
func partialExportDaemon(t *testing.T, faults *partialExportFaults) (*Daemon, *notifyfake.Recorder) {
	t.Helper()
	d, f := backupTestDaemon(t)
	root := t.TempDir()
	townRoot := filepath.Join(root, "town")
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	f.Commit(t, remote, "main", seedSubjectPrefix+"hq=10 gt=10", map[string]string{"README": "init\n"})
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)

	rec := notifyfake.New()
	d.config = &Config{TownRoot: townRoot}
	d.notifier = rec
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, GitRepo: gitRepo, Databases: []string{"hq", "gt"}},
	}}
	d.jsonlExportFn = func(db, repo, dataDir string, scrub bool) (int, error) {
		if faults.failing[db] {
			return 0, errors.New("context deadline exceeded")
		}
		dbDir := filepath.Join(repo, db)
		if err := os.MkdirAll(dbDir, 0755); err != nil {
			return 0, err
		}
		if faults.partial[db] {
			if !faults.noIssues[db] {
				writeNLines(t, filepath.Join(dbDir, "issues.jsonl"), 3)
			}
			writeNLines(t, filepath.Join(dbDir, "events.jsonl"), 2)
			writeNLines(t, filepath.Join(dbDir, "events.2.jsonl"), 1)
			held := faults.held[db]
			if started := faults.started[db]; !started.IsZero() {
				return held, fmt.Errorf("%s: 4 rows so far: %w", db, eventsExportPartialError{FullStartedAt: started, PriorRows: held})
			}
			return held, fmt.Errorf("%s: 4 rows so far: %w", db, errEventsExportPartial)
		}
		writeNLines(t, filepath.Join(dbDir, "issues.jsonl"), 10)
		return 10, nil
	}
	return d, rec
}

// TestBackupCycleWithholdsAPartialExport: a database whose full events export
// is still in progress is held back like a failed one — its files unstaged and
// the subject naming it [PARTIAL: db] — without raising the export alert or
// clearing one that is standing.
func TestBackupCycleWithholdsAPartialExport(t *testing.T) {
	t.Parallel()

	t.Run("holds back one database while another exports", func(t *testing.T) {
		faults := &partialExportFaults{partial: map[string]bool{"hq": true}}
		d, rec := partialExportDaemon(t, faults)
		gitRepo := d.patrolConfig.Patrols.JsonlGitBackup.GitRepo

		d.syncJsonlGitBackup()

		if open := rec.OpenEscalations(alertKeyJSONLExport); len(open) != 0 {
			t.Errorf("a partial export raised the export alert: %+v", open)
		}
		subjects := backupSubjects(t, d, gitRepo)
		if len(subjects) < 2 {
			t.Fatalf("subjects = %v, want a new backup commit for the exported database", subjects)
		}
		if !strings.Contains(subjects[0], "[PARTIAL: hq]") || strings.Contains(subjects[0], "[FAILED:") || strings.Contains(subjects[0], "hq=") {
			t.Errorf("subject = %q, want [PARTIAL: hq], with no [FAILED:] marker and no hq count", subjects[0])
		}
		g := d.backupGitAt(gitRepo, 0)
		head, err := g.Rev("HEAD")
		if err != nil {
			t.Fatalf("rev HEAD: %v", err)
		}
		sizes, err := g.TreeFileSizes(head)
		if err != nil {
			t.Fatalf("tree sizes: %v", err)
		}
		for path := range sizes {
			if strings.HasPrefix(path, "hq/") || path == "hq.jsonl" {
				t.Errorf("HEAD carries %s from the partial database, want its files unstaged", path)
			}
		}
		if sizes["gt/issues.jsonl"] == 0 {
			t.Errorf("HEAD = %v, want the exported gt/issues.jsonl committed", sizes)
		}
	})

	t.Run("keeps a standing export alert", func(t *testing.T) {
		faults := &partialExportFaults{failing: map[string]bool{"hq": true}}
		d, rec := partialExportDaemon(t, faults)

		d.syncJsonlGitBackup()
		if open := rec.OpenEscalations(alertKeyJSONLExport); len(open) != 1 {
			t.Fatalf("the failing tick left open escalations = %+v, want one", open)
		}
		delete(faults.failing, "hq")
		faults.partial = map[string]bool{"hq": true}
		d.syncJsonlGitBackup()

		open := rec.OpenEscalations(alertKeyJSONLExport)
		if len(open) != 1 {
			t.Fatalf("after a partial cycle, open escalations = %+v, want the standing alert kept", open)
		}
		if open[0].Occurrences != 1 {
			t.Errorf("escalation occurrences = %d, want 1 — the partial cycle raised or cleared the alert", open[0].Occurrences)
		}
	})

	t.Run("only partial databases raises no export alert", func(t *testing.T) {
		faults := &partialExportFaults{partial: map[string]bool{"hq": true, "gt": true}}
		d, rec := partialExportDaemon(t, faults)

		d.syncJsonlGitBackup()

		if open := rec.OpenEscalations(alertKeyJSONLExport); len(open) != 0 {
			t.Errorf("a cycle of only partial databases raised the export alert: %+v", open)
		}
	})
}

// TestBackupCycleCommitsAPartialDatabasesOtherTables: a counted partial database
// commits its non-events tables with its count in the subject, while one with
// no issues shard halts the cycle before committing anything.
func TestBackupCycleCommitsAPartialDatabasesOtherTables(t *testing.T) {
	t.Parallel()

	t.Run("a counted partial database commits its other tables", func(t *testing.T) {
		t.Parallel()
		d, _ := partialExportDaemon(t, &partialExportFaults{partial: map[string]bool{"hq": true}, held: map[string]int{"hq": 12}})
		gitRepo := d.patrolConfig.Patrols.JsonlGitBackup.GitRepo

		d.syncJsonlGitBackup()

		subjects := backupSubjects(t, d, gitRepo)
		if len(subjects) < 2 {
			t.Fatalf("subjects = %v, want a new backup commit", subjects)
		}
		if want := fmt.Sprintf("m%d: hq=12 gt=10 [PARTIAL: hq]", countMetricVersion); !strings.Contains(subjects[0], want) {
			t.Errorf("subject = %q, want it to contain %q", subjects[0], want)
		}
		sizes, err := d.backupGitAt(gitRepo, 0).TreeFileSizes("HEAD")
		if err != nil {
			t.Fatalf("tree sizes: %v", err)
		}
		if sizes["hq/issues.jsonl"] == 0 {
			t.Errorf("HEAD = %v, want the partial database's issues.jsonl committed", sizes)
		}
		for _, path := range []string{"hq/events.jsonl", "hq/events.2.jsonl"} {
			if _, ok := sizes[path]; ok {
				t.Errorf("HEAD = %v, want %s absent — the partial database's events files must stay unstaged", sizes, path)
			}
		}
	})

	t.Run("a counted partial database with no issues shard halts the cycle", func(t *testing.T) {
		t.Parallel()
		faults := &partialExportFaults{partial: map[string]bool{"hq": true}, held: map[string]int{"hq": 12}, noIssues: map[string]bool{"hq": true}}
		d, rec := partialExportDaemon(t, faults)
		gitRepo := d.patrolConfig.Patrols.JsonlGitBackup.GitRepo

		d.syncJsonlGitBackup()

		if subjects := backupSubjects(t, d, gitRepo); len(subjects) != 1 {
			t.Errorf("subjects = %v, want only the seed — the failed scan must halt before committing", subjects)
		}
		open := rec.OpenEscalations(alertKeyJSONLScrub)
		if len(open) != 1 {
			t.Fatalf("open %s escalations = %+v, want one", alertKeyJSONLScrub, open)
		}
		if !strings.Contains(open[0].Reason, "post-scrub verification could not read the export") {
			t.Errorf("reason = %q, want it to name the unreadable export", open[0].Reason)
		}
	})
}

// TestBackupCyclePartialCountIsGuarded: the spike guard still judges a partial
// database's count: a jump far above the spike growth cap, or no count at all,
// withholds that database whole.
func TestBackupCyclePartialCountIsGuarded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		held      int
		wantSpike bool
	}{
		{"a count far above the spike growth cap is withheld whole", defaultSpikeGrowthCap * 5, true},
		{"a count of 0 is withheld whole", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			faults := &partialExportFaults{partial: map[string]bool{"hq": true}, held: map[string]int{"hq": tc.held}}
			d, rec := partialExportDaemon(t, faults)
			gitRepo := d.patrolConfig.Patrols.JsonlGitBackup.GitRepo
			d.syncJsonlGitBackup()

			subjects := backupSubjects(t, d, gitRepo)
			if len(subjects) < 2 {
				t.Fatalf("subjects = %v, want a new backup commit", subjects)
			}
			subject := subjects[0]
			if !strings.Contains(subject, "[PARTIAL: hq]") {
				t.Errorf("subject = %q, want [PARTIAL: hq]", subject)
			}
			sizes, err := d.backupGitAt(gitRepo, 0).TreeFileSizes("HEAD")
			if err != nil {
				t.Fatalf("tree sizes: %v", err)
			}
			for path := range sizes {
				if strings.HasPrefix(path, "hq/") || path == "hq.jsonl" {
					t.Errorf("HEAD carries %s from the withheld partial database, want it withheld whole", path)
				}
			}
			if sizes["gt/issues.jsonl"] == 0 {
				t.Errorf("HEAD = %v, want the healthy gt/issues.jsonl committed", sizes)
			}
			open := rec.OpenEscalations(alertKeyJSONLSpike)
			if tc.wantSpike {
				if len(open) != 1 {
					t.Fatalf("open %s escalations = %+v, want one", alertKeyJSONLSpike, open)
				}
				if !strings.Contains(subject, "[SPIKE: hq]") || !strings.Contains(subject, "hq=10") {
					t.Errorf("subject = %q, want [SPIKE: hq] kept at its last verified hq=10", subject)
				}
			} else {
				if len(open) != 0 {
					t.Errorf("open %s escalations = %+v, want none for a database with no count", alertKeyJSONLSpike, open)
				}
				if strings.Contains(subject, "hq=") {
					t.Errorf("subject = %q, want no hq count for a database with no count", subject)
				}
			}
		})
	}
}

// TestBackupCycleAgedPartialExportIsFailed: a partial events pass in progress
// for eventsPartialFailAfter or more raises the export alert naming the database
// and its start time; a younger pass raises none and is only held back. An aged
// pass stays failed and withheld whole even when the export reports a count.
func TestBackupCycleAgedPartialExportIsFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		age       time.Duration
		held      int
		wantAlert bool
	}{
		{eventsPartialFailAfter, 0, true},
		{eventsPartialFailAfter - time.Second, 0, false},
		{eventsPartialFailAfter, 12, true},
	} {
		started := eventsFailureNow.Add(-tc.age)
		d, rec := partialExportDaemon(t, &partialExportFaults{
			partial: map[string]bool{"hq": true},
			started: map[string]time.Time{"hq": started},
			held:    map[string]int{"hq": tc.held},
		})
		d.clock = clockwork.NewFakeClockAt(eventsFailureNow)
		d.syncJsonlGitBackup()
		open := rec.OpenEscalations(alertKeyJSONLExport)
		if tc.wantAlert != (len(open) == 1) {
			t.Fatalf("age %s held %d: open %s escalations = %+v, want alert %v", tc.age, tc.held, alertKeyJSONLExport, open, tc.wantAlert)
		}
		if !tc.wantAlert {
			continue
		}
		listed, failed := exportAlertFailures(t, open[0].Reason)
		if at := started.UTC().Format(time.RFC3339); !slices.Equal(listed, []string{"hq"}) || !strings.Contains(failed["hq"], at) {
			t.Errorf("reason = %q names %v with %q, want hq and start %s", open[0].Reason, listed, failed["hq"], at)
		}
		if tc.held == 0 {
			continue
		}
		gitRepo := d.patrolConfig.Patrols.JsonlGitBackup.GitRepo
		subjects := backupSubjects(t, d, gitRepo)
		if len(subjects) < 2 || !strings.Contains(subjects[0], "[FAILED: hq]") || strings.Contains(subjects[0], "hq=") {
			t.Errorf("subjects = %q, want [FAILED: hq] and no hq count", subjects)
		}
		sizes, err := d.backupGitAt(gitRepo, 0).TreeFileSizes("HEAD")
		if err != nil {
			t.Fatalf("tree sizes: %v", err)
		}
		for path := range sizes {
			if strings.HasPrefix(path, "hq/") || path == "hq.jsonl" {
				t.Errorf("HEAD carries %s from the aged partial database, want it withheld whole", path)
			}
		}
	}
}

// TestEventsFullPassIsWeekly: a finished events export 6 days 23 hours old
// still appends, and one 7 days old is read in full.
func TestEventsFullPassIsWeekly(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	d.clock = clk
	fake := &eventsTableFake{rows: []eventsTestRow{{"e1", "2026-10-31 10:00:00"}, {"e2", "2026-10-31 10:01:00"}}}
	d.jsonlTableExportFn = fake.exporter(t, nil)
	gitRepo := t.TempDir()
	dbDir, dataDir := filepath.Join(gitRepo, "hq"), t.TempDir()
	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("first export: %v", err)
	}
	fake.rows = append(fake.rows, eventsTestRow{"e3", "2026-10-31 10:02:00"})
	clk.Advance(7*24*time.Hour - time.Hour)
	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("export 6 days 23 hours old: %v", err)
	}
	if q := rowQueries(fake.queries); len(q) != 3 {
		t.Fatalf("the events table was read %d times, want 3", len(q))
	} else if bound, ok := eventsQueryBound(q[2]); !ok || bound != "2026-10-31 10:01:00" {
		t.Errorf("the 6-day-23-hour export read from bound %q (bounded %v), want the boundary it appends from", bound, ok)
	}
	clk.Advance(time.Hour)
	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("export at 7 days: %v", err)
	}
	if q := rowQueries(fake.queries); len(q) != 5 {
		t.Fatalf("the events table was read %d times, want 5", len(q))
	} else if bound, ok := eventsQueryBound(q[3]); ok {
		t.Errorf("the 7-day export read from bound %q, want the whole table", bound)
	}
	if got, want := eventsExportIDs(t, dbDir), []string{"e1", "e2", "e3"}; !slices.Equal(got, want) {
		t.Errorf("the export holds %v, want %v", got, want)
	}
}

// TestEventsWeightWindowStaysADay: with no record, fullExportWeightRows counts only rows newer than 24 hours before now.
func TestEventsWeightWindowStaysADay(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	dir := t.TempDir()
	writeEventsShard(t, dir, "events.jsonl",
		eventsLine("old", "2026-10-30 10:04:00"),
		eventsLine("edge", "2026-10-30 10:05:00"),
		eventsLine("newer", "2026-10-30 10:06:00"),
		eventsLine("newest", "2026-10-31 09:00:00"))
	now := time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC)
	var got []string
	for _, row := range d.fullExportWeightRows(osEventsExportOps(), "hq", dir, now) {
		got = append(got, row.id)
	}
	if want := []string{"newest", "newer"}; !slices.Equal(got, want) {
		t.Errorf("weight rows = %v, want %v (only rows newer than 24 hours before %v)", got, want, now)
	}
}

// TestFullEventsPartialErrorCarriesThePassStart: a resumed pass that stops
// partial carries the FullStartedAt of the pass it continued and its checkpoint.
func TestFullEventsPartialErrorCarriesThePassStart(t *testing.T) {
	t.Parallel()
	const id = "11111111-1111-1111-1111-111111111111"
	started := time.Date(2026, 10, 30, 10, 5, 0, 0, time.UTC)
	d, dir := eventsPageReaderDaemon(t)
	d.clock = clockwork.NewFakeClockAt(started.Add(eventsFullExportEvery))
	mustMkdirAll(t, dir)
	writeEventsShard(t, dir, "events.jsonl", eventsLine(id, "2026-10-31 10:00:00"))
	if err := writeEventsExportState(dir, eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: "2026-10-31 10:00:00", BoundaryIDs: []string{id}, Rows: 1, FullStartedAt: started}); err != nil {
		t.Fatal(err)
	}
	rows := []eventsTestRow{{id, "2026-10-31 10:00:00"}, {"b", "2026-10-31 10:00:01"}, {"c", "2026-10-31 10:00:02"}}
	_, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 1, 1, (&eventsTableFake{rows: rows, values: map[string]eventsValues{"b": {oldValue: "55"}}}).exporter(t, nil))
	var partial eventsExportPartialError
	if !errors.As(err, &partial) || !partial.FullStartedAt.Equal(started) {
		t.Fatalf("error = %v, want a partial error carrying start %v", err, started)
	}
	if state, err := readEventsExportState(dir); err != nil || state.Rows != 2 || !state.FullStartedAt.Equal(started) {
		t.Errorf("checkpoint = %+v, err = %v; want 2 rows started %v", state, err, started)
	}
}

// TestSyncJsonlGitBackupPartialFailureKeepsAlert: a database that fails every
// tick while another exports must keep the export alert raised, not clear it
// because exported > 0 — and the second failing tick must not raise it again.
// `gt escalate` records a repeat on the open escalation bead, a Dolt write and
// a subprocess per call, so a failure that stays broken would spend one every
// 15-minute tick.
func TestSyncJsonlGitBackupPartialFailureKeepsAlert(t *testing.T) {
	t.Parallel()
	faults := &partialExportFaults{failing: map[string]bool{"hq": true}}
	d, rec := partialExportDaemon(t, faults)

	d.syncJsonlGitBackup()
	d.syncJsonlGitBackup()

	open := rec.OpenEscalations(alertKeyJSONLExport)
	if len(open) != 1 {
		t.Fatalf("open %s escalations = %+v, want one", alertKeyJSONLExport, open)
	}
	if open[0].Occurrences != 1 {
		t.Errorf("escalation occurrences = %d after two ticks with the same failure, want 1", open[0].Occurrences)
	}
	listed, failed := exportAlertFailures(t, open[0].Reason)
	if !slices.Equal(listed, []string{"hq"}) {
		t.Errorf("escalation reason = %q lists %v as failing, want exactly [hq]", open[0].Reason, listed)
	}
	if want := map[string]string{"hq": "context deadline exceeded"}; !maps.Equal(failed, want) {
		t.Errorf("escalation failures = %v, want %v", failed, want)
	}
}

// TestSyncJsonlGitBackupAllExportedClearsAlert: a database that recovers clears
// the export alert — the failing tick has to raise it for this to be about the
// recovery path at all — and the same failure returning after that
// healthy tick is raised again, not matched against the alert the healthy tick
// took down.
func TestSyncJsonlGitBackupAllExportedClearsAlert(t *testing.T) {
	t.Parallel()
	faults := &partialExportFaults{failing: map[string]bool{"hq": true}}
	d, rec := partialExportDaemon(t, faults)

	d.syncJsonlGitBackup()
	if open := rec.OpenEscalations(alertKeyJSONLExport); len(open) != 1 {
		t.Fatalf("the failing tick left open escalations = %+v, want one for the healthy tick to clear", open)
	}

	delete(faults.failing, "hq")
	d.syncJsonlGitBackup()
	if open := rec.OpenEscalations(alertKeyJSONLExport); len(open) != 0 {
		t.Errorf("after an all-exported tick, open escalations = %+v, want none", open)
	}

	faults.failing["hq"] = true
	d.syncJsonlGitBackup()
	if open := rec.OpenEscalations(alertKeyJSONLExport); len(open) != 1 {
		t.Errorf("the failure returned and left open escalations = %+v, want one", open)
	}
}

// TestSyncJsonlGitBackupPartialFailureAfterAllFailedRaisesAgain: an all-failed
// cycle replaces the alert's text, so a partial failure that returns unchanged
// is raised again rather than matched against a detail that no longer describes
// what is failing.
func TestSyncJsonlGitBackupPartialFailureAfterAllFailedRaisesAgain(t *testing.T) {
	t.Parallel()
	faults := &partialExportFaults{failing: map[string]bool{"hq": true}}
	d, rec := partialExportDaemon(t, faults)

	d.syncJsonlGitBackup() // partial: hq fails, gt exports
	faults.failing["gt"] = true
	d.syncJsonlGitBackup() // all fail: the alert's text is replaced
	delete(faults.failing, "gt")
	d.syncJsonlGitBackup() // the same partial failure comes back

	open := rec.OpenEscalations(alertKeyJSONLExport)
	if len(open) != 1 {
		t.Fatalf("open %s escalations = %+v, want one", alertKeyJSONLExport, open)
	}
	listed, _ := exportAlertFailures(t, open[0].Reason)
	if !slices.Equal(listed, []string{"hq"}) {
		t.Errorf("escalation reason = %q lists %v as failing, want the partial failure that is standing now", open[0].Reason, listed)
	}
}

// exportAlertFailures reads the databases a partial-failure export alert says
// are failing, and the error it names for each: the comma-separated list
// between "the offsite copy of " and " is stale" on its summary line, and one
// "<database>: <error>" line under it. Asserting on the names the alert
// carries, in both places it carries them, is what lets "the database that
// exported is not named as failing" fail when a reason names it — a phrase
// search for "gt:" passes on any rewording that drops the colon.
func exportAlertFailures(t *testing.T, reason string) (listed []string, failed map[string]string) {
	t.Helper()
	summary, detail, ok := strings.Cut(reason, "\n")
	if !ok {
		t.Fatalf("escalation reason = %q, want a summary line and a line per failed database", reason)
	}
	_, rest, ok := strings.Cut(summary, "the offsite copy of ")
	if !ok {
		t.Fatalf("escalation reason = %q, want its summary to name the databases whose copy is stale", reason)
	}
	list, _, ok := strings.Cut(rest, " is stale")
	if !ok {
		t.Fatalf("escalation reason = %q, want its summary to close the list with \" is stale\"", reason)
	}
	listed = strings.Split(list, ", ")
	failed = map[string]string{}
	for _, line := range strings.Split(detail, "\n") {
		db, err, ok := strings.Cut(line, ": ")
		if !ok {
			t.Fatalf("failure line %q, want \"<database>: <error>\"", line)
		}
		failed[db] = err
	}
	return listed, failed
}

// tableRowsFake returns a jsonlTableExportFn that writes rows[table] lines to
// {dir}/{table}.jsonl, and fails the tables in failing without touching their
// file, as exportTableToJsonl does when dolt errors or times out.
func tableRowsFake(t *testing.T, rows map[string]int, failing map[string]bool) func(string, beadsql.Query, string, string, time.Duration) (int, error) {
	t.Helper()
	return withEventColumns(func(table string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		if failing[table] {
			return 0, errors.New("signal: killed: context deadline exceeded")
		}
		return writeTableRows(t, dir, table, fakeRowCount(rows, table)), nil
	})
}

// TestExportDatabaseToJsonlSupplementalFailureIsReported: a supplemental table
// whose export fails used to be logged and skipped, so the database exported
// "successfully" with the table's rows missing from the count. The database is
// now reported failed, and the other tables are still exported.
func TestExportDatabaseToJsonlSupplementalFailureIsReported(t *testing.T) {
	t.Parallel()
	rows := map[string]int{"issues": 30, "comments": 10, "events": 60}
	d, _ := backupTestDaemon(t)
	d.jsonlTableExportFn = tableRowsFake(t, rows, map[string]bool{"events": true})
	gitRepo := t.TempDir()

	n, err := d.exportDatabaseToJsonl("hq", gitRepo, t.TempDir(), false)
	if err == nil {
		t.Fatalf("exportDatabaseToJsonl = (%d, nil), want an error for the failed events table", n)
	}
	if !strings.Contains(err.Error(), "events") || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Errorf("error = %q, want the failed table and its cause", err)
	}
	// A failing optional table does not abort the others.
	for _, table := range []string{"issues", "comments"} {
		if _, statErr := os.Stat(filepath.Join(gitRepo, "hq", table+".jsonl")); statErr != nil {
			t.Errorf("%s was not exported after the events failure: %v", table, statErr)
		}
	}
}

// TestSupplementalError: only a lone partial events error matches errEventsExportPartial; any other failure matches nothing new.
func TestSupplementalError(t *testing.T) {
	t.Parallel()
	partial := fmt.Errorf("hq: 4 rows so far: %w: %w", errEventsExportPartial, errors.New("context deadline exceeded"))
	for _, tc := range []struct {
		name        string
		failures    []supplementalFailure
		wantMsg     string
		wantPartial bool
	}{
		{name: "events partial alone", failures: []supplementalFailure{{table: "events", err: partial}}, wantMsg: "supplemental table export failed (stale file kept): events: " + partial.Error(), wantPartial: true},
		{name: "events partial beside another table", failures: []supplementalFailure{{table: "comments", err: errors.New("context deadline exceeded")}, {table: "events", err: partial}, {table: "metadata"}}, wantMsg: "supplemental table export failed (stale file kept): comments: context deadline exceeded; events: " + partial.Error() + "; metadata: not attempted, the supplemental export budget was spent"},
		{name: "another table carrying the events sentinel", failures: []supplementalFailure{{table: "comments", err: partial}}, wantMsg: "supplemental table export failed (stale file kept): comments: " + partial.Error()},
		{name: "events ordinary error alone", failures: []supplementalFailure{{table: "events", err: errors.New("context deadline exceeded")}}, wantMsg: "supplemental table export failed (stale file kept): events: context deadline exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := supplementalExportError(tc.failures)
			if err.Error() != tc.wantMsg || errors.Is(err, errEventsExportPartial) != tc.wantPartial {
				t.Errorf("error = %q (matches errEventsExportPartial: %v), want %q (want match %v)", err.Error(), errors.Is(err, errEventsExportPartial), tc.wantMsg, tc.wantPartial)
			}
		})
	}
}

// TestExportDatabaseToJsonlSupplementalSuccess pins the happy path next to the
// failure test: every table exporting returns the summed count and no error.
func TestExportDatabaseToJsonlSupplementalSuccess(t *testing.T) {
	t.Parallel()
	rows := map[string]int{"issues": 30, "comments": 10, "events": 60}
	d, _ := backupTestDaemon(t)
	d.jsonlTableExportFn = tableRowsFake(t, rows, nil)

	n, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false)
	if err != nil {
		t.Fatalf("exportDatabaseToJsonl: %v", err)
	}
	if want := 30 + 10 + 60; n != want {
		t.Errorf("total = %d, want %d", n, want)
	}
}

// TestPartialExportCount: an events-only partial export returns the other
// tables' rows plus PriorRows, and 0 when PriorRows is 0 or another table failed.
func TestPartialExportCount(t *testing.T) {
	t.Parallel()
	const priorRows, otherRows = 7, 25
	rows := bigEventRows(eventsFullPageRows + 1)
	for i := range rows { // an events group statement takes only a UUID cursor id
		rows[i].id = fmt.Sprintf("11111111-1111-1111-1111-%012d", i)
	}
	others := map[string]int{"issues": 10, "comments": 5, "config": 3, "dependencies": 2, "labels": 4, "metadata": 1}
	for _, tc := range []struct {
		priorRows    int
		failComments bool
		wantCount    int
		wantPartial  bool
	}{
		{priorRows, false, otherRows + priorRows, true},
		{0, false, 0, true},
		{priorRows, true, 0, false},
	} {
		t.Run(fmt.Sprintf("prior %d comments fail %v", tc.priorRows, tc.failComments), func(t *testing.T) {
			t.Parallel()
			d, _ := backupTestDaemon(t)
			clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
			d.clock = clk
			d.jsonlSupplementalTimeout = 84 * time.Second
			gitRepo := t.TempDir()
			mustMkdirAll(t, filepath.Join(gitRepo, "hq"))
			mustNoErr(t, writeEventsExportState(filepath.Join(gitRepo, "hq"), eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: "2026-10-30 09:00:00", Rows: tc.priorRows, FullExportedAt: time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)}))
			table := (&eventsTableFake{rows: rows}).exporter(t, others)
			eventsCalls := 0
			d.jsonlTableExportFn = func(name string, q beadsql.Query, dir, dataDir string, budget time.Duration) (int, error) {
				if name == "comments" && tc.failComments {
					return 0, errors.New("the comments read failed")
				}
				if name == "events" {
					// A page sends two events statements (After, then Group) and the 70s
					// page budget restarts with each page. Advancing 75s on page two's
					// first statement (call 3) lets page one append and leaves page two's
					// next statement with its budget spent, so the pass stays partial.
					eventsCalls++
					if eventsCalls == 3 {
						clk.Advance(75 * time.Second)
					}
				}
				return table(name, q, dir, dataDir, budget)
			}
			n, err := d.exportDatabaseToJsonlFor("hq", gitRepo, t.TempDir(), false, d.jsonlTrackerRoutes(), nil)
			if err == nil || errors.Is(err, errEventsExportPartial) != tc.wantPartial {
				t.Fatalf("export = %d, %v; want an error matching errEventsExportPartial = %v", n, err, tc.wantPartial)
			}
			if n != tc.wantCount {
				t.Errorf("count = %d, want %d", n, tc.wantCount)
			}
		})
	}
}

// TestPartialPassIsLoggedAsProgress: a partial events pass is logged as an
// export in progress, not a failed export, while an ordinary events error is
// still logged as export failed. A pass at eventsPartialFailAfter is logged as
// failed, not as progress.
func TestPartialPassIsLoggedAsProgress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		eventsErr error
		want      []string
		reject    string
	}{
		{
			name:      "a partial events pass is progress",
			eventsErr: fmt.Errorf("hq: 4 rows so far: %w", eventsExportPartialError{FullStartedAt: eventsFailureNow}),
			want:      []string{"hq/events: export in progress", "hq: events export in progress"},
			reject:    "export failed",
		},
		{
			name:      "a partial events pass at the threshold is reported as failed",
			eventsErr: fmt.Errorf("hq: 4 rows so far: %w", eventsExportPartialError{FullStartedAt: eventsFailureNow.Add(-eventsPartialFailAfter)}),
			want:      []string{"hq: events export still in progress, reported as failed"},
			reject:    "continuing next cycle",
		},
		{
			name:      "an ordinary events error is a failed export",
			eventsErr: errors.New("the events read was killed"),
			want:      []string{"hq/events: export failed", "hq: export failed"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := partialExportDaemon(t, &partialExportFaults{})
			d.jsonlExportFn = nil
			d.clock = clockwork.NewFakeClockAt(eventsFailureNow)
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			fake := &eventsTableFake{rows: []eventsTestRow{{"e1", "2026-10-31 10:00:00"}}}
			base := fake.exporter(t, map[string]int{"issues": 10})
			d.jsonlTableExportFn = func(table string, q beadsql.Query, dir, dataDir string, budget time.Duration) (int, error) {
				if table == "events" {
					return 0, tc.eventsErr
				}
				return base(table, q, dir, dataDir, budget)
			}

			d.syncJsonlGitBackup()

			got := logs.String()
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("log = %q, want it to hold %q", got, want)
				}
			}
			if tc.reject != "" && strings.Contains(got, tc.reject) {
				t.Errorf("log = %q, want no line holding %q for a pass in progress", got, tc.reject)
			}
		})
	}
}

// TestExportDatabaseToJsonlSupplementalBudgetIsPerDatabase: the six
// supplemental tables share one bound per database, so a dolt that stops
// answering costs the cycle that bound and no more. Before the fix each table
// had its own timeout, and such a dolt held one database — and the cycle's
// doltMaintMu read lock — for half an hour. Every table still gets
// its floor, so each is attempted, but together they cannot outrun the bound.
func TestExportDatabaseToJsonlSupplementalBudgetIsPerDatabase(t *testing.T) {
	t.Parallel()
	const budget = time.Minute
	d, _ := backupTestDaemon(t)
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC))
	d.clock = clk
	d.jsonlSupplementalTimeout = budget
	var attempted []string
	var stalled time.Duration
	d.jsonlTableExportFn = withEventColumns(func(table string, _ beadsql.Query, _ string, _ string, got time.Duration) (int, error) {
		if got <= 0 {
			t.Errorf("%s exported with a spent budget (%s)", table, got)
		}
		if table == "issues" {
			return 0, nil
		}
		attempted = append(attempted, table)
		// Every table stalls for its whole budget, the way a dolt that stops
		// answering does.
		clk.Advance(got)
		stalled += got
		return 0, errors.New("signal: killed: context deadline exceeded")
	})

	n, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false)
	if err == nil {
		t.Fatalf("exportDatabaseToJsonl = (%d, nil), want an error for the tables that stalled", n)
	}
	if stalled > budget {
		t.Errorf("the tables held the export for %s, past the %s budget shared by the database", stalled, budget)
	}
	wantAttempted := slices.Clone(supplementalTables)
	wantAttempted[slices.Index(wantAttempted, "events")] = "event_last" // the events table's first statement is its last-row read
	if !slices.Equal(attempted, wantAttempted) {
		t.Errorf("export attempted %v, want every table %v", attempted, wantAttempted)
	}
}

// TestExportDatabaseToJsonlSlowTableLeavesTheRestTheirFloor: a table that is
// slow but succeeds must not spend the whole budget and leave the later tables
// unattempted — cycle after cycle, since the order never changes and the slow
// table is always the same one. Each table still to come keeps a floor.
func TestExportDatabaseToJsonlSlowTableLeavesTheRestTheirFloor(t *testing.T) {
	t.Parallel()
	const budget = time.Minute
	d, _ := backupTestDaemon(t)
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC))
	d.clock = clk
	d.jsonlSupplementalTimeout = budget
	var attempted []string
	d.jsonlTableExportFn = withEventColumns(func(table string, _ beadsql.Query, dir string, _ string, got time.Duration) (int, error) {
		if table == "issues" {
			return 1, nil
		}
		attempted = append(attempted, table)
		if got <= 0 {
			t.Errorf("%s exported with a spent budget (%s)", table, got)
		}
		if table == supplementalTables[0] {
			// Succeeds, but only after using everything it was given.
			clk.Advance(got)
		}
		return writeTableRows(t, dir, table, 1), nil
	})

	n, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false)
	if err != nil {
		t.Fatalf("exportDatabaseToJsonl: %v — the tables after a slow success were starved", err)
	}
	if want := 1 + len(supplementalTables); n != want {
		t.Errorf("total = %d, want %d", n, want)
	}
	wantAttempted := slices.Insert(slices.Clone(supplementalTables), slices.Index(supplementalTables, "events"), "event_last", eventsSizesTable)
	// The events row walk sends its After and Group statements before the count read.
	wantAttempted = slices.Insert(wantAttempted, slices.Index(wantAttempted, "events")+1, "events")
	wantAttempted = slices.Insert(wantAttempted, slices.Index(wantAttempted, "events")+2, "event_count")
	if !slices.Equal(attempted, wantAttempted) {
		t.Errorf("export attempted %v, want every table %v", attempted, wantAttempted)
	}
}

// TestExportDatabaseToJsonlIssuesFailureIsReported: the issues export is the
// function's other export call, and its failure aborts the database before any
// supplemental table is written from a snapshot the issues export did not
// complete.
func TestExportDatabaseToJsonlIssuesFailureIsReported(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	d.jsonlTableExportFn = tableRowsFake(t, map[string]int{"comments": 10}, map[string]bool{"issues": true})
	gitRepo := t.TempDir()

	n, err := d.exportDatabaseToJsonl("hq", gitRepo, t.TempDir(), false)
	if err == nil {
		t.Fatalf("exportDatabaseToJsonl = (%d, nil), want an error for the failed issues table", n)
	}
	if !strings.Contains(err.Error(), "issues") {
		t.Errorf("error = %q, want the failed table named", err)
	}
	if _, statErr := os.Stat(filepath.Join(gitRepo, "hq", "comments.jsonl")); statErr == nil {
		t.Error("comments.jsonl was written after the issues export failed")
	}
}

// samplesExportFake returns a jsonlTableExportFn that advances clk by took on
// every call and writes rows[table] lines, so a test can time each export. A
// table in failing returns the rows it counted before the read failed plus the
// error, its clock still advanced: an exporter that did positive work is what
// makes "a failed export records nothing" go red when the guard is removed.
func samplesExportFake(t *testing.T, clk *clockwork.FakeClock, rows map[string]int, took time.Duration, failing map[string]bool) jsonlTableExporter {
	t.Helper()
	return withEventColumns(func(table string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		clk.Advance(took)
		if failing[table] {
			return fakeRowCount(rows, table), errors.New("signal: killed: context deadline exceeded")
		}
		return writeTableRows(t, dir, table, fakeRowCount(rows, table)), nil
	})
}

// TestJSONLBackupRecordsSamples: a backup cycle remembers each table export it
// completed, so a later cycle can compare its own duration against that sample.
// A failed export must record nothing: the sample is the last read
// that finished, not a partial one.
func TestJSONLBackupRecordsSamples(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)

	t.Run("a first export records its sample", func(t *testing.T) {
		t.Parallel()
		const (
			rows = 40
			took = 2 * time.Second
		)
		d, _ := backupTestDaemon(t)
		clk := clockwork.NewFakeClockAt(start)
		d.clock = clk
		d.jsonlTableExportFn = samplesExportFake(t, clk, map[string]int{"issues": rows, "events": 5}, took, nil)

		if _, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false); err != nil {
			t.Fatalf("exportDatabaseToJsonl: %v", err)
		}
		gotRows, perRow, ok := d.jsonlRates.PerRow("hq", "issues")
		if !ok {
			t.Fatal("the issues export was not recorded")
		}
		if gotRows != rows {
			t.Errorf("recorded rows = %d, want %d", gotRows, rows)
		}
		if want := took / rows; perRow != want {
			t.Errorf("per-row = %s, want %s", perRow, want)
		}
	})

	t.Run("a second export replaces the sample", func(t *testing.T) {
		t.Parallel()
		d, _ := backupTestDaemon(t)
		clk := clockwork.NewFakeClockAt(start)

		d.clock = clk
		d.jsonlTableExportFn = samplesExportFake(t, clk, map[string]int{"issues": 40, "events": 5}, 2*time.Second, nil)
		if _, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false); err != nil {
			t.Fatalf("first exportDatabaseToJsonl: %v", err)
		}

		d.jsonlTableExportFn = samplesExportFake(t, clk, map[string]int{"issues": 10, "events": 5}, 3*time.Second, nil)
		if _, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false); err != nil {
			t.Fatalf("second exportDatabaseToJsonl: %v", err)
		}

		gotRows, perRow, ok := d.jsonlRates.PerRow("hq", "issues")
		if !ok {
			t.Fatal("the second issues export was not recorded")
		}
		if gotRows != 10 {
			t.Errorf("recorded rows = %d, want the second export's 10", gotRows)
		}
		if want := 3 * time.Second / 10; perRow != want {
			t.Errorf("per-row = %s, want the second export's %s", perRow, want)
		}
	})

	t.Run("a failed export records nothing", func(t *testing.T) {
		t.Parallel()
		d, _ := backupTestDaemon(t)
		clk := clockwork.NewFakeClockAt(start)
		d.clock = clk
		d.jsonlTableExportFn = samplesExportFake(t, clk,
			map[string]int{"issues": 7, "comments": 3, "events": 5}, time.Second,
			map[string]bool{"comments": true})

		if _, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false); err == nil {
			t.Fatal("exportDatabaseToJsonl = nil error, want the failed comments export reported")
		}
		if _, _, ok := d.jsonlRates.PerRow("hq", "comments"); ok {
			t.Error("the failed comments export was recorded")
		}
		if _, _, ok := d.jsonlRates.PerRow("hq", "issues"); !ok {
			t.Error("the successful issues export was not recorded")
		}
	})
}

// ratioExportFake returns a jsonlTableExportFn that advances clk by took[table]
// on every call and writes rows[table] lines. A table in failing returns its
// rows with the error after advancing, so the positive work a failed export did
// makes "a failed export adds no ratio" go red when the guard is removed. The
// events rows carry a created_at, because the export parses the newest row back
// to record the boundary the next cycle appends from.
func ratioExportFake(t *testing.T, clk *clockwork.FakeClock, rows map[string]int, took map[string]time.Duration, failing map[string]bool) jsonlTableExporter {
	t.Helper()
	return withEventColumns(func(table string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		clk.Advance(took[table])
		if failing[table] {
			return fakeRowCount(rows, table), errors.New("signal: killed: context deadline exceeded")
		}
		return writeTableRows(t, dir, table, fakeRowCount(rows, table)), nil
	})
}

// TestJSONLBackupCollectsRatios: each successful table export records the ratio
// of its duration to the table's previous sample, so the budget bead can tell
// how much slower than normal the cycle ran. A first export and a
// failed export add nothing. The events table's ratios are in
// TestJSONLBackupEventsRatios.
func TestJSONLBackupCollectsRatios(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	tables := append([]string{"issues"}, supplementalTables...)
	rows := make(map[string]int, len(tables))
	for _, table := range tables {
		rows[table] = 10
	}
	tookFor := func(d time.Duration) map[string]time.Duration {
		out := make(map[string]time.Duration, len(tables))
		for _, table := range tables {
			out[table] = d
		}
		return out
	}
	// newDaemon gives every subtest a fake clock and a budget wide enough for
	// the durations it drives: the production supplemental budget is minutes.
	newDaemon := func(t *testing.T) (*Daemon, *clockwork.FakeClock) {
		t.Helper()
		d, _ := backupTestDaemon(t)
		clk := clockwork.NewFakeClockAt(start)
		d.clock = clk
		d.jsonlSupplementalTimeout = time.Hour
		return d, clk
	}
	export := func(t *testing.T, d *Daemon, clk *clockwork.FakeClock, took map[string]time.Duration, failing map[string]bool, gitRepo, dataDir string) error {
		t.Helper()
		d.jsonlTableExportFn = ratioExportFake(t, clk, rows, took, failing)
		_, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false)
		return err
	}

	t.Run("a second export 20 times slower adds the ratio 20", func(t *testing.T) {
		t.Parallel()
		d, clk := newDaemon(t)
		if err := export(t, d, clk, tookFor(time.Second), nil, t.TempDir(), t.TempDir()); err != nil {
			t.Fatalf("first cycle: %v", err)
		}
		if len(d.jsonlRatios) != 0 {
			t.Fatalf("first cycle collected ratios %v, want none: no table had a sample yet", d.jsonlRatios)
		}
		if err := export(t, d, clk, tookFor(20*time.Second), nil, t.TempDir(), t.TempDir()); err != nil {
			t.Fatalf("second cycle: %v", err)
		}
		// Each cycle reads into a fresh directory, so the events table is a
		// full read both times and its ratio is collected like the others'.
		want := make([]float64, len(tables))
		for i := range want {
			want[i] = 20
		}
		if !slices.Equal(d.jsonlRatios, want) {
			t.Errorf("ratios = %v, want %v (one per table, all 20)", d.jsonlRatios, want)
		}
	})

	t.Run("a first export adds no ratio", func(t *testing.T) {
		t.Parallel()
		d, clk := newDaemon(t)
		if err := export(t, d, clk, tookFor(2*time.Second), nil, t.TempDir(), t.TempDir()); err != nil {
			t.Fatalf("cycle: %v", err)
		}
		if len(d.jsonlRatios) != 0 {
			t.Errorf("first cycle collected ratios %v, want none", d.jsonlRatios)
		}
	})

	t.Run("a failed supplemental export adds no ratio", func(t *testing.T) {
		t.Parallel()
		d, clk := newDaemon(t)
		if err := export(t, d, clk, tookFor(time.Second), nil, t.TempDir(), t.TempDir()); err != nil {
			t.Fatalf("first cycle: %v", err)
		}
		slow := tookFor(time.Second)
		slow["comments"] = 5 * time.Second // would add ratio 5 if it were recorded
		slow["config"] = 20 * time.Second  // its sibling that succeeds in the same cycle
		if err := export(t, d, clk, slow, map[string]bool{"comments": true}, t.TempDir(), t.TempDir()); err == nil {
			t.Fatal("second cycle = nil error, want the failed comments export reported")
		}
		if slices.Contains(d.jsonlRatios, 5) {
			t.Errorf("ratios = %v hold the failed comments export's 5", d.jsonlRatios)
		}
		if !slices.Contains(d.jsonlRatios, 20) {
			t.Errorf("ratios = %v lack the successful config export's 20", d.jsonlRatios)
		}
		gotRows, perRow, ok := d.jsonlRates.PerRow("hq", "comments")
		if !ok {
			t.Fatal("the second cycle erased the comments sample")
		}
		if want := time.Second / time.Duration(rows["comments"]); gotRows != rows["comments"] || perRow != want {
			t.Errorf("comments sample = (%d rows, %s/row), want the first cycle's (%d, %s)", gotRows, perRow, rows["comments"], want)
		}
	})
}

// TestJSONLBackupEventsRatios: the events table is read whole by a full export
// and from a boundary by an incremental one. Only the whole read is remembered
// as a sample, and only it is compared with a later one: the two durations are
// not the same quantity, so an incremental read's ratio is not a slowdown.
func TestJSONLBackupEventsRatios(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	tables := append([]string{"issues"}, supplementalTables...)
	rows := make(map[string]int, len(tables))
	for _, table := range tables {
		rows[table] = 10
	}
	tookFor := func(d time.Duration) map[string]time.Duration {
		out := make(map[string]time.Duration, len(tables))
		for _, table := range tables {
			out[table] = d
		}
		return out
	}
	newDaemon := func(t *testing.T) (*Daemon, *clockwork.FakeClock) {
		t.Helper()
		d, _ := backupTestDaemon(t)
		clk := clockwork.NewFakeClockAt(start)
		d.clock = clk
		d.jsonlSupplementalTimeout = time.Hour
		return d, clk
	}

	t.Run("a full events read records its sample, and a later one 20 times slower adds the ratio 20", func(t *testing.T) {
		t.Parallel()
		d, clk := newDaemon(t)
		d.jsonlTableExportFn = ratioExportFake(t, clk, rows, tookFor(time.Second), nil)
		if _, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false); err != nil {
			t.Fatalf("first cycle: %v", err)
		}
		gotRows, perRow, ok := d.jsonlRates.PerRow("hq", "events")
		if !ok {
			t.Fatal("the full events read was not recorded as a sample")
		}
		// The page's row walk sends two statements (After, then Group), each charged the fake's 1s.
		if want := 2 * time.Second / time.Duration(rows["events"]); gotRows != rows["events"] || perRow != want {
			t.Errorf("events sample = (%d rows, %s/row), want (%d, %s)", gotRows, perRow, rows["events"], want)
		}
		if len(d.jsonlRatios) != 0 {
			t.Fatalf("first cycle collected ratios %v, want none: no table had a sample yet", d.jsonlRatios)
		}

		// Each cycle reads into a fresh directory, so this events read is whole.
		slow := tookFor(time.Second)
		slow["events"] = 20 * time.Second
		d.jsonlTableExportFn = ratioExportFake(t, clk, rows, slow, nil)
		if _, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false); err != nil {
			t.Fatalf("second cycle: %v", err)
		}
		want := make([]float64, len(tables))
		for i, table := range tables {
			want[i] = 1
			if table == "events" {
				want[i] = 20
			}
		}
		if !slices.Equal(d.jsonlRatios, want) {
			t.Errorf("ratios = %v, want %v (the events 20 among the other tables' 1s)", d.jsonlRatios, want)
		}
	})

	t.Run("an incremental events read adds no ratio and keeps the full read's sample", func(t *testing.T) {
		t.Parallel()
		d, clk := newDaemon(t)
		gitRepo, dataDir := t.TempDir(), t.TempDir()
		var bounds []string
		cycle := func(took map[string]time.Duration) error {
			t.Helper()
			raw := ratioExportFake(t, clk, rows, took, nil)
			d.jsonlTableExportFn = func(table string, q beadsql.Query, dir, dataDir string, budget time.Duration) (int, error) {
				if table == "events" {
					bound, _ := eventsQueryBound(q.String())
					bounds = append(bounds, bound)
				}
				return raw(table, q, dir, dataDir, budget)
			}
			_, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false)
			return err
		}

		// The first cycle reads the whole events table and records its sample.
		if err := cycle(tookFor(time.Second)); err != nil {
			t.Fatalf("full-events cycle: %v", err)
		}
		// The second cycle, on the same export, reads events from its boundary,
		// 20 times slower than the full read.
		slow := tookFor(time.Second)
		slow["events"] = 20 * time.Second
		if err := cycle(slow); err != nil {
			t.Fatalf("incremental-events cycle: %v", err)
		}
		// The full pass walks the table unconsumed (two statements), then the incremental read is bounded.
		if len(bounds) != 3 || bounds[0] != "" || bounds[1] != "" || bounds[2] != "2026-10-21 12:00:00" {
			t.Fatalf("events read bounds = %v, want the whole table then its recorded boundary", bounds)
		}

		gotRows, perRow, ok := d.jsonlRates.PerRow("hq", "events")
		if !ok {
			t.Fatal("the incremental cycle erased the full read's events sample")
		}
		if want := 2 * time.Second / time.Duration(rows["events"]); gotRows != rows["events"] || perRow != want {
			t.Errorf("events sample = (%d rows, %s/row), want the full read's (%d, %s)", gotRows, perRow, rows["events"], want)
		}
		// Only the other tables' ratios, each 1, were collected in the second cycle.
		want := make([]float64, len(tables)-1)
		for i := range want {
			want[i] = 1
		}
		if !slices.Equal(d.jsonlRatios, want) {
			t.Errorf("ratios = %v, want %v: an incremental events read adds no ratio", d.jsonlRatios, want)
		}
	})
}

// TestJSONLBackupRatiosResetEachCycle: the ratio list belongs to one cycle, so
// a cycle starts with it empty and its budget never reads the last cycle's
// slowdown. The test reads the list at the first export, so the reset must have
// happened by then.
func TestJSONLBackupRatiosResetEachCycle(t *testing.T) {
	t.Parallel()
	d, f := backupTestDaemon(t)
	root := t.TempDir()
	townRoot := filepath.Join(root, "town")
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	f.Commit(t, remote, "main", seedSubjectPrefix+"hq=3", map[string]string{"README": "init\n"})
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)

	d.config = &Config{TownRoot: townRoot}
	d.notifier = notifyfake.New()
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, GitRepo: gitRepo, Databases: []string{"hq"}},
	}}
	// Three ratios the previous cycle collected.
	d.jsonlRatios = []float64{2, 5, 20}

	var atFirstExport []float64
	d.jsonlExportFn = func(db, repo, dataDir string, scrub bool) (int, error) {
		atFirstExport = slices.Clone(d.jsonlRatios)
		return 3, nil
	}

	d.syncJsonlGitBackup()

	if len(atFirstExport) != 0 {
		t.Errorf("the cycle's first export saw ratios %v, want none: the last cycle's list must be emptied at the start", atFirstExport)
	}
	if len(d.jsonlRatios) != 0 {
		t.Errorf("ratios after the cycle = %v, want none until this cycle collects one", d.jsonlRatios)
	}
}

// TestSyncJsonlGitBackupSupplementalFailureNoFalseSpike: a tick whose events
// export fails raises the export alert, and the rows it lost do not reach the
// spike guard as "possible data loss".
func TestSyncJsonlGitBackupSupplementalFailureNoFalseSpike(t *testing.T) {
	t.Parallel()
	const baseline = 100 // 30 issues + 10 comments + 60 events
	rows := map[string]int{"issues": 30, "comments": 10, "events": 60}
	failing := map[string]bool{"events": true}

	d, f := backupTestDaemon(t)
	root := t.TempDir()
	townRoot := filepath.Join(root, "town")
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	f.Commit(t, remote, "main", fmt.Sprintf("%shq=%d", seedSubjectPrefix, baseline), map[string]string{"README": "init\n"})
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)

	rec := notifyfake.New()
	d.config = &Config{TownRoot: townRoot}
	d.notifier = rec
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, GitRepo: gitRepo, Databases: []string{"hq", "gt"}},
	}}
	// gt always exports, so the cycle is a partial failure and reaches the
	// spike guard; hq loses its events table.
	d.jsonlTableExportFn = tableRowsFake(t, rows, failing)

	d.syncJsonlGitBackup()

	if open := rec.OpenEscalations(alertKeyJSONLSpike); len(open) != 0 {
		t.Errorf("a failed events export escalated as a spike: %+v", open)
	}
	open := rec.OpenEscalations(alertKeyJSONLExport)
	if len(open) != 1 {
		t.Fatalf("open %s escalations = %+v, want one", alertKeyJSONLExport, open)
	}
	if !strings.Contains(open[0].Reason, "hq") || !strings.Contains(open[0].Reason, "events") {
		t.Errorf("escalation reason = %q, want the database and the failed table", open[0].Reason)
	}
	// The undercount must not become a committed baseline either.
	for _, s := range backupSubjects(t, d, gitRepo) {
		if strings.Contains(s, ": hq=") && !strings.Contains(s, fmt.Sprintf(": hq=%d", baseline)) {
			t.Errorf("commit subject %q records a shrunken hq count", s)
		}
	}
}

// TestSyncJsonlGitBackupRaisesOnAColumnRefusal: a column read the guard refuses
// fails the database's export and raises the export alert, naming the missing
// column.
func TestSyncJsonlGitBackupRaisesOnAColumnRefusal(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	rec := notifyfake.New()
	d.config = &Config{TownRoot: townRoot}
	d.notifier = rec
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, Databases: []string{"hq"}},
	}}
	d.jsonlTableExportFn = func(table string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		if table == "event_columns" {
			return eventsColumnsExport("old_value", "id", "issue_id", "event_type", "actor", "created_at", "comment")(table, beadsql.Query{}, dir, "", 0)
		}
		return writeTableRows(t, dir, table, 10), nil
	}

	d.syncJsonlGitBackup()

	open := rec.OpenEscalations(alertKeyJSONLExport)
	if len(open) != 1 {
		t.Fatalf("open %s escalations = %+v, want one", alertKeyJSONLExport, open)
	}
	if !strings.Contains(open[0].Reason, "hq: supplemental table export failed (stale file kept): events: hq: the events table's columns are not the cut's") ||
		!strings.Contains(open[0].Reason, "missing from the table [new_value]") {
		t.Errorf("escalation reason = %q, want the refused column read naming hq and the missing column", open[0].Reason)
	}
}

// TestSyncJsonlGitBackupSupplementalFailureDoesNotCommitFreshIssues: a database
// whose events export fails has no count, so the spike guard skips it. Its
// issues.jsonl is already rewritten, so a mass drop there (3 rows against a
// baseline of 1000) must not be committed under the [FAILED: hq] subject — and
// the export the failed database does have committed stays in the tree, so the
// last verified copy survives the tick.
func TestSyncJsonlGitBackupSupplementalFailureDoesNotCommitFreshIssues(t *testing.T) {
	t.Parallel()
	const baseline = 1000

	d, f := backupTestDaemon(t)
	root := t.TempDir()
	townRoot := filepath.Join(root, "town")
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	// The seed commit is the last verified backup: hq's export at the count its
	// subject records, which the tick below must leave in the tree.
	verified := nLines(baseline)
	f.Commit(t, remote, "main", fmt.Sprintf("%shq=%d", seedSubjectPrefix, baseline),
		map[string]string{"README": "init\n", "hq/issues.jsonl": verified})
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)

	d.config = &Config{TownRoot: townRoot}
	d.notifier = notifyfake.New()
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, GitRepo: gitRepo, Databases: []string{"hq", "gt"}},
	}}
	// hq's issues export is a 3-row mass drop and its events export fails; gt
	// exports fully, so the cycle is a partial failure that reaches the commit.
	d.jsonlTableExportFn = withEventColumns(func(table string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		// A paged read hands the exporter a stage below the database's
		// directory, so the database is the first part under the repo.
		rel, err := filepath.Rel(gitRepo, dir)
		if err != nil {
			t.Errorf("export directory %s: %v", dir, err)
		}
		db, _, _ := strings.Cut(rel, string(filepath.Separator))
		if db == "hq" && table == "events" {
			return 0, errors.New("signal: killed: context deadline exceeded")
		}
		n := 30
		if db == "hq" && table == "issues" {
			n = 3
		}
		return writeTableRows(t, dir, table, n), nil
	})

	before := f.Ref(gitRepo, "refs/heads/main")
	d.syncJsonlGitBackup()
	after := f.Ref(gitRepo, "refs/heads/main")

	if after == before {
		t.Fatal("no commit was made: gt exported fully and its files should have been committed")
	}
	// hq's committed issues.jsonl is the seed's, unchanged: the exact text is
	// what fails when the fresh 3-row export is committed, and what fails when
	// the seeded copy is dropped — "no hq/ path in the tree" reads as a pass on
	// both.
	tree := f.Tree(after)
	if got := tree["hq/issues.jsonl"]; got != verified {
		t.Errorf("hq/issues.jsonl in the new commit = %d bytes, want the %d byte last verified export", len(got), len(verified))
	}
	var gt int
	for path := range tree {
		switch {
		case strings.HasPrefix(path, "gt/"):
			gt++
		case strings.HasPrefix(path, "hq/") && path != "hq/issues.jsonl":
			t.Errorf("the new HEAD commit carries %s from the failed database", path)
		}
	}
	if gt == 0 {
		t.Error("the new HEAD commit carries no gt/ file, want the fully exported database committed")
	}
	if subjects := backupSubjects(t, d, gitRepo); len(subjects) == 0 || !strings.Contains(subjects[0], "[FAILED: hq]") {
		t.Errorf("subjects = %v, want the newest to keep the [FAILED: hq] marker", subjects)
	}
}

// TestSyncJsonlGitBackupIssuesFailureIsReported: the cycle is the export's
// other caller, and a database whose issues export fails reaches it as a failed
// database — nothing of that database is committed, and the export alert names
// it.
func TestSyncJsonlGitBackupIssuesFailureIsReported(t *testing.T) {
	t.Parallel()

	d, f := backupTestDaemon(t)
	root := t.TempDir()
	townRoot := filepath.Join(root, "town")
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	f.Commit(t, remote, "main", seedSubjectPrefix+"hq=100", map[string]string{"README": "init\n"})
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)

	rec := notifyfake.New()
	d.config = &Config{TownRoot: townRoot}
	d.notifier = rec
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, GitRepo: gitRepo, Databases: []string{"hq", "gt"}},
	}}
	// hq's issues export fails; gt exports fully, so the cycle still commits.
	d.jsonlTableExportFn = withEventColumns(func(table string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		if filepath.Base(dir) == "hq" && table == "issues" {
			return 0, errors.New("signal: killed: context deadline exceeded")
		}
		return writeTableRows(t, dir, table, 30), nil
	})

	before := f.Ref(gitRepo, "refs/heads/main")
	d.syncJsonlGitBackup()
	after := f.Ref(gitRepo, "refs/heads/main")

	if after == before {
		t.Fatal("no commit was made: gt exported fully and its files should have been committed")
	}
	for path := range f.Tree(after) {
		if strings.HasPrefix(path, "hq/") {
			t.Errorf("the new HEAD commit carries %s from the failed database", path)
		}
	}
	open := rec.OpenEscalations(alertKeyJSONLExport)
	if len(open) != 1 {
		t.Fatalf("open %s escalations = %+v, want one", alertKeyJSONLExport, open)
	}
	if !strings.Contains(open[0].Reason, "hq") || !strings.Contains(open[0].Reason, "issues") {
		t.Errorf("escalation reason = %q, want the database and the failed table", open[0].Reason)
	}
}

func TestParseCommitVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		subject string
		want    int
	}{
		{"backup 2026-01-02 09:00 m2: hq=1271 beads=42", 2},
		{"backup 2026-01-02 09:00 m12: hq=1271", 12},
		{"backup 2026-01-02 09:00 m3: hq=1271 [FAILED: m2]", 3},
		// No token: history from before versioning reads as version 1.
		{"backup 2026-01-02 09:00: hq=1271 beads=42", 1},
		{"backup 2026-01-02 09:00: hq=1271 [FAILED: m2:]", 1},
		// A database called m2 is a count pair, not a version token.
		{"backup 2026-01-02 09:00: m2=5", 1},
		{"backup 2026-01-02 09:00 m0: hq=1", 1},
		{"init", 1},
		{"", 1},
	}
	for _, tt := range tests {
		if got := parseCommitVersion(tt.subject); got != tt.want {
			t.Errorf("parseCommitVersion(%q) = %d, want %d", tt.subject, got, tt.want)
		}
		// The token never disturbs the count pairs.
		if tt.subject == "backup 2026-01-02 09:00 m2: hq=1271 beads=42" {
			got := parseCommitCounts(tt.subject)
			if len(got) != 2 || got["hq"] != 1271 || got["beads"] != 42 {
				t.Errorf("parseCommitCounts(%q) = %v", tt.subject, got)
			}
		}
	}
}

// metricChangeDaemon wires a daemon over a fake remote whose only history is
// one backup commit with the given subject. hq exports as many lines as
// *exportLines holds. logs collects the daemon's log.
func metricChangeDaemon(t *testing.T, seedSubject string, exportLines *int, logs *strings.Builder) (*Daemon, *notifyfake.Recorder, string) {
	t.Helper()
	d, f := backupTestDaemon(t)
	d.logger = log.New(logs, "", 0)
	root := t.TempDir()
	townRoot := filepath.Join(root, "town")
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	f.Commit(t, remote, "main", seedSubject, map[string]string{"README": "init\n"})
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)

	rec := notifyfake.New()
	d.config = &Config{TownRoot: townRoot}
	d.notifier = rec
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, GitRepo: gitRepo, Databases: []string{"hq"}},
	}}
	d.jsonlExportFn = func(db, repo, dataDir string, scrub bool) (int, error) {
		dbDir := filepath.Join(repo, db)
		if err := os.MkdirAll(dbDir, 0755); err != nil {
			return 0, err
		}
		writeNLines(t, filepath.Join(dbDir, "issues.jsonl"), *exportLines)
		return *exportLines, nil
	}
	return d, rec, gitRepo
}

// TestSyncJsonlGitBackupMetricChangeRebaselinesOnce: history counted under
// version 1 (no token) holds nothing comparable to a run counting under the
// current version. The run commits its counts under the new token with one log
// line and no escalation, and the tick after finds same-version history, so it
// neither logs again nor skips the spike check.
func TestSyncJsonlGitBackupMetricChangeRebaselinesOnce(t *testing.T) {
	t.Parallel()
	lines := 5000 // 4900% over the 100 the old metric recorded
	var logs strings.Builder
	d, rec, gitRepo := metricChangeDaemon(t, "backup 2026-01-01 00:00: hq=100", &lines, &logs)

	d.syncJsonlGitBackup()

	if got := rec.Escalations(); len(got) != 0 {
		t.Fatalf("a metric change escalated: %+v", got)
	}
	subjects := backupSubjects(t, d, gitRepo)
	if len(subjects) != 2 {
		t.Fatalf("subjects = %q, want the seed plus one rebaseline commit", subjects)
	}
	if want := fmt.Sprintf(" m%d: hq=5000", countMetricVersion); !strings.Contains(subjects[0], want) {
		t.Errorf("rebaseline commit subject = %q, want it to contain %q", subjects[0], want)
	}
	logLine := fmt.Sprintf("count metric changed from m1 to m%d", countMetricVersion)
	if n := strings.Count(logs.String(), logLine); n != 1 {
		t.Errorf("rebaseline logged %d time(s), want once; log:\n%s", n, logs.String())
	}

	// The next tick compares the current version against itself: an ordinary
	// change commits and does not halt.
	lines = 5010
	d.syncJsonlGitBackup()
	if got := rec.Escalations(); len(got) != 0 {
		t.Fatalf("the tick after the rebaseline escalated: %+v", got)
	}
	if subjects := backupSubjects(t, d, gitRepo); len(subjects) != 3 {
		t.Fatalf("subjects = %q, want the tick after the rebaseline to commit", subjects)
	}

	// A genuine spike within the version halts again: the rebaseline is a
	// one-off, not a disabled check.
	lines = 50
	d.syncJsonlGitBackup()
	if n := strings.Count(logs.String(), logLine); n != 1 {
		t.Errorf("second tick logged the rebaseline again (%d lines)", n)
	}
	if open := rec.OpenEscalations(alertKeyJSONLSpike); len(open) != 1 {
		t.Errorf("second tick open spike escalations = %+v, want one for the 5000 to 50 drop", open)
	}
}

// TestSyncJsonlGitBackupSpikeWithinVersionStillHalts: history under the
// current version is compared as before, so a jump past the threshold halts the
// backup with no commit.
func TestSyncJsonlGitBackupSpikeWithinVersionStillHalts(t *testing.T) {
	t.Parallel()
	lines := 5000
	var logs strings.Builder
	d, rec, gitRepo := metricChangeDaemon(t, seedSubjectPrefix+"hq=100", &lines, &logs)
	// A jump from 100 sits under the default floor and would not be judged.
	// This test is about the ratio rule within a version, so it
	// judges every jump.
	zero := 0
	d.patrolConfig.Patrols.JsonlGitBackup.SpikeFloor = &zero

	d.syncJsonlGitBackup()

	open := rec.OpenEscalations(alertKeyJSONLSpike)
	if len(open) != 1 {
		t.Fatalf("open spike escalations = %+v, want one", open)
	}
	// A halted tick commits nothing, so the next tick derives the level the
	// report names and halts again — every tick, until a newer count-bearing
	// commit exists. The escalation is where the operator reads how to land one.
	for _, want := range []string{gitRepo, "commit --allow-empty", fmt.Sprintf(" m%d: ", countMetricVersion)} {
		if !strings.Contains(open[0].Reason, want) {
			t.Errorf("the halt escalation must name the way to accept the export, missing %q:\n%s", want, open[0].Reason)
		}
	}
	if subjects := backupSubjects(t, d, gitRepo); len(subjects) != 1 {
		t.Errorf("a halted tick committed: %q", subjects)
	}
	if strings.Contains(logs.String(), "count metric changed") {
		t.Errorf("a same-version spike was read as a metric change; log:\n%s", logs.String())
	}

	// The halt log line itself names what clears it, for an operator reading
	// the daemon log rather than the escalation bead.
	for _, want := range []string{"commit --allow-empty", "spike_threshold", "spike_floor", "spike_growth_cap"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the halt log line must name the clearing action, missing %q:\n%s", want, logs.String())
		}
	}
}

// TestSyncJsonlGitBackupOneSpikeDoesNotStopTheOtherDatabases is gt-5tpas2: nine
// databases export, one jumps past the threshold, and the other eight still
// commit and push. The spiking database's committed copy stays the last
// verified level, its count stays out of the subject so the halt cannot be
// passed silently, and the log and escalation name it.
func TestSyncJsonlGitBackupOneSpikeDoesNotStopTheOtherDatabases(t *testing.T) {
	t.Parallel()
	const (
		others   = 8
		baseline = 600
		grown    = 610
		spikedTo = 1300
	)
	spikingDB := "toolbox"
	databases := []string{spikingDB} // first, so neither push nor report depends on order
	for i := 0; i < others; i++ {
		databases = append(databases, "rig"+itoa(i))
	}

	d, f := backupTestDaemon(t)
	root := t.TempDir()
	townRoot := filepath.Join(root, "town")
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "origin.git")
	f.InitBare(t, remote)
	// The seed commit carries every database's baseline count and its file, so
	// the spiking database has a last verified copy in the repo to keep.
	parts := make([]string, 0, len(databases))
	files := map[string]string{"README": "init\n"}
	for _, db := range databases {
		parts = append(parts, fmt.Sprintf("%s=%d", db, baseline))
		files[db+"/issues.jsonl"] = nLines(baseline)
	}
	f.Commit(t, remote, "main", seedSubjectPrefix+strings.Join(parts, " "), files)
	gitRepo := filepath.Join(root, "repo")
	f.Clone(t, remote, gitRepo)

	var logs strings.Builder
	rec := notifyfake.New()
	d.logger = log.New(&logs, "", 0)
	d.config = &Config{TownRoot: townRoot}
	d.notifier = rec
	feed := &feedCapture{}
	d.dogFeedFn = feed.record
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, GitRepo: gitRepo, Databases: databases},
	}}
	d.jsonlExportFn = func(db, repo, dataDir string, scrub bool) (int, error) {
		dir := filepath.Join(repo, db)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return 0, err
		}
		n := grown
		if db == spikingDB {
			n = spikedTo
		}
		writeNLines(t, filepath.Join(dir, "issues.jsonl"), n)
		return n, nil
	}

	before := f.Ref(remote, "refs/heads/main")
	d.syncJsonlGitBackup()
	after := f.Ref(remote, "refs/heads/main")

	if after == before {
		t.Fatal("one spiking database stopped every other database's push")
	}
	if head := f.Ref(gitRepo, "refs/heads/main"); head != after {
		t.Errorf("origin main = %s, want the pushed commit %s", after, head)
	}

	subject := backupSubjects(t, d, gitRepo)[0]
	if !strings.Contains(subject, "[SPIKE: "+spikingDB+"]") {
		t.Errorf("commit subject = %q, want the withheld database named", subject)
	}
	if strings.Contains(subject, fmt.Sprintf("%s=%d", spikingDB, spikedTo)) {
		t.Errorf("commit subject = %q records the spiking count, which would advance its baseline", subject)
	}
	// The withheld database stays in the subject at its last verified level:
	// a database absent from the window reads as a first export, so dropping
	// it would let the halt clear itself once the window rolled past it.
	if want := fmt.Sprintf("%s=%d", spikingDB, baseline); !strings.Contains(subject, want) {
		t.Errorf("commit subject = %q, want the withheld database at its last verified level %q", subject, want)
	}
	for _, db := range databases[1:] {
		if want := fmt.Sprintf("%s=%d", db, grown); !strings.Contains(subject, want) {
			t.Errorf("commit subject = %q, want the other database's count %q", subject, want)
		}
	}

	tree := f.Tree(after)
	if got, want := tree[spikingDB+"/issues.jsonl"], nLines(baseline); got != want {
		t.Errorf("%s/issues.jsonl in the pushed commit holds %d bytes, want the last verified %d", spikingDB, len(got), len(want))
	}
	for _, db := range databases[1:] {
		if got, want := tree[db+"/issues.jsonl"], nLines(grown); got != want {
			t.Errorf("%s/issues.jsonl in the pushed commit is not this tick's export", db)
		}
	}

	open := rec.OpenEscalations(alertKeyJSONLSpike)
	if len(open) != 1 {
		t.Fatalf("open spike escalations = %+v, want one", open)
	}
	for _, want := range []string{spikingDB, "commit --allow-empty"} {
		if !strings.Contains(open[0].Reason, want) {
			t.Errorf("the spike escalation must name the database and how to accept it, missing %q:\n%s", want, open[0].Reason)
		}
	}
	if !strings.Contains(logs.String(), spikingDB) {
		t.Errorf("the halt log line does not name %s:\n%s", spikingDB, logs.String())
	}

	// The cycle is not clean: the spiking database is reported failed in the
	// receipt, and the others are not named as failed.
	if len(feed.payloads) != 1 {
		t.Fatalf("dog feed payloads = %v, want one failed cycle receipt", feed.payloads)
	}
	if got := feed.payloads[0]["outcome"]; got != string(dogCycleFailed) {
		t.Errorf("cycle outcome = %v, want %s", got, dogCycleFailed)
	}
	if reason := fmt.Sprint(feed.payloads[0]["reason"]); reason != "push: spike detected: "+spikingDB {
		t.Errorf("cycle reason = %q, want only the spiking database named as failed", reason)
	}
}

// TestRecomputeSpikeBaseline_LegacySubjectsAreVersionOne: a subject without the
// token reads as version 1, so history from before versioning parses unchanged
// and the baseline reports the version it came from.
func TestRecomputeSpikeBaseline_LegacySubjectsAreVersionOne(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "hq"), 0755)
	writeNLines(t, filepath.Join(gitRepo, "hq", "issues.jsonl"), 100)
	commitAll(t, d, gitRepo, "backup 2026-01-01 00:00: hq=100")

	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sb.Counts) != 0 || sb.Rebaselined["hq"] != 1 {
		t.Fatalf("baseline = counts %v, rebaselined %v; want no window and hq rebaselined from m1", sb.Counts, sb.Rebaselined)
	}
	if got := parseCommitCounts("backup 2026-01-01 00:00: hq=100"); got["hq"] != 100 {
		t.Errorf("legacy subject counts = %v, want hq=100", got)
	}

	// A same-version commit above the legacy one becomes the whole window.
	writeNLines(t, filepath.Join(gitRepo, "hq", "issues.jsonl"), 7000)
	commitAll(t, d, gitRepo, seedSubjectPrefix+"hq=7000")
	sb, err = d.recomputeSpikeBaseline(gitRepo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entries := sb.Counts["hq"]; len(entries) != 1 || entries[0].N != 7000 {
		t.Errorf("window = %+v, want only the same-version 7000", entries)
	}
	if len(sb.Rebaselined) != 0 {
		t.Errorf("rebaselined = %v, want none once hq has same-version history", sb.Rebaselined)
	}
}

// TestVerifyExportCounts_RebaselinesOnlyTheChangedDatabase: gt was last counted
// under version 1 while hq has same-version history. gt's count has nothing
// comparable and is rebaselined, with a log line naming it; hq keeps its spike
// check, so a jump in hq still halts.
func TestVerifyExportCounts_RebaselinesOnlyTheChangedDatabase(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	var logs strings.Builder
	d.logger = log.New(&logs, "", 0)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	os.MkdirAll(filepath.Join(gitRepo, "hq"), 0755)
	writeNLines(t, filepath.Join(gitRepo, "hq", "issues.jsonl"), 100)
	commitAll(t, d, gitRepo, "backup 2026-01-01 00:00: hq=100 gt=50")
	writeNLines(t, filepath.Join(gitRepo, "hq", "issues.jsonl"), 110)
	commitAll(t, d, gitRepo, seedSubjectPrefix+"hq=110 [FAILED: gt]")

	spikes, err := d.verifyExportCounts(gitRepo, []string{"hq", "gt"}, map[string]int{"hq": 5000, "gt": 9000}, 0.20, noFloor, noGrowthCap)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 1 || spikes[0].DB != "hq" {
		t.Errorf("spikes = %+v, want only hq's jump to be checked and flagged", spikes)
	}
	want := fmt.Sprintf("gt: count metric changed from m1 to m%d", countMetricVersion)
	if !strings.Contains(logs.String(), want) {
		t.Errorf("log lacks %q:\n%s", want, logs.String())
	}
	if strings.Contains(logs.String(), "hq: count metric changed") {
		t.Errorf("hq has same-version history and was rebaselined:\n%s", logs.String())
	}
}

// TestRecomputeSpikeBaseline_VersionedCacheIsTrusted: a cache written under the
// current version seeds the window as before, with nothing rebaselined, so the
// cache path rebaselines only a version mismatch.
func TestRecomputeSpikeBaseline_VersionedCacheIsTrusted(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	cache := &spikeBaseline{
		Window:   defaultSpikeBaselineWindow,
		Computed: time.Now().Format(time.RFC3339),
		Counts: map[string][]spikeCommit{
			"hq": {{Db: "hq", N: 100, Age: 0, Source: spikeSourceCommit, Version: countMetricVersion}},
		},
	}
	if err := saveSpikeBaselineHistory(gitRepo, cache); err != nil {
		t.Fatalf("save cache: %v", err)
	}

	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n, ok := spikeBaselineCount(sb, "hq"); !ok || n != 100 {
		t.Errorf("baseline hq = %d, %v; want the cached 100", n, ok)
	}
	if len(sb.Rebaselined) != 0 {
		t.Errorf("rebaselined = %v, want none for a current-version cache", sb.Rebaselined)
	}
}

// TestRecomputeSpikeBaseline_MixedVersionCacheRebaselinesStaleDatabaseOnly: hq's
// cached level is current and gt's predates versioning. The cache keeps hq and
// rebaselines gt alone, instead of trusting gt's level or discarding hq's.
func TestRecomputeSpikeBaseline_MixedVersionCacheRebaselinesStaleDatabaseOnly(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	cache := &spikeBaseline{
		Window:   defaultSpikeBaselineWindow,
		Computed: time.Now().Format(time.RFC3339),
		Counts: map[string][]spikeCommit{
			"hq": {{Db: "hq", N: 100, Age: 0, Source: spikeSourceCommit, Version: countMetricVersion}},
			"gt": {{Db: "gt", N: 50, Age: 0, Source: spikeSourceCommit}},
		},
	}
	if err := saveSpikeBaselineHistory(gitRepo, cache); err != nil {
		t.Fatalf("save cache: %v", err)
	}

	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n, ok := spikeBaselineCount(sb, "hq"); !ok || n != 100 {
		t.Errorf("baseline hq = %d, %v; want the cached 100", n, ok)
	}
	if _, ok := spikeBaselineCount(sb, "gt"); ok {
		t.Errorf("baseline kept gt's version-1 level: %+v", sb.Counts["gt"])
	}
	if sb.Rebaselined["gt"] != legacyCountMetricVersion || len(sb.Rebaselined) != 1 {
		t.Errorf("rebaselined = %v, want only gt from m%d", sb.Rebaselined, legacyCountMetricVersion)
	}
}

// TestRecomputeSpikeBaseline_UnversionedCacheIsVersionOne: a cache written
// before versioning omits the field and reads as version 1, so it rebaselines
// instead of seeding a window the new count cannot be compared against.
func TestRecomputeSpikeBaseline_UnversionedCacheIsVersionOne(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	gitRepo := t.TempDir()
	initGitRepo(t, d, gitRepo)
	cache := &spikeBaseline{
		Window:   defaultSpikeBaselineWindow,
		Computed: time.Now().Format(time.RFC3339),
		Counts:   map[string][]spikeCommit{"hq": {{Db: "hq", N: 100, Age: 0}}},
	}
	if err := saveSpikeBaselineHistory(gitRepo, cache); err != nil {
		t.Fatalf("save cache: %v", err)
	}
	sb, err := d.recomputeSpikeBaseline(gitRepo)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := spikeBaselineCount(sb, "hq"); ok || sb.Rebaselined["hq"] != legacyCountMetricVersion {
		t.Fatalf("baseline = counts %v, rebaselined %v; want hq rebaselined from m%d", sb.Counts, sb.Rebaselined, legacyCountMetricVersion)
	}
}

// TestJSONLBackupIssuesBudgetNoSample: the issues export is handed the 60 s floor
// when the table has no remembered sample, so a town's first cycle runs as it did
// before the budget followed the table's size.
func TestJSONLBackupIssuesBudgetNoSample(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC))
	d.jsonlSupplementalTimeout = time.Hour
	var issues time.Duration
	d.jsonlTableExportFn = withEventColumns(func(table string, _ beadsql.Query, dir string, _ string, got time.Duration) (int, error) {
		if table == "issues" {
			issues = got
		}
		return writeTableRows(t, dir, table, 0), nil
	})

	if _, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false); err != nil {
		t.Fatalf("exportDatabaseToJsonl: %v", err)
	}

	if issues != jsonlExportTimeout {
		t.Errorf("the issues export was handed %s with no sample, want %s", issues, jsonlExportTimeout)
	}
}

// TestJSONLBackupIssuesBudgetSeededSample: the issues export's budget follows
// the table's remembered size and this cycle's slowdown — 10,886 rows at 150µs
// under a median slowdown of 140 is 457.212 s.
func TestJSONLBackupIssuesBudgetSeededSample(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC))
	d.jsonlSupplementalTimeout = time.Hour
	const rows = 10886
	const perRow = 150 * time.Microsecond
	d.jsonlRates.Record("hq", "issues", rows, perRow*rows)
	d.jsonlRatios = append(d.jsonlRatios, 88, 140, 143)
	var issues time.Duration
	d.jsonlTableExportFn = withEventColumns(func(table string, _ beadsql.Query, dir string, _ string, got time.Duration) (int, error) {
		if table == "issues" {
			issues = got
		}
		return writeTableRows(t, dir, table, 0), nil
	})

	if _, err := d.exportDatabaseToJsonl("hq", t.TempDir(), t.TempDir(), false); err != nil {
		t.Fatalf("exportDatabaseToJsonl: %v", err)
	}

	// rows * perRow * median slowdown (140) * jsonlBudgetMargin.
	want := 457*time.Second + 212*time.Millisecond
	if diff := issues - want; diff < -time.Second || diff > time.Second {
		t.Errorf("the issues export was handed %s with a seeded sample, want about %s", issues, want)
	}
}

// The export runs under the daemon's own context: a SIGTERM ends the table in
// flight instead of letting the full export run on into the drain, and the
// failure it reports still names the table.
func TestJSONLExportStopsWithTheDaemon(t *testing.T) {
	t.Parallel()

	daemonCtx, stopDaemon := context.WithCancel(context.Background())
	defer stopDaemon()

	// The seam stands for the table's dolt run, and the daemon is told to stop
	// while it is in flight. It reports the context it was handed — read there,
	// not after the call, since exportTableToJsonl cancels its own context when
	// it returns, so a context read after it is done either way.
	var seamCalls int
	var seamCtxErr error
	d := jsonlExportTestDaemon(t, `{}`, func(ctx context.Context, _ *exec.Cmd, _ string, _ time.Duration) ([]byte, error) {
		stopDaemon()
		seamCalls++
		seamCtxErr = ctx.Err()
		if seamCtxErr != nil {
			return nil, seamCtxErr
		}
		return []byte(`{"rows":[]}`), nil
	})
	d.ctx = daemonCtx

	_, err := d.exportDatabaseToJsonl("testdb", t.TempDir(), t.TempDir(), false)

	if !errors.Is(seamCtxErr, context.Canceled) {
		t.Fatalf("the context handed to the run seam ended with %v after the daemon was told to stop, want its cancellation (seam calls: %d)",
			seamCtxErr, seamCalls)
	}
	if err == nil {
		t.Fatal("the export completed after the daemon was told to stop: the table in flight was not killed with it")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("export error = %v, want the daemon's cancellation reported", err)
	}
	if !strings.Contains(err.Error(), "issues") {
		t.Errorf("error %q does not name the table in flight", err)
	}
}

// packPushRig holds one cycle daemon's push, pack and object-count results.
type packPushRig struct {
	pushErr, packErr error
	pushes           int
	packs            []packCall
	objectCounts     string
	countErr         error
}

type packCall struct {
	args    []string
	timeout time.Duration
}

// packPushGit wraps the gitfake handle a cycle opens: pushes, packs and counts
// come from rig, and RemoteURL names an origin the fake's repo lacks.
type packPushGit struct {
	daemonGit
	rig *packPushRig
}

func (g packPushGit) RemoteURL(string) (string, error) {
	return "https://offsite.invalid/backup.git", nil
}

func (g packPushGit) CountObjects() (string, error) { return g.rig.objectCounts, g.rig.countErr }

func (g packPushGit) PushWithTimeout(string, string, bool, time.Duration) error {
	g.rig.pushes++
	return g.rig.pushErr
}

func (g packPushGit) RepackWithTimeout(args []string, timeout time.Duration) error {
	g.rig.packs = append(g.rig.packs, packCall{args: slices.Clone(args), timeout: timeout})
	return g.rig.packErr
}

// TestJSONLGitBackupPacksAfterEveryCycleAndAlertsUntilItSucceeds: each cycle that
// reaches the commit packs the backup repository once with the bounded repack
// and a positive timeout, whatever its push did; the pack leaves the push result
// as it was; a failed or timed-out pack raises jsonl_git_backup:pack with its
// error, and the next cycle's successful pack clears it.
func TestJSONLGitBackupPacksAfterEveryCycleAndAlertsUntilItSucceeds(t *testing.T) {
	t.Parallel()
	pushFails := errors.New("remote rejected the push")
	for _, tt := range []struct {
		name             string
		pushErr, packErr error
	}{
		{name: "push and pack succeed"},
		{name: "push fails, pack succeeds", pushErr: pushFails},
		{name: "push succeeds, pack fails", packErr: errors.New("repack exited with status 128")},
		{name: "push fails, pack times out", pushErr: pushFails, packErr: errors.New("git gc: timed out after 10m0s")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := &remoteServerFake{showOut: []byte(`{"rows":[{"Database":"hq"}]}`)}
			d, rec, _ := newRemoteBackupDaemon(t, t.TempDir(), remoteDoltHost, server)
			rig := &packPushRig{pushErr: tt.pushErr, packErr: tt.packErr}
			open := d.openGitFn
			d.openGitFn = func(dir string) daemonGit { return packPushGit{daemonGit: open(dir), rig: rig} }

			d.syncJsonlGitBackup()

			if len(rig.packs) != 1 || !slices.Equal(rig.packs[0].args, jsonlRepackArgs) || rig.packs[0].timeout != jsonlRepackTimeout {
				t.Fatalf("packs = %+v, want one pack of %q with timeout %v", rig.packs, jsonlRepackArgs, jsonlRepackTimeout)
			}
			wantFailures := 0
			if tt.pushErr != nil {
				wantFailures = 1
			}
			if d.jsonlPushFailures != wantFailures {
				t.Errorf("push failures = %d, want %d: the pack changed the push result", d.jsonlPushFailures, wantFailures)
			}
			alerts := rec.OpenEscalations(alertKeyJSONLPack)
			if tt.packErr == nil && len(alerts) != 0 {
				t.Errorf("pack alert raised by a successful pack: %+v", alerts)
			}
			if tt.packErr != nil {
				if len(alerts) != 1 || !strings.Contains(alerts[0].Reason, tt.packErr.Error()) {
					t.Fatalf("pack alerts = %+v, want one carrying %q", alerts, tt.packErr)
				}
			}

			rig.packErr = nil
			d.syncJsonlGitBackup()

			if alerts := rec.OpenEscalations(alertKeyJSONLPack); len(alerts) != 0 {
				t.Errorf("pack alert still open after a successful pack: %+v", alerts)
			}
			if len(rig.packs) != 2 {
				t.Errorf("packs over two cycles = %d, want one per cycle", len(rig.packs))
			}
		})
	}
}

// TestJSONLGitBackupAlertsWhileTheRepoStaysLoosePastItsBound: the reading left
// by the pack judges the repo whether the pack failed or not. A failed or
// unparsable read raises loose-unread and leaves the loose alert as it was.
func TestJSONLGitBackupAlertsWhileTheRepoStaysLoosePastItsBound(t *testing.T) {
	t.Parallel()
	d, rec, logs := newRemoteBackupDaemon(t, t.TempDir(), remoteDoltHost, &remoteServerFake{showOut: []byte(`{"rows":[{"Database":"hq"}]}`)})
	rig := &packPushRig{}
	open := d.openGitFn
	d.openGitFn = func(dir string) daemonGit { return packPushGit{daemonGit: open(dir), rig: rig} }
	for i, step := range []struct {
		out       string
		err       error
		packErr   error
		open      bool
		unread    bool
		unreadMsg string
	}{
		{out: countObjects("2000", "0"), open: true},
		{out: countObjects("many", "0"), open: true, unread: true, unreadMsg: "is not a number"},
		{out: countObjects("1999", "0"), packErr: errors.New("repack exited with status 128"), open: false},
		{err: errors.New("git count-objects: exit status 128"), open: false, unread: true, unreadMsg: "exit status 128"},
	} {
		rig.objectCounts, rig.countErr, rig.packErr = step.out, step.err, step.packErr
		d.syncJsonlGitBackup()
		alerts := rec.OpenEscalations(alertKeyJSONLLoose)
		if got := len(alerts) > 0; got != step.open {
			t.Fatalf("cycle %d: loose alert open = %v, want %v (alerts %+v)", i+1, got, step.open, alerts)
		}
		if i == 0 && !strings.Contains(alerts[0].Reason, "2000 loose objects (threshold 2000)") {
			t.Errorf("loose alert reason %q does not carry the plan's reason", alerts[0].Reason)
		}
		unread := rec.OpenEscalations(alertKeyJSONLLooseUnread)
		if got := len(unread) > 0; got != step.unread {
			t.Fatalf("cycle %d: loose-unread alert open = %v, want %v (alerts %+v)", i+1, got, step.unread, unread)
		}
		if step.unread && !strings.Contains(unread[0].Reason, step.unreadMsg) {
			t.Errorf("cycle %d: loose-unread reason %q does not carry the read error %q", i+1, unread[0].Reason, step.unreadMsg)
		}
	}
	if !slices.ContainsFunc(rec.Clears(), func(c notifyfake.Call) bool {
		return slices.Contains(c.Fingerprints, alertKeyJSONLLoose) && strings.Contains(c.Reason, "under its bound")
	}) {
		t.Errorf("the reading under the bound did not clear the loose alert with a reason saying it is under its bound")
	}
	if !strings.Contains(logs.String(), "leaving the loose alert as it was") {
		t.Errorf("an unreadable count was not logged as leaving the alert unchanged; log:\n%s", logs.String())
	}
}

// TestPatrolGuard2JsonlGitBackupSurvivesAPanic: a panic in the export ends the cycle, not the daemon.
func TestPatrolGuard2JsonlGitBackupSurvivesAPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		town := t.TempDir()
		if err := os.MkdirAll(filepath.Join(town, ".dolt-data"), 0o755); err != nil {
			t.Fatal(err)
		}
		d := &Daemon{config: &Config{TownRoot: town}, logger: discardLogger, notifier: notifyfake.New(), dogFeedFn: noFeed,
			patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, Databases: []string{"hq"}}}}}
		useGitfake(t, d)
		reached := make(chan struct{})
		d.jsonlExportFn = func(string, string, string, bool) (int, error) {
			defer close(reached)
			panic("export boom")
		}
		d.triggerJsonlGitBackup()
		synctest.Wait()
		select {
		case <-reached:
		default:
			t.Fatal("the cycle never reached the export seam")
		}
		if recs := d.heartbeatPanics.since(time.Time{}); d.jsonlGitBackupRunning.Load() || len(recs) != 1 || recs[0].step != "patrol:jsonl_git_backup" {
			t.Errorf("running = %v, panics = %+v, want the flag clear and one patrol:jsonl_git_backup record", d.jsonlGitBackupRunning.Load(), recs)
		}
	})
}

// TestTickWhileOffT1JsonlGitBackup: a tick while jsonl_git_backup is off exports nothing; the same tick with the patrol on exports.
func TestTickWhileOffT1JsonlGitBackup(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			d, _ := backupTestDaemon(t)
			d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{JsonlGitBackup: &JsonlGitBackupConfig{Enabled: on, Databases: []string{"hq"}}}}
			if err := os.MkdirAll(filepath.Join(d.config.TownRoot, ".dolt-data"), 0o755); err != nil {
				t.Fatal(err)
			}
			exports := 0
			d.jsonlExportFn = func(string, string, string, bool) (int, error) {
				exports++
				return 0, errors.New("export skipped by the test")
			}
			d.triggerJsonlGitBackup()
			synctest.Wait()
			if got := exports > 0; got != on {
				t.Errorf("jsonl_git_backup on=%v exported = %v, want %v (%d export(s))", on, got, on, exports)
			}
		})
	}
}

// TestSupplementalTablesAreCatalogued: each table of supplementalTables reads through BackupTable, and the catalog admits that statement. A table added to the list without a catalog exemplar fails here.
func TestSupplementalTablesAreCatalogued(t *testing.T) {
	t.Parallel()
	// An empty list runs no subtest, so the loop below would pass with nothing checked.
	if len(supplementalTables) == 0 {
		t.Fatal("backup lists no supplemental table: the guard would pass with nothing to check")
	}
	for _, table := range supplementalTables {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			stmt, err := beadsql.BackupTable("somedb", table).Inline()
			if err != nil {
				t.Fatalf("BackupTable(somedb, %s).Inline: %v", table, err)
			}
			if err := beadsql.InCatalog(stmt); err != nil {
				t.Errorf("InCatalog(%q) = %v; want nil", stmt, err)
			}
		})
	}
}

// TestBackupTableOutsideTheListIsRefused: BackupTable over a table the backup does not list builds a statement the catalog refuses with ErrNotInCatalog.
func TestBackupTableOutsideTheListIsRefused(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"issues", "users"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			stmt, err := beadsql.BackupTable("somedb", table).Inline()
			if err != nil {
				t.Fatalf("BackupTable(somedb, %s).Inline: %v", table, err)
			}
			if err := beadsql.InCatalog(stmt); !errors.Is(err, beadsql.ErrNotInCatalog) {
				t.Errorf("InCatalog(%q) = %v; want ErrNotInCatalog", stmt, err)
			}
		})
	}
}
