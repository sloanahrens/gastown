//go:build !integration

package git

import (
	"errors"
	"strings"
	"testing"
)

// moveLine is what lets the relocation reading see code that crossed a package
// boundary: the move rewrites the qualifiers around the code it carries, so the
// comparison has to be made without them. What it must not rewrite
// is a string literal — a path, a format string, a shell command — where a dot
// is content rather than a name.
func TestMoveLineStripsQualifiersOutsideLiterals(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		line string
		want string
	}{
		{
			// Whitespace goes first, inside the literal as everywhere else
			// (squashLine), and the dots the literal holds survive it.
			name: "a receiver renamed by the move",
			line: "\treturn result, fmt.Errorf(\"%s %s is the operator's work\", params.BeadID)",
			want: "returnresult,Errorf(\"%s%sistheoperator'swork\",BeadID)",
		},
		{
			name: "a package prefix",
			line: "\tsummary: sling.MatchLimit,",
			want: "summary:MatchLimit,",
		},
		{
			name: "a chain of three collapses to its last name",
			line: "\tspi.originalHold = &beadHold{Status: s.OriginalHold.Status}",
			want: "originalHold=&beadHold{Status:Status}",
		},
		{
			name: "a string literal keeps its dots",
			line: "\turl := \"github.com/steveyegge/gastown\"",
			want: "url:=\"github.com/steveyegge/gastown\"",
		},
		{
			name: "a backquoted string keeps its dots",
			line: "\tcmd := `git log -1 foo.bar`",
			want: "cmd:=`gitlog-1foo.bar`",
		},
		{
			name: "an escape does not end the literal",
			line: "\tmsg := \"a \\\" b.c\"",
			want: "msg:=\"a\\\"b.c\"",
		},
		{
			name: "a rune literal is left alone",
			line: "\tsep := '.'",
			want: "sep:='.'",
		},
		{
			name: "a float is not a chain",
			line: "\ttimeout := 1.5 * time.Second",
			want: "timeout:=1.5*Second",
		},
		{
			name: "an identifier that is not qualified",
			line: "\twhitespace := strings.Fields(line)",
			want: "whitespace:=Fields(line)",
		},
		{
			name: "nothing but whitespace",
			line: "\t \t",
			want: "",
		},
		{
			// The keyword stays a word of its own until whitespace goes, so it
			// is not read as the front of the chain.
			name: "defer keeps its keyword",
			line: "\tdefer mu.Unlock()",
			want: "deferUnlock()",
		},
		{
			name: "go keeps its keyword",
			line: "\tgo s.run()",
			want: "gorun()",
		},
		{
			name: "if keeps its keyword",
			line: "\tif opts.Force {",
			want: "ifForce{",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := moveLine(tt.line); got != tt.want {
				t.Errorf("moveLine(%q) = %q, want %q", tt.line, got, tt.want)
			}
		})
	}
}

// A statement with a keyword in front is not the statement without it: the
// fix that turns mu.Unlock() into defer mu.Unlock() is the one a stale branch
// reverts, and the revert must not read as a copy of the removed line.
func TestMoveLineKeepsKeywordedStatementsApart(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ kept, bare string }{
		{"defer mu.Unlock()", "mu.Unlock()"},
		{"go s.run()", "s.run()"},
		{"return s.run()", "s.run()"},
		{"if opts.Force {", "for x.Force {"},
	} {
		if moveLine(tt.kept) == moveLine(tt.bare) {
			t.Errorf("moveLine reads %q and %q as one line: %q", tt.kept, tt.bare, moveLine(tt.kept))
		}
	}
	// What the reduction is for still holds: the receiver is free to change.
	if moveLine("defer mu.Unlock()") != moveLine("\tdefer s.state.mu.Unlock()") {
		t.Error("moveLine no longer collapses the qualifier behind a keyword")
	}
}

func TestSubstantialLine(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		line string
		want bool
	}{
		{"}", false},
		{"\t})", false},
		{"\treturn err", false},
		{"\tif err != nil {", false},
		{"\tmu.Unlock()", false},
		{"\tdefer mu.Unlock()", false},
		{"\tfmt.Println(\"a b c d\")", false},
		{"\tx := 0x1F // a trailing comment names nothing", false},
		{"\tSummary: reason,", true},
		{"\tverdict := verdictFor(reason)", true},
		{"\tfor _, line := range lines {", true},
	} {
		if got := substantialLine(tt.line); got != tt.want {
			t.Errorf("substantialLine(%q) = %v, want %v", tt.line, got, tt.want)
		}
	}
}

// The two floors that separate a line rewritten in place from a line dropped
// beside its replacement: half the longer line's fields in common, and two of
// them named.
func TestIsRewrite(t *testing.T) {
	t.Parallel()
	const row = "| `make presubmit` | `make lint`, then `go build ./...` | never | the cheap first look (gt-ssyxd) |"
	for _, tt := range []struct {
		name, was, now string
		want           bool
	}{
		{"a row reworded inside its cell", row,
			"| `make presubmit` | `make lint`, then `go build ./...` | never | the cheap first look, before the push (gt-ssyxd) |", true},
		{"a line renamed in place", "\tif err := opts.PreloadIssues(labels, statuses); err != nil {",
			"\tif err := opts.PreloadBeads(labels, statuses); err != nil {", true},
		{"a line sharing only its keyword", "\treturn nil", "\treturn err", false},
		{"a row a table's scaffolding alone makes similar", row,
			"| `make bench` | `go test -bench=. ./...` | weekly | nightly bench numbers (gt-bench) |", false},
		{"a fragment of a long line", row, "\tif err := opts.PreloadIssues(labels); err != nil {", false},
	} {
		if got := isRewrite(tt.was, tt.now); got != tt.want {
			t.Errorf("isRewrite: %s = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// The gt-0wy03 shape: main added one t.Parallel() to a test file, and a
// fast-forward branch deleted a different test's t.Parallel() from that file.
// The two lines are one text, so the deletion reads as the addition inverted;
// the copy the file still holds is what says nothing merged was taken back, and
// the branch must not be refused.
func TestDetectRevertedMergesAcceptsOneDeletedParallelLine(t *testing.T) {
	t.Parallel()
	const path = "internal/cmd/done_test_verify_test.go"
	const withoutParallel = `package cmd

func TestFirst(t *testing.T) {
	checkGot(t, want, got)
}

func TestSecond(t *testing.T) {
	t.Parallel()
	checkGot(t, want, got)
}
`
	const addedToFirst = `package cmd

func TestFirst(t *testing.T) {
	t.Parallel()
	checkGot(t, want, got)
}

func TestSecond(t *testing.T) {
	t.Parallel()
	checkGot(t, want, got)
}
`
	const droppedFromSecond = `package cmd

func TestFirst(t *testing.T) {
	t.Parallel()
	checkGot(t, want, got)
}

func TestSecond(t *testing.T) {
	checkGot(t, want, got)
}
`
	g := fakeRevertTree{
		blobs: map[string]string{
			"withoutParallel":   withoutParallel,
			"addedToFirst":      addedToFirst,
			"droppedFromSecond": droppedFromSecond,
		},
		trees: map[string]map[string]string{
			"base": {path: "addedToFirst"},
			"main": {path: "addedToFirst"},
			"tree": {path: "droppedFromSecond"},
		},
		changes: []CommitFileChange{{Commit: "add t.Parallel to the sequential tests", Path: path, OldBlob: "withoutParallel", NewBlob: "addedToFirst"}},
	}
	report, err := DetectRevertedMerges(g, "main", "tree")
	if err != nil {
		t.Fatalf("DetectRevertedMerges: %v", err)
	}
	if len(report.Reverted) != 0 {
		t.Errorf("a branch that deletes one t.Parallel() line beside the file's other copy: reverted %+v; want none", report.Reverted)
	}
	if len(report.Relocated) != 1 {
		t.Errorf("the deleted line is unaccounted for: relocated %+v; want the commit, not silence", report.Relocated)
	}
}

// A target commit that only removed lines used to be inverted by any branch
// adding one of those lines anywhere in the file: with nothing added,
// containment on the removal side was vacuously true. A small removal is now a
// revert only when the branch adds back exactly the removed lines; a block of
// at least minMovedCodeLines substantial lines keeps the containment reading.
func TestDetectRevertedMergesReadsARemovalOnlyCommit(t *testing.T) {
	t.Parallel()
	const path = "internal/backend/backend_test.go"
	const before = "package backend\n\nfunc TestFirst(t *testing.T) {\n\tt.Parallel()\n\tcheckGot(t, want, got)\n}\n"
	const after = "package backend\n\nfunc TestFirst(t *testing.T) {\n\tcheckGot(t, want, got)\n}\n"
	const newTest = "package backend\n\nfunc TestNew(t *testing.T) {\n\tt.Parallel()\n\tcheckGot(t, want, got)\n}\n"
	const withBlock = "package backend\n\nfunc run(path string) {\n\tstate.mu.Lock()\n\tcfg := loadConfig(path)\n\tstate.ready = markReady(cfg)\n\tstate.names = collectNames(cfg)\n\tstate.mu.Unlock()\n}\n"
	const withoutBlock = "package backend\n\nfunc run(path string) {\n\tstate.mu.Lock()\n\tstate.mu.Unlock()\n}\n"
	const blockAndMore = withBlock + "\nfunc extra() {\n\tauditSeats(\"backend\")\n}\n"
	for _, tt := range []struct {
		name, oldBlob, newBlob, treeBlob string
		blobs                            map[string]string
		want                             bool
	}{
		{"a new test using a removed line", "before", "after", "newTest",
			map[string]string{"before": before, "after": after, "newTest": newTest}, false},
		{"adding back exactly the removed line", "before", "after", "restored",
			map[string]string{"before": before, "after": after, "restored": before}, true},
		{"restoring a large block beside other lines", "withBlock", "withoutBlock", "blockAndMore",
			map[string]string{"withBlock": withBlock, "withoutBlock": withoutBlock, "blockAndMore": blockAndMore}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := fakeRevertTree{
				blobs: tt.blobs,
				trees: map[string]map[string]string{
					"base": {path: tt.newBlob},
					"main": {path: tt.newBlob},
					"tree": {path: tt.treeBlob},
				},
				changes: []CommitFileChange{{Commit: "remove lines", Path: path, OldBlob: tt.oldBlob, NewBlob: tt.newBlob}},
			}
			report, err := DetectRevertedMerges(g, "main", "tree")
			if err != nil {
				t.Fatalf("DetectRevertedMerges: %v", err)
			}
			reverted := len(report.Reverted) == 1 && report.Reverted[0].Commit == "remove lines"
			if reverted != tt.want || (!tt.want && len(report.Reverted) != 0) {
				t.Errorf("Reverted = %+v; want the commit reverted=%t", report.Reverted, tt.want)
			}
			if len(report.Relocated) != 0 {
				t.Errorf("Relocated = %+v; want none", report.Relocated)
			}
		})
	}
}

// recordingRevertReader records the merge base it was asked for and fails it.
type recordingRevertReader struct {
	fakeRevertTree
	a, b string
}

func (f *recordingRevertReader) MergeBase(a, b string) (string, error) {
	f.a, f.b = a, b
	return "", errors.New("no merge base")
}

// DetectRevertedMergesFrom measures from the given commit; DetectRevertedMerges from HEAD.
func TestDetectRevertedMergesFrom(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		detect   func(RevertReader) (RevertReport, error)
		wantHead string
	}{
		{"a given commit", func(g RevertReader) (RevertReport, error) {
			return DetectRevertedMergesFrom(g, "main", "abc123", "tree")
		}, "abc123"},
		{"HEAD", func(g RevertReader) (RevertReport, error) { return DetectRevertedMerges(g, "main", "tree") }, "HEAD"},
	} {
		fake := &recordingRevertReader{}
		_, err := tt.detect(fake)
		if err == nil {
			t.Fatalf("%s: merge base failed but the detector reported no error", tt.name)
		}
		if fake.a != "main" || fake.b != tt.wantHead {
			t.Errorf("%s: merge base asked for %q and %q, want %q and %q", tt.name, fake.a, fake.b, "main", tt.wantHead)
		}
		if !strings.Contains(err.Error(), tt.wantHead) {
			t.Errorf("%s: merge base error %q does not name %q", tt.name, err, tt.wantHead)
		}
	}
}

// TestDetectRevertedMergesNoteIsOneLine: the bounded-scan note carries the count
// error's text as one line of printable text: a text with nothing printable in
// it says so rather than ending on a dangling separator, and characters the log
// cannot show (escapes, NUL, line separators) read as spaces.
func TestDetectRevertedMergesNoteIsOneLine(t *testing.T) {
	t.Parallel()
	const prefix = "the revert check was bounded to the last 2000 commits of main, because the commits since this branch was cut could not be counted: "
	for _, tt := range []struct {
		name       string
		commitsErr error
		wantNote   string
	}{
		{"empty error text", errors.New(""), prefix + "the error had no text"},
		{"whitespace only", errors.New(" \t\n "), prefix + "the error had no text"},
		{"escapes, NUL and separators", errors.New("log failed:\x1b[31m fatal\x00 bad revision\tend"), prefix + "log failed: [31m fatal bad revision end"},
		{"printable non-ASCII kept", errors.New("ref “main” missing"), prefix + "ref “main” missing"},
	} {
		g := fakeRevertTree{commitsErr: tt.commitsErr}
		report, err := DetectRevertedMerges(g, "main", "tree")
		if err != nil {
			t.Fatalf("%s: DetectRevertedMerges: %v; want the check to run", tt.name, err)
		}
		if report.Note != tt.wantNote {
			t.Errorf("%s: Note = %q, want %q", tt.name, report.Note, tt.wantNote)
		}
	}
}
