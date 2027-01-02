package git

import (
	"fmt"
	"strings"
	"testing"
)

// grepCallKey is the scripted key for the git grep call that counts paths.
func grepCallKey(paths ...string) string {
	return strings.Join(append([]string{"--literal-pathspecs", "grep", "--no-index", "-c", "-z", "", "--"}, paths...), " ")
}

// grepRecords is git grep -c -z output counting one line in each path.
func grepRecords(paths []string) string {
	var b strings.Builder
	for _, p := range paths {
		b.WriteString(p + "\x001\n")
	}
	return b.String()
}

// TestCommittedLinesSinceFailsWithoutCount: a diff that fails returns its error
// and no count, and the untracked files are never listed.
func TestCommittedLinesSinceFailsWithoutCount(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main HEAD": fail(128, "fatal: bad revision 'main'"),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).CommittedLinesSince("main")
	if err == nil || !strings.Contains(err.Error(), "git diff --numstat -z -M --merge-base --end-of-options main HEAD") {
		t.Fatalf("CommittedLinesSince = %d, %v; want an error naming the diff", got, err)
	}
	if got != 0 {
		t.Errorf("CommittedLinesSince = %d with an error; want 0", got)
	}
}

// TestAddedLinesBetween counts head's added lines over the merge base of base and head without lock files, and returns an error and no count when git fails.
func TestAddedLinesBetween(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{"diff --numstat -z -M --merge-base --end-of-options main feature": ok("4\t0\tx.go\x007\t0\tgo.sum\x00-\t-\tlogo.png\x00")})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesBetween("main", "feature")
	if err != nil || got != 4 {
		t.Fatalf("AddedLinesBetween = %d, %v; want 4, nil", got, err)
	}
	f := newScripted(map[string]reply{"diff --numstat -z -M --merge-base --end-of-options main feature": fail(128, "fatal: bad revision")})
	if got, err = NewGitWithExec(t.TempDir(), f.run).AddedLinesBetween("main", "feature"); err == nil || got != 0 || !strings.Contains(err.Error(), "git diff --numstat -z -M --merge-base --end-of-options main feature") {
		t.Errorf("AddedLinesBetween = %d, %v; want 0 and an error naming the diff", got, err)
	}
}

// TestRunawayBeadAddedLinesSinceCountsTrackedAndUntracked: the added column of
// the tracked numstat adds to the line counts of the untracked files, and a
// binary file's "-" adds nothing.
func TestRunawayBeadAddedLinesSinceCountsTrackedAndUntracked(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main": ok("3\t0\tinternal/git/a.go\x001\t2\tinternal/git/b.go\x00-\t-\tlogo.png\x00"),
		"ls-files --others --exclude-standard -z":                 ok("notes/empty.txt\x00notes/new.go\x00"),
		grepCallKey("notes/empty.txt", "notes/new.go"):            ok("notes/new.go\x002\n"),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
	if err != nil {
		t.Fatalf("AddedLinesSince: %v", err)
	}
	// 3 + 1 tracked, 0 for the binary, 2 untracked.
	if got != 6 {
		t.Errorf("AddedLinesSince = %d, want 6", got)
	}
	s.noUnscripted(t)
	want := []string{
		"diff --numstat -z -M --merge-base --end-of-options main",
		"ls-files --others --exclude-standard -z",
		grepCallKey("notes/empty.txt", "notes/new.go"),
	}
	if diff := strings.Join(s.sent(), "\n"); diff != strings.Join(want, "\n") {
		t.Errorf("git calls:\n%s\nwant:\n%s", diff, strings.Join(want, "\n"))
	}
}

// TestNumstatSizeSkipsLockFilesWhileCountingFiles: lock files add no lines,
// nested or not, but still count as files; a look-alike name counts its lines.
func TestNumstatSizeSkipsLockFilesWhileCountingFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		numstat              string
		wantAdded, wantFiles int
	}{
		{"nested package-lock and go.sum beside a go file", "10\t0\tweb/package-lock.json\n20\t0\tgo.sum\n3\t0\tweb/app.go\n", 3, 3},
		{"look-alike name counts", "4\t0\tnotpackage-lock.json\n", 4, 1},
		{"every lock file name, nested included", "1\t0\tpackage-lock.json\n1\t0\tnpm-shrinkwrap.json\n1\t0\tyarn.lock\n" +
			"1\t0\tpnpm-lock.yaml\n1\t0\tweb/go.sum\n1\t0\tCargo.lock\n1\t0\tuv.lock\n1\t0\tweb/poetry.lock\n", 0, 8},
		{"quoted path under non-ASCII subfolder", "6\t0\t\"caf\\303\\251/package-lock.json\"\n", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			added, files, err := NumstatSize(tc.numstat)
			if err != nil || added != tc.wantAdded || files != tc.wantFiles {
				t.Errorf("NumstatSize(%q) = %d added, %d files, %v; want %d, %d, nil",
					tc.numstat, added, files, err, tc.wantAdded, tc.wantFiles)
			}
		})
	}
}

// TestNumstatSizeRejectsUnquotablePath: a quoted path field that does not
// unquote is an error and no size, never a count taken from a partial parse.
func TestNumstatSizeRejectsUnquotablePath(t *testing.T) {
	t.Parallel()
	added, files, err := NumstatSize("3\t0\t\"caf\\303\n")
	if err == nil {
		t.Fatalf("NumstatSize = %d added, %d files, nil; want an error", added, files)
	}
	if added != 0 || files != 0 {
		t.Errorf("NumstatSize = %d added, %d files with an error; want 0, 0", added, files)
	}
}

// TestRunawayBeadAddedLinesSinceSkipsUntrackedLockFiles: an untracked lock
// file adds no lines and is never passed to git grep; a non-lock file beside
// it still counts.
func TestRunawayBeadAddedLinesSinceSkipsUntrackedLockFiles(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main": ok("2\t0\tmain.go\x00"),
		"ls-files --others --exclude-standard -z":                 ok("web/package-lock.json\x00go.sum\x00notes/new.go\x00"),
		grepCallKey("notes/new.go"):                               ok("notes/new.go\x005\n"),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
	if err != nil || got != 7 {
		t.Fatalf("AddedLinesSince = %d, %v; want 7, nil", got, err)
	}
	s.noUnscripted(t)
}

// TestRunawayBeadAddedLinesSinceSkipsUntrackedThrowawayFiles: an untracked
// throwaway path adds no lines and is never passed to git grep; an untracked
// file that is not throwaway beside it still counts.
func TestRunawayBeadAddedLinesSinceSkipsUntrackedThrowawayFiles(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main": ok(""),
		"ls-files --others --exclude-standard -z":                 ok("scratch/analyze.py\x00x.tmp\x00notes/new.go\x00"),
		grepCallKey("notes/new.go"):                               ok("notes/new.go\x005\n"),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
	if err != nil || got != 5 {
		t.Fatalf("AddedLinesSince = %d, %v; want 5, nil", got, err)
	}
	s.noUnscripted(t)
}

// TestRunawayBeadAddedLinesSinceCountsTrackedThrowawayPath: a tracked change
// under scratch/ in the numstat output still counts.
func TestRunawayBeadAddedLinesSinceCountsTrackedThrowawayPath(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main": ok("3\t0\tscratch/analyze.py\x00"),
		"ls-files --others --exclude-standard -z":                 ok(""),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
	if err != nil || got != 3 {
		t.Fatalf("AddedLinesSince = %d, %v; want 3, nil", got, err)
	}
	s.noUnscripted(t)
}

// TestRunawayBeadAddedLinesSinceFailsWithoutCount: a git command that fails
// returns an error naming the command and no count, for each of the three
// commands the method runs.
func TestRunawayBeadAddedLinesSinceFailsWithoutCount(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		answers map[string]reply
		wantCmd string
	}{
		{
			name:    "diff fails",
			answers: map[string]reply{"diff --numstat -z -M --merge-base --end-of-options main": fail(128, "fatal: bad revision 'main'")},
			wantCmd: "git diff --numstat -z -M --merge-base --end-of-options main",
		},
		{
			name: "ls-files fails",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok("2\t0\tx.go\x00"),
				"ls-files --others --exclude-standard -z":                 fail(128, "fatal: not a git repository"),
			},
			wantCmd: "git ls-files --others --exclude-standard",
		},
		{
			name: "grep fails",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok("2\t0\tx.go\x00"),
				"ls-files --others --exclude-standard -z":                 ok("y.txt\x00"),
				grepCallKey("y.txt"):                                      fail(2, "fatal: cannot use --no-index outside a repository"),
			},
			wantCmd: "git grep --no-index -c",
		},
		{
			// Exit 1 alone is git grep's "no match", but a command that failed
			// behind a wrapper can leave the same status, so a message on
			// either stream makes it a failure, never a zero count.
			name: "grep exits 1 with a message on stderr",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok("2\t0\tx.go\x00"),
				"ls-files --others --exclude-standard -z":                 ok("y.txt\x00"),
				grepCallKey("y.txt"):                                      fail(1, "error: sandbox exec failed"),
			},
			wantCmd: "git grep --no-index -c",
		},
		{
			name: "grep exits 1 with output on stdout",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok("2\t0\tx.go\x00"),
				"ls-files --others --exclude-standard -z":                 ok("y.txt\x00"),
				grepCallKey("y.txt"):                                      {stdout: "y.txt\x001\n", code: 1},
			},
			wantCmd: "git grep --no-index -c",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newScripted(tc.answers)
			got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
			if err == nil {
				t.Fatalf("AddedLinesSince = %d, nil; want an error", got)
			}
			if got != 0 {
				t.Errorf("AddedLinesSince = %d with an error; want 0, never a partial count", got)
			}
			if !strings.Contains(err.Error(), tc.wantCmd) {
				t.Errorf("error %q does not name %q", err, tc.wantCmd)
			}
			s.noUnscripted(t)
		})
	}
}

// TestAddedLinesSinceNumstatZRenames: both counters read git's -z numstat
// records with -M: a pure rename adds 0, a rename counts its added lines for
// any name, a rename into a lock file or a binary rename adds nothing, and a
// malformed record is an error and no count.
func TestAddedLinesSinceNumstatZRenames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		numstat string
		want    int
		wantErr bool
	}{
		{"pure rename of a 300-line file", "0\t0\t\x00old.txt\x00new.txt\x00", 0, false},
		{"names with a space", "4\t290\t\x00old name.txt\x00new name.txt\x00", 4, false},
		{"names with a double quote", "4\t290\t\x00old\"name.txt\x00new\"name.txt\x00", 4, false},
		{"names with a non-ASCII letter", "4\t290\t\x00café.txt\x00thé.txt\x00", 4, false},
		{"rename into a lock file", "5\t2\t\x00web/old.go\x00web/package-lock.json\x00", 0, false},
		{"binary rename", "-\t-\t\x00old.png\x00new.png\x00", 0, false},
		{"rename record cut short before its old path", "4\t290\t\x00old name.txt", 0, true},
		{"rename record cut short before its new path", "4\t290\t\x00old name.txt\x00", 0, true},
		{"deleted count is not a number", "3\tmany\tx.go\x00", 0, true},
		{"rename with an empty old path", "4\t290\t\x00\x00new.txt\x00", 0, true},
		{"rename with an empty new path", "4\t290\t\x00old.txt\x00\x00", 0, true},
		{"added count is negative", "-3\t0\tx.go\x00", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main":      ok(tc.numstat),
				"diff --numstat -z -M --merge-base --end-of-options main HEAD": ok(tc.numstat),
				"ls-files --others --exclude-standard -z":                      ok(""),
			})
			g := NewGitWithExec(t.TempDir(), s.run)
			added, err := g.AddedLinesSince("main")
			committed, cerr := g.CommittedLinesSince("main")
			if tc.wantErr {
				if err == nil || cerr == nil {
					t.Fatalf("AddedLinesSince = %d, %v; CommittedLinesSince = %d, %v; want an error from each", added, err, committed, cerr)
				}
				if added != 0 || committed != 0 {
					t.Errorf("AddedLinesSince = %d, CommittedLinesSince = %d with an error; want 0, 0", added, committed)
				}
			} else if err != nil || cerr != nil || added != tc.want || committed != tc.want {
				t.Errorf("AddedLinesSince = %d, %v; CommittedLinesSince = %d, %v; want %d, %d", added, err, committed, cerr, tc.want, tc.want)
			}
			s.noUnscripted(t)
			if !s.hasSent("diff --numstat -z -M --merge-base --end-of-options main") || !s.hasSent("diff --numstat -z -M --merge-base --end-of-options main HEAD") {
				t.Errorf("git calls = %q, want both numstat diffs with -z -M", s.sent())
			}
		})
	}
}

// TestRunawayBeadAddedLinesSinceCleanCloneIsZero: a clone that adds nothing
// counts 0 and never runs git grep, which with no path would search the whole
// worktree.
func TestRunawayBeadAddedLinesSinceCleanCloneIsZero(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main": ok(""),
		"ls-files --others --exclude-standard -z":                 ok(""),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
	if err != nil || got != 0 {
		t.Fatalf("AddedLinesSince = %d, %v; want 0, nil", got, err)
	}
	s.noUnscripted(t)
	for _, call := range s.sent() {
		if strings.HasPrefix(call, "--literal-pathspecs grep ") {
			t.Errorf("ran %q with no untracked file to count", call)
		}
	}
}

// TestRunawayBeadAddedLinesSinceBaseIsNotAnOption: a base that begins with "-"
// reaches git behind --end-of-options, so git refuses it instead of running it
// as an option.
func TestRunawayBeadAddedLinesSinceBaseIsNotAnOption(t *testing.T) {
	t.Parallel()
	const base = "--output=evil"
	call := "diff --numstat -z -M --merge-base --end-of-options " + base
	s := newScripted(map[string]reply{
		call: fail(128, "fatal: option '"+base+"' must come before non-option arguments"),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince(base)
	if err == nil {
		t.Fatalf("AddedLinesSince(%q) = %d, nil; want an error", base, got)
	}
	if got != 0 {
		t.Errorf("AddedLinesSince(%q) = %d with an error; want 0", base, got)
	}
	if !strings.Contains(err.Error(), call) {
		t.Errorf("error %q does not name %q", err, call)
	}
	s.noUnscripted(t)
	if !s.hasSent(call) {
		t.Errorf("git was sent %q; want %q", s.sent(), call)
	}
}

// TestRunawayBeadAddedLinesSinceUntrackedPathsAreLiteral: an untracked file
// whose name holds a glob character reaches git grep as itself, behind
// --literal-pathspecs, so it is not read as a pathspec matching other files.
func TestRunawayBeadAddedLinesSinceUntrackedPathsAreLiteral(t *testing.T) {
	t.Parallel()
	const path = "star*.txt"
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main": ok(""),
		"ls-files --others --exclude-standard -z":                 ok(path + "\x00"),
		grepCallKey(path): ok(path + "\x002\n"),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
	if err != nil {
		t.Fatalf("AddedLinesSince: %v", err)
	}
	if got != 2 {
		t.Errorf("AddedLinesSince = %d, want 2", got)
	}
	s.noUnscripted(t)
	if !s.hasSent(grepCallKey(path)) {
		t.Errorf("git grep was not sent %q; an untracked path must be literal", grepCallKey(path))
	}
}

// TestRunawayBeadAddedLinesSincePathWithNewlineCounts: an untracked file whose
// name holds a newline still yields its count, because the name is cut at the
// NUL and not at the newline inside it.
func TestRunawayBeadAddedLinesSincePathWithNewlineCounts(t *testing.T) {
	t.Parallel()
	name := "we\nird.txt"
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main": ok(""),
		"ls-files --others --exclude-standard -z":                 ok(name + "\x00"),
		grepCallKey(name): ok(name + "\x002\n"),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
	if err != nil || got != 2 {
		t.Fatalf("AddedLinesSince = %d, %v; want 2, nil", got, err)
	}
	s.noUnscripted(t)
}

// TestRunawayBeadAddedLinesSinceBatchesUntrackedPaths: more untracked paths
// than one argv may carry are counted in batches, and every batch's count adds
// to the total.
func TestRunawayBeadAddedLinesSinceBatchesUntrackedPaths(t *testing.T) {
	t.Parallel()
	names := make([]string, 0, grepBatchPaths+1)
	for i := 0; i <= grepBatchPaths; i++ {
		names = append(names, fmt.Sprintf("u/%d.txt", i))
	}
	first, second := names[:grepBatchPaths], names[grepBatchPaths:]
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main": ok(""),
		"ls-files --others --exclude-standard -z":                 ok(strings.Join(names, "\x00") + "\x00"),
		grepCallKey(first...):                                     ok(grepRecords(first)),
		grepCallKey(second...):                                    ok(grepRecords(second)),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
	if err != nil {
		t.Fatalf("AddedLinesSince: %v", err)
	}
	if got != len(names) {
		t.Errorf("AddedLinesSince = %d, want %d", got, len(names))
	}
	s.noUnscripted(t)
	grepCalls := 0
	for _, call := range s.sent() {
		if strings.HasPrefix(call, "--literal-pathspecs grep ") {
			grepCalls++
		}
	}
	if grepCalls != 2 {
		t.Errorf("%d git grep calls for %d paths, want 2", grepCalls, len(names))
	}
}

// TestRunawayBeadAddedLinesSinceSplitsBatchAtByteBound: names whose total
// length passes the byte bound are split over calls, not left on one argv.
func TestRunawayBeadAddedLinesSinceSplitsBatchAtByteBound(t *testing.T) {
	t.Parallel()
	long := 20 << 10
	a := strings.Repeat("a", long) + ".txt"
	b := strings.Repeat("b", long) + ".txt"
	if len(a)+len(b)+2 <= grepBatchBytes {
		t.Fatalf("test names total %d bytes, not over the %d-byte bound", len(a)+len(b)+2, grepBatchBytes)
	}
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main": ok(""),
		"ls-files --others --exclude-standard -z":                 ok(a + "\x00" + b + "\x00"),
		grepCallKey(a): ok(grepRecords([]string{a})),
		grepCallKey(b): ok(grepRecords([]string{b})),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
	if err != nil {
		t.Fatalf("AddedLinesSince: %v", err)
	}
	if got != 2 {
		t.Errorf("AddedLinesSince = %d, want 2", got)
	}
	s.noUnscripted(t)
}

// TestRunawayBeadAddedLinesSinceEmptyUntrackedFileCountsZero: git grep exits 1
// when no line matched, which for untracked files means they are empty, so the
// count is 0 and not an error.
func TestRunawayBeadAddedLinesSinceEmptyUntrackedFileCountsZero(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{
		"diff --numstat -z -M --merge-base --end-of-options main": ok("4\t1\tx.go\x00"),
		"ls-files --others --exclude-standard -z":                 ok("empty.txt\x00"),
		grepCallKey("empty.txt"):                                  fail(1, ""),
	})
	got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
	if err != nil {
		t.Fatalf("AddedLinesSince: %v", err)
	}
	if got != 4 {
		t.Errorf("AddedLinesSince = %d, want 4", got)
	}
	s.noUnscripted(t)
}

// TestRunawayBeadAddedLinesSinceRejectsBadOutput: output the method cannot read
// is an error, not a count built from the lines it happened to parse.
func TestRunawayBeadAddedLinesSinceRejectsBadOutput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		answers map[string]reply
	}{
		{
			name: "numstat record lacks its fields",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok("3\t0\tx.go\x00not numstat\x00"),
			},
		},
		{
			name: "numstat added field is not a number",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok("many\t0\tx.go\x00"),
			},
		},
		{
			name: "numstat record has no NUL terminator",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok("3\t0\tx.go"),
			},
		},
		{
			name: "numstat record lacks its path",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok("3\t0\tx.go\x004\t0\x00"),
			},
		},
		{
			name: "grep line has no count",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok(""),
				"ls-files --others --exclude-standard -z":                 ok("x.txt\x00"),
				grepCallKey("x.txt"):                                      ok("x.txt\n"),
			},
		},
		{
			name: "grep count is not a number",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok(""),
				"ls-files --others --exclude-standard -z":                 ok("x.txt\x00"),
				grepCallKey("x.txt"):                                      ok("x.txt\x00lots\n"),
			},
		},
		{
			name: "grep line has an empty path",
			answers: map[string]reply{
				"diff --numstat -z -M --merge-base --end-of-options main": ok(""),
				"ls-files --others --exclude-standard -z":                 ok("x.txt\x00"),
				grepCallKey("x.txt"):                                      ok("\x005\n"),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newScripted(tc.answers)
			got, err := NewGitWithExec(t.TempDir(), s.run).AddedLinesSince("main")
			if err == nil {
				t.Fatalf("AddedLinesSince = %d, nil; want an error", got)
			}
			if got != 0 {
				t.Errorf("AddedLinesSince = %d with an error; want 0", got)
			}
			s.noUnscripted(t)
		})
	}
}
