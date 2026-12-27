//go:build !integration

package git

import (
	"errors"
	"strings"
	"testing"
)

// fakeRevertTree is a RevertReader over three trees named "base", "main" and
// "tree": the merge base, the target and the candidate under test.
type fakeRevertTree struct {
	blobs   map[string]string            // blob sha -> content
	trees   map[string]map[string]string // tree name -> path -> blob sha
	changes []CommitFileChange
	// commits is what CommitsSinceCut counts, and commitsErr fails it.
	commits    int
	commitsErr error
	// limit, when set, records the limit CommitFileChanges was given.
	limit *int
}

func (f fakeRevertTree) MergeBase(a, b string) (string, error) { return "base", nil }

func (f fakeRevertTree) CommitsSinceCut(target, head, mergeBase string) (int, error) {
	return f.commits, f.commitsErr
}

func (f fakeRevertTree) TreeFileBlobs(rev string) (map[string]string, error) {
	return f.trees[rev], nil
}

func (f fakeRevertTree) CommitFileChanges(rev string, limit int) ([]CommitFileChange, error) {
	if f.limit != nil {
		*f.limit = limit
	}
	return f.changes, nil
}

func (f fakeRevertTree) BlobContent(sha string) (string, error) { return f.blobs[sha], nil }

// BlobDiffLines answers what a line diff would for the fixtures here: the lines
// one blob holds that the other does not, as multisets.
func (f fakeRevertTree) BlobDiffLines(oldBlob, newBlob string) (added, removed map[string]int, err error) {
	count := func(blob string) map[string]int {
		counts := map[string]int{}
		for _, line := range strings.Split(f.blobs[blob], "\n") {
			counts[line]++
		}
		return counts
	}
	oldLines, newLines := count(oldBlob), count(newBlob)
	return subtractLines(newLines, oldLines), subtractLines(oldLines, newLines), nil
}

func subtractLines(from, minus map[string]int) map[string]int {
	left := map[string]int{}
	for line, n := range from {
		if d := n - minus[line]; d > 0 {
			left[line] = d
		}
	}
	return left
}

// TestDetectRevertedMergesWindow: the scan reads back to the branch's cut when
// that is further than revertScanCommits, never fewer, and notes it when the cut
// cannot be counted instead of failing the check, with the error's text on one
// line (gt-3pmcxi, gt-ppl5lo).
func TestDetectRevertedMergesWindow(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		commits    int
		commitsErr error
		wantLimit  int
		wantNote   string
	}{
		{"cut further back than the floor", 3000, nil, 3000, ""},
		{"young branch keeps the floor", 40, nil, 2000, ""},
		{"cut cannot be counted", 0, errors.New("log failed:\n  fatal:   bad  revision"), 2000,
			"the revert check was bounded to the last 2000 commits of main, because the commits since this branch was cut could not be counted: log failed: fatal: bad revision"},
	} {
		var limit int
		g := fakeRevertTree{commits: tt.commits, commitsErr: tt.commitsErr, limit: &limit}
		report, err := DetectRevertedMerges(g, "main", "tree")
		if err != nil {
			t.Fatalf("%s: DetectRevertedMerges: %v; want the check to run", tt.name, err)
		}
		if limit != tt.wantLimit {
			t.Errorf("%s: CommitFileChanges limit = %d, want %d", tt.name, limit, tt.wantLimit)
		}
		if report.Note != tt.wantNote {
			t.Errorf("%s: Note = %q, want %q", tt.name, report.Note, tt.wantNote)
		}
	}
}

// TestRevertWindow: the window reaches back from the older of mergeBase's
// committer time and the oldest commit of target..head, less a day, and is
// passed to log --since, whose commit lines are counted (gt-3pmcxi).
func TestRevertWindow(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, mergeBase, commits, since, hashes string
		want                                    int
	}{
		{"merge base is the older cut", "2026-09-30T13:36:05-05:00", "2026-10-01T09:00:00-05:00\n",
			"2026-09-29T13:36:05-05:00", "aaa\nbbb\n", 2},
		{"oldest branch commit is the older cut", "2026-09-30T13:36:05-05:00",
			"2026-09-28T08:00:00-05:00\n2026-10-01T09:00:00-05:00\n", "2026-09-27T08:00:00-05:00", "aaa\nbbb\nccc\n", 3},
		{"branch has no commits of its own", "2026-09-30T13:36:05-05:00", "",
			"2026-09-29T13:36:05-05:00", "aaa\n", 1},
	} {
		s := newScripted(map[string]reply{
			"log -1 --format=%cI base":                      ok(tt.mergeBase + "\n"),
			"log --format=%cI main..HEAD":                   ok(tt.commits),
			"log --format=%H --since=" + tt.since + " main": ok(tt.hashes),
		})
		got, err := newTestGit(t, s).CommitsSinceCut("main", "HEAD", "base")
		if err != nil || got != tt.want {
			t.Errorf("%s: CommitsSinceCut = %d, %v; want %d", tt.name, got, err, tt.want)
		}
	}
}

// TestRevertWindowRefusesUnreadableHistory: a cut or a count git cannot read is
// an error, never a guessed window (gt-3pmcxi).
func TestRevertWindowRefusesUnreadableHistory(t *testing.T) {
	t.Parallel()
	const mergeBase = "2026-09-30T13:36:05-05:00\n"
	const count = "log --format=%H --since=2026-09-29T13:36:05-05:00 main"
	for _, tt := range []struct {
		name    string
		answers map[string]reply
	}{
		{"merge base has no time", map[string]reply{"log -1 --format=%cI base": fail(128, "bad revision")}},
		{"range unreadable", map[string]reply{
			"log -1 --format=%cI base": ok(mergeBase), "log --format=%cI main..HEAD": fail(128, "bad range")}},
		{"range date garbled", map[string]reply{
			"log -1 --format=%cI base": ok(mergeBase), "log --format=%cI main..HEAD": ok("not a time\n")}},
		{"count fails", map[string]reply{
			"log -1 --format=%cI base": ok(mergeBase), "log --format=%cI main..HEAD": ok(""), count: fail(128, "bad count")}},
	} {
		if got, err := newTestGit(t, newScripted(tt.answers)).CommitsSinceCut("main", "HEAD", "base"); err == nil {
			t.Errorf("%s: CommitsSinceCut = %d, nil; want an error", tt.name, got)
		}
	}
}

// detectFixReverted runs DetectRevertedMerges over a target commit that turned
// internal/pkg/lock.go from before into fixed, and a candidate that undoes it —
// lock.go back at before — while writing other as a file in another package.
// The candidate was cut after the fix, so its merge base already holds it.
func detectFixReverted(t *testing.T, before, fixed, other string) RevertReport {
	t.Helper()
	const lock = "internal/pkg/lock.go"
	g := fakeRevertTree{
		blobs: map[string]string{"before": before, "fixed": fixed, "other": other},
		trees: map[string]map[string]string{
			"base": {lock: "fixed"},
			"main": {lock: "fixed"},
			"tree": {lock: "before", "internal/other/other.go": "other"},
		},
		changes: []CommitFileChange{{Commit: "fix", Path: lock, OldBlob: "before", NewBlob: "fixed"}},
	}
	report, err := DetectRevertedMerges(g, "main", "tree")
	if err != nil {
		t.Fatalf("DetectRevertedMerges: %v", err)
	}
	return report
}

// A one-line fix that a stale branch undoes stays a revert when the branch also
// wrote an unrelated file holding a look-alike of the line the fix added
// (gt-s5eou).
func TestDetectRevertedMergesRefusesAnUnlockFixUndoneBesideAnUnrelatedFile(t *testing.T) {
	t.Parallel()
	const before = `package pkg

func (s *store) put(k string) {
	s.mu.Lock()
	s.items[k] = true
	s.mu.Unlock()
}
`
	const fixed = `package pkg

func (s *store) put(k string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[k] = true
}
`
	const other = `package other

func release(x *guard) {
	x.Unlock()
}
`
	report := detectFixReverted(t, before, fixed, other)
	if len(report.Relocated) != 0 {
		t.Errorf("a one-line fix was read as relocated: %+v", report.Relocated)
	}
	if len(report.Reverted) != 1 {
		t.Fatalf("got %d reverted commits, want 1: %+v", len(report.Reverted), report.Reverted)
	}
}

// A hunk big enough to have been carried is excused only by a file that holds
// all of it: with the keyword gone from one line, the file holds another block.
func TestDetectRevertedMergesKeepsTheKeywordOnACarriedBlock(t *testing.T) {
	t.Parallel()
	const before = `package pkg

func run(path string) {
	state.mu.Lock()
	state.mu.Unlock()
}
`
	const fixed = `package pkg

func run(path string) {
	state.mu.Lock()
	cfg := loadConfig(path)
	state.ready = markReady(cfg)
	state.names = collectNames(cfg)
	defer state.mu.Unlock()
}
`
	const carried = `package other

func run(path string) {
	cfg := loadConfig(path)
	s.ready = markReady(cfg)
	s.names = collectNames(cfg)
	defer s.mu.Unlock()
}
`
	const keywordDropped = `package other

func run(path string) {
	cfg := loadConfig(path)
	s.ready = markReady(cfg)
	s.names = collectNames(cfg)
	s.mu.Unlock()
}
`
	if report := detectFixReverted(t, before, fixed, carried); len(report.Reverted) != 0 || len(report.Relocated) != 1 {
		t.Errorf("a block carried to another package: reverted %+v, relocated %+v; want a relocation", report.Reverted, report.Relocated)
	}
	if report := detectFixReverted(t, before, fixed, keywordDropped); len(report.Reverted) != 1 || len(report.Relocated) != 0 {
		t.Errorf("a block that lost its defer: reverted %+v, relocated %+v; want a revert", report.Reverted, report.Relocated)
	}
}

// Under minMovedCodeLines the cross-package reading excuses nothing, even when
// another package holds every line.
func TestDetectRevertedMergesNeedsMinMovedCodeLinesToExcuseAMove(t *testing.T) {
	t.Parallel()
	const before = `package pkg

func run(path string) {
	state.mu.Lock()
}
`
	const fixed = `package pkg

func run(path string) {
	state.mu.Lock()
	cfg := loadConfig(path)
	state.ready = markReady(cfg)
}
`
	const carried = `package other

func run(path string) {
	cfg := loadConfig(path)
	s.ready = markReady(cfg)
}
`
	report := detectFixReverted(t, before, fixed, carried)
	if len(report.Reverted) != 1 || len(report.Relocated) != 0 {
		t.Errorf("a two-line block: reverted %+v, relocated %+v; want a revert", report.Reverted, report.Relocated)
	}
}

// blankLines writes the blank lines a fixture holds, so the counts these tests
// turn on are read off the construction rather than eyed in a raw string.
func blankLines(n int) string { return strings.Repeat("\n", n) }

// A commit that only strips blank lines is not merged content a branch can
// undo. With a blank line keyed as "" the strip reads as changeRemoved = {"": 5},
// and a branch whose diff adds ten blank lines to the same test file contains
// it — so the branch was refused for reverting a commit that removed no
// content (gt-cqzm3).
func TestDetectRevertedMergesIgnoresBlankLinesAsContent(t *testing.T) {
	t.Parallel()
	const configTest = "internal/cmd/config_test.go"
	stripped := "package cmd\n" + blankLines(6) + "func TestFoo(t *testing.T) {\n}\n"
	strippedOut := "package cmd\n\nfunc TestFoo(t *testing.T) {\n}\n"
	branch := "package cmd\n" + blankLines(9) + "func TestFoo(t *testing.T) {\n}\n\n\nfunc TestBar(t *testing.T) {\n}\n"
	g := fakeRevertTree{
		blobs: map[string]string{"stripped": stripped, "strippedOut": strippedOut, "branch": branch},
		trees: map[string]map[string]string{
			"base": {configTest: "strippedOut"},
			"main": {configTest: "strippedOut"},
			"tree": {configTest: "branch"},
		},
		changes: []CommitFileChange{{Commit: "strip", Path: configTest, OldBlob: "stripped", NewBlob: "strippedOut"}},
	}
	report, err := DetectRevertedMerges(g, "main", "tree")
	if err != nil {
		t.Fatalf("DetectRevertedMerges: %v", err)
	}
	if len(report.Reverted) != 0 || len(report.Relocated) != 0 {
		t.Errorf("a branch that adds blank lines: reverted %+v, relocated %+v; want neither", report.Reverted, report.Relocated)
	}
}

// Dropping blank lines must not cost a real revert: the branch here is a stale
// tree that never saw the line the commit added, and the blank lines it carries
// are not what detects it.
func TestDetectRevertedMergesStillCatchesARealRevertBesideBlankLines(t *testing.T) {
	t.Parallel()
	const configTest = "internal/cmd/config_test.go"
	const before = "package cmd\n\nfunc TestFoo(t *testing.T) {\n}\n"
	const after = "package cmd\n\nfunc TestFoo(t *testing.T) {\n\tcheckGot(t, want, got)\n}\n"
	branch := "package cmd\n" + blankLines(4) + "func TestFoo(t *testing.T) {\n}\n"
	g := fakeRevertTree{
		blobs: map[string]string{"before": before, "after": after, "branch": branch},
		trees: map[string]map[string]string{
			"base": {configTest: "after"},
			"main": {configTest: "after"},
			"tree": {configTest: "branch"},
		},
		changes: []CommitFileChange{{Commit: "fix", Path: configTest, OldBlob: "before", NewBlob: "after"}},
	}
	report, err := DetectRevertedMerges(g, "main", "tree")
	if err != nil {
		t.Fatalf("DetectRevertedMerges: %v", err)
	}
	if len(report.Reverted) != 1 || len(report.Relocated) != 0 {
		t.Errorf("a stale branch: reverted %+v, relocated %+v; want the commit reverted", report.Reverted, report.Relocated)
	}
}

// The gt-59p7e shape in miniature: two preload reads folded into one combined
// call. preloadTwoReads is the file before main's first commit, preloadCollapsed
// after it merged the wisps reads, preloadWithIssues after the purely additive
// commit that added the issues read, and preloadCombined is a branch that
// supersedes both reads with one call.
const (
	supersededPath = "internal/cmd/polecat.go"

	preloadTwoReads = `package cmd

func buildRigSeats(b *bd.Client) {
	if err := b.ListLabeledWisps("gt:agent"); err != nil {
		warnf(err)
	}
	if err := b.ListLabeledWisps("gt:merge-request"); err != nil {
		warnf(err)
	}
}
`

	preloadCollapsed = `package cmd

func buildRigSeats(b *bd.Client) {
	// ONE wisps read for both label sets this listing wants.
	if err := b.PreloadLabeledWisps("gt:agent", "gt:merge-request"); err != nil {
		warnf(err)
	}
}
`

	preloadWithIssues = `package cmd

func buildRigSeats(b *bd.Client) {
	// ONE wisps read for both label sets this listing wants.
	if err := b.PreloadLabeledWisps("gt:agent", "gt:merge-request"); err != nil {
		warnf(err)
	}

	// The issues read, one more round trip.
	if err := b.PreloadIssues([]string{"gt:agent", "gt:merge-request"}, workStatuses); err != nil {
		warnf(err)
	}
}
`

	preloadCombined = `package cmd

func buildRigSeats(b *bd.Client) {
	// ONE read for both tables.
	if err := b.PreloadBeads([]string{"gt:agent", "gt:merge-request"}, workStatuses); err != nil {
		warnf(err)
	}
}
`

	// preloadEdited is the read dropped with no call written over it: the
	// branch's own work sits beside the hole it left.
	preloadEdited = `package cmd

func buildRigSeats(b *bd.Client) {
	// ONE wisps read for both label sets this listing wants.
	if err := b.PreloadLabeledWisps("gt:agent", "gt:merge-request"); err != nil {
		warnf(err)
	}
	audit("seats")
}
`
)

// supersededPreloadTree builds those four blobs into an observation: main's tip
// is the additive issues-read commit, and the candidate writes candidateBlob.
func supersededPreloadTree(candidateBlob string) fakeRevertTree {
	return fakeRevertTree{
		blobs: map[string]string{
			"twoReads": preloadTwoReads, "collapsed": preloadCollapsed,
			"withIssues": preloadWithIssues, "combined": preloadCombined,
			"edited": preloadEdited,
		},
		trees: map[string]map[string]string{
			"base": {supersededPath: "withIssues"},
			"main": {supersededPath: "withIssues"},
			"tree": {supersededPath: candidateBlob},
		},
		changes: []CommitFileChange{
			{Commit: "collapse the wisps reads", Path: supersededPath, OldBlob: "twoReads", NewBlob: "collapsed"},
			{Commit: "add the issues read", Path: supersededPath, OldBlob: "collapsed", NewBlob: "withIssues"},
		},
	}
}

// A branch that SUPERSEDES a merged change is not undoing it. The read this
// branch deletes was added on its own, so the change has nothing to restore and
// nothing in the second containment weighed against the deletion — it was
// refused for doing what its bead asked, merging the two reads into one call
// (gt-gas9g).
func TestDetectRevertedMergesReadsASupersedingEditAsNoRevert(t *testing.T) {
	t.Parallel()
	report, err := DetectRevertedMerges(supersededPreloadTree("combined"), "main", "tree")
	if err != nil {
		t.Fatalf("DetectRevertedMerges: %v", err)
	}
	if len(report.Reverted) != 0 || len(report.Relocated) != 0 {
		t.Errorf("a branch that supersedes the added read with one combined call: reverted %+v, relocated %+v; want neither",
			report.Reverted, report.Relocated)
	}
}

// The other edge of that reading: the same tree dropping the added read and
// writing an edit of its own is still undoing the change. Nothing covers the
// deleted lines, so the removal is the whole of the addition and the
// observation stands (gt-gas9g).
func TestDetectRevertedMergesStillRefusesADeletedAdditionBesideAnEdit(t *testing.T) {
	t.Parallel()
	report, err := DetectRevertedMerges(supersededPreloadTree("edited"), "main", "tree")
	if err != nil {
		t.Fatalf("DetectRevertedMerges: %v", err)
	}
	if len(report.Reverted) != 1 || len(report.Relocated) != 0 {
		t.Errorf("a tree that drops the added read beside an edit of its own: reverted %+v, relocated %+v; want the commit reverted",
			report.Reverted, report.Relocated)
	}
}

// The gt-qw70y shape in miniature: main added one row to a docs table, and the
// branch reworded that row in place. The row is there, updated; nothing merged
// is taken back — but the branch removes exactly the line main added, so an
// addition with no removal beside it reads as undone.
const (
	tablePath = "docs/testing.md"

	tableBefore = "| target | command | runs |\n" +
		"| `make test` | `go test ./...` | never |\n"

	tableWithPresubmitRow = tableBefore +
		"| `make presubmit` | `make lint`, then `go build ./...` | never | the cheap first look (gt-ssyxd) |\n"

	tableRowReworded = tableBefore +
		"| `make presubmit` | `make lint`, then `go build ./...` | never | the cheap first look, before the push (gt-ssyxd) |\n"

	tableRowDropped = tableBefore +
		"| `make bench` | `go test -bench=. ./...` | weekly | nightly bench numbers (gt-bench) |\n"
)

// rewordedTableTree builds those blobs into an observation: main's tip is the
// table with the added row, and the candidate writes candidateBlob over it.
func rewordedTableTree(candidateBlob string) fakeRevertTree {
	return fakeRevertTree{
		blobs: map[string]string{
			"before": tableBefore, "withRow": tableWithPresubmitRow,
			"reworded": tableRowReworded, "dropped": tableRowDropped,
		},
		trees: map[string]map[string]string{
			"base": {tablePath: "withRow"},
			"main": {tablePath: "withRow"},
			"tree": {tablePath: candidateBlob},
		},
		changes: []CommitFileChange{
			{Commit: "add the presubmit row", Path: tablePath, OldBlob: "before", NewBlob: "withRow"},
		},
	}
}

// A branch that edits an added line in place is superseding it, not undoing
// it: the line the change added is gone from the branch's tree because the
// branch wrote its reworded copy in the same place (gt-qw70y).
func TestDetectRevertedMergesReadsARewordedAdditionAsNoRevert(t *testing.T) {
	t.Parallel()
	report, err := DetectRevertedMerges(rewordedTableTree("reworded"), "main", "tree")
	if err != nil {
		t.Fatalf("DetectRevertedMerges: %v", err)
	}
	if len(report.Reverted) != 0 || len(report.Relocated) != 0 {
		t.Errorf("a branch that rewords the added row in place: reverted %+v, relocated %+v; want neither",
			report.Reverted, report.Relocated)
	}
}

// The edge that reading must not cross: an addition the branch drops while
// writing a line of its own over the hole is undoing the change. The line it
// wrote shares only a table's scaffolding with the one it dropped.
func TestDetectRevertedMergesStillRefusesADroppedAdditionBesideItsOwnRow(t *testing.T) {
	t.Parallel()
	report, err := DetectRevertedMerges(rewordedTableTree("dropped"), "main", "tree")
	if err != nil {
		t.Fatalf("DetectRevertedMerges: %v", err)
	}
	if len(report.Reverted) != 1 || len(report.Relocated) != 0 {
		t.Errorf("a tree that drops the added row beside a row of its own: reverted %+v, relocated %+v; want the commit reverted",
			report.Reverted, report.Relocated)
	}
}

// pkgFile is a file of package pkg holding lines after its package clause.
func pkgFile(lines ...string) string {
	return "package pkg\n\n" + strings.Join(lines, "\n") + "\n"
}

// runDetect runs DetectRevertedMerges over g, from main to tree.
func runDetect(t *testing.T, g fakeRevertTree) RevertReport {
	t.Helper()
	report, err := DetectRevertedMerges(g, "main", "tree")
	if err != nil {
		t.Fatalf("DetectRevertedMerges: %v", err)
	}
	return report
}

// A sibling that held the line before the commit is no copy of the commit's, so
// restoring the file the commit changed undoes the commit (gt-m0v8xb).
func TestDetectRevertedMergesRefusesARestoredLineASiblingStillHolds(t *testing.T) {
	t.Parallel()
	before := pkgFile("func put() {", "\ts.items = 1", "}")
	fixed := pkgFile("func put() {", "\ts.mu.Lock()", "\ts.items = 1", "}")
	sibling := pkgFile("func get() {", "\ts.mu.Lock()", "}")
	g := fakeRevertTree{
		blobs: map[string]string{"before": before, "fixed": fixed, "sibling": sibling},
		trees: map[string]map[string]string{
			"base": {"pkg/put.go": "fixed", "pkg/get.go": "sibling"},
			"main": {"pkg/put.go": "fixed", "pkg/get.go": "sibling"},
			"tree": {"pkg/put.go": "before", "pkg/get.go": "sibling"},
		},
		changes: []CommitFileChange{{Commit: "lock the put", Path: "pkg/put.go", OldBlob: "before", NewBlob: "fixed"}},
	}
	if r := runDetect(t, g); len(r.Reverted) != 1 || len(r.Relocated) != 0 {
		t.Errorf("reverted %+v, relocated %+v; want the commit reverted", r.Reverted, r.Relocated)
	}
}

// A file of another package that already held the reverted lines in the merge
// base excuses nothing when the candidate's edit to it adds none of them: the
// branch did not carry them there (gt-m0v8xb).
func TestDetectRevertedMergesRefusesACopyTheMergeBaseAlreadyHeld(t *testing.T) {
	t.Parallel()
	if r := runDetect(t, heldElsewhereTree()); len(r.Reverted) != 1 || len(r.Relocated) != 0 {
		t.Errorf("reverted %+v, relocated %+v; want the commit reverted", r.Reverted, r.Relocated)
	}
}

// heldElsewhereTree restores pkg/lock.go, as a blob of its own, while another
// package has held the reverted lines since before the merge base.
func heldElsewhereTree() fakeRevertTree {
	before := pkgFile("func run(path string) {", "\tstate.mu.Lock()", "\tstate.mu.Unlock()", "}")
	fixed := pkgFile("func run(path string) {", "\tstate.mu.Lock()", "\tcfg := loadConfig(path)", "\tstate.ready = markReady(cfg)", "\tstate.names = collectNames(cfg)", "\tdefer state.mu.Unlock()", "}")
	held := pkgFile("func run(path string) {", "\tcfg := loadConfig(path)", "\ts.ready = markReady(cfg)", "\ts.names = collectNames(cfg)", "\tdefer s.mu.Unlock()", "}")
	return fakeRevertTree{
		blobs: map[string]string{"before": before, "restored": before, "fixed": fixed, "held": held, "edited": held + "func unrelated() {}\n"},
		trees: map[string]map[string]string{
			"base": {"pkg/lock.go": "fixed", "other/other.go": "held"},
			"main": {"pkg/lock.go": "fixed", "other/other.go": "held"},
			"tree": {"pkg/lock.go": "restored", "other/other.go": "edited"},
		},
		changes: []CommitFileChange{{Commit: "carry the block", Path: "pkg/lock.go", OldBlob: "before", NewBlob: "fixed"}},
	}
}

// Code the candidate carried into a sibling file it added is still the commit's
// code, wherever in the package it landed (gt-x748o).
func TestDetectRevertedMergesRelocatesLinesMovedToASiblingFile(t *testing.T) {
	t.Parallel()
	before := pkgFile("func run(path string) {", "\tstate.mu.Lock()", "}")
	fixed := pkgFile("func run(path string) {", "\tstate.mu.Lock()", "\tcfg := loadConfig(path)", "\tstate.ready = markReady(cfg)", "}")
	helpers := pkgFile("func prepare(path string) {", "\tcfg := loadConfig(path)", "\tstate.ready = markReady(cfg)", "}")
	g := fakeRevertTree{
		blobs: map[string]string{"before": before, "fixed": fixed, "helpers": helpers},
		trees: map[string]map[string]string{
			"base": {"pkg/lock.go": "fixed"},
			"main": {"pkg/lock.go": "fixed"},
			"tree": {"pkg/lock.go": "before", "pkg/helpers.go": "helpers"},
		},
		changes: []CommitFileChange{{Commit: "load the config", Path: "pkg/lock.go", OldBlob: "before", NewBlob: "fixed"}},
	}
	if r := runDetect(t, g); len(r.Reverted) != 0 || len(r.Relocated) != 1 {
		t.Errorf("reverted %+v, relocated %+v; want the commit relocated", r.Reverted, r.Relocated)
	}
}

// A candidate that re-indents the commit's line inside its own file, in a change
// the detector observes, is not reverting it: the file holds as many copies as
// the merge base did (gt-x748o).
func TestDetectRevertedMergesReadsAReindentedLineAsKept(t *testing.T) {
	t.Parallel()
	before := pkgFile("func run(path string) {", "\tstate.ready = markReady(path)", "}")
	fixed := pkgFile("func run(path string) {", "\tstate.ready = markReady(path)", "\tstate.mu.Unlock()", "}")
	nested := pkgFile("func run(path string) {", "\tstate.ready = markReady(path)", "\tif path != \"\" {", "\t\tstate.mu.Unlock()", "\t}", "}")
	g := fakeRevertTree{
		blobs: map[string]string{"before": before, "fixed": fixed, "nested": nested},
		trees: map[string]map[string]string{
			"base": {"pkg/lock.go": "fixed"},
			"main": {"pkg/lock.go": "fixed"},
			"tree": {"pkg/lock.go": "nested"},
		},
		changes: []CommitFileChange{{Commit: "unlock after the ready", Path: "pkg/lock.go", OldBlob: "before", NewBlob: "fixed"}},
	}
	if r := runDetect(t, g); len(r.Reverted) != 0 || len(r.Relocated) != 1 {
		t.Errorf("reverted %+v, relocated %+v; want the re-indented line kept, not reverted", r.Reverted, r.Relocated)
	}
}

// Two copies of a line stand in one file, and the commit added the one in
// func one. Dropping the older copy in func two keeps the commit's line where it
// stood; dropping the commit's own copy reverts it, though an identical line
// still stands a function away (gt-0wy03, gt-m0v8xb).
func TestDetectRevertedMergesCountsALineByWhereItStands(t *testing.T) {
	t.Parallel()
	before := pkgFile("func one() {", "\tcheckGot(t, want, got)", "}", "func two() {", "\tt.Parallel()", "\tcheckGot(t, want, got)", "}")
	added := pkgFile("func one() {", "\tt.Parallel()", "\tcheckGot(t, want, got)", "}", "func two() {", "\tt.Parallel()", "\tcheckGot(t, want, got)", "}")
	for _, tt := range []struct {
		candidate string
		relocated bool
	}{
		{pkgFile("func one() {", "\tt.Parallel()", "\tcheckGot(t, want, got)", "}", "func two() {", "\tcheckGot(t, want, got)", "}"), true},
		{pkgFile("func one() {", "\tcheckGot(t, want, got)", "}", "func two() {", "\tt.Parallel()", "\tcheckGot(t, want, got)", "}"), false},
	} {
		g := fakeRevertTree{
			blobs: map[string]string{"before": before, "added": added, "candidate": tt.candidate},
			trees: map[string]map[string]string{
				"base": {"pkg/one.go": "added"},
				"main": {"pkg/one.go": "added"},
				"tree": {"pkg/one.go": "candidate"},
			},
			changes: []CommitFileChange{{Commit: "add t.Parallel to one", Path: "pkg/one.go", OldBlob: "before", NewBlob: "added"}},
		}
		if r := runDetect(t, g); len(r.Reverted)+len(r.Relocated) != 1 || (len(r.Relocated) == 1) != tt.relocated {
			t.Errorf("reverted %+v, relocated %+v; want relocated=%t", r.Reverted, r.Relocated, tt.relocated)
		}
	}
}

// The commit adds a line in two functions, beside an older copy in a third, and
// the candidate keeps only the first: the kept copy does not excuse the dropped
// one, whatever order the contexts are read in (gt-m0v8xb).
func TestDetectRevertedMergesRefusesOneOfTwoAddedCopiesDropped(t *testing.T) {
	t.Parallel()
	before := pkgFile("func one() {", "\topen()", "}", "func two() {", "\tread()", "}", "func three() {", "\tcheck()", "\tshut()", "}")
	added := pkgFile("func one() {", "\tcheck()", "\topen()", "}", "func two() {", "\tcheck()", "\tread()", "}", "func three() {", "\tcheck()", "\tshut()", "}")
	candidate := pkgFile("func one() {", "\tcheck()", "\topen()", "}", "func two() {", "\tread()", "}", "func three() {", "\tshut()", "}")
	g := fakeRevertTree{
		blobs: map[string]string{"before": before, "added": added, "candidate": candidate},
		trees: map[string]map[string]string{
			"base": {"pkg/a.go": "added"},
			"main": {"pkg/a.go": "added"},
			"tree": {"pkg/a.go": "candidate"},
		},
		changes: []CommitFileChange{{Commit: "check in both", Path: "pkg/a.go", OldBlob: "before", NewBlob: "added"}},
	}
	for range 50 { // map order varies between runs
		if r := runDetect(t, g); len(r.Reverted) != 1 || len(r.Relocated) != 0 {
			t.Fatalf("reverted %+v, relocated %+v; want the commit reverted", r.Reverted, r.Relocated)
		}
	}
}

// failingRead is a fakeRevertTree whose at-th blob read fails.
type failingRead struct {
	fakeRevertTree
	at    int
	reads *int
}

var errBlobRead = errors.New("blob read refused")

func (f failingRead) BlobContent(sha string) (string, error) {
	*f.reads++
	if *f.reads == f.at {
		return "", errBlobRead
	}
	return f.fakeRevertTree.BlobContent(sha)
}

// Every blob the relocation readings take is needed for the verdict, so a read
// that fails ends the check with its error, whichever read it is.
func TestDetectRevertedMergesReportsAFailedBlobRead(t *testing.T) {
	t.Parallel()
	g := heldElsewhereTree()
	for at := 1; at <= 50; at++ {
		reads := 0
		_, err := DetectRevertedMerges(failingRead{fakeRevertTree: g, at: at, reads: &reads}, "main", "tree")
		if reads < at { // the whole check ran on fewer reads
			if err != nil || at < 8 {
				t.Fatalf("the check ended after %d reads with %v; want at least 7 reads and no error", reads, err)
			}
			return
		}
		if !errors.Is(err, errBlobRead) {
			t.Fatalf("read %d failed and the check answered %v; want the read's error", at, err)
		}
	}
	t.Fatal("the check still reads blobs after 50; want it done")
}

// A sibling that gained the commit's line carries it, though the candidate also
// dropped an older copy and the directory holds fewer than before (gt-m0v8xb).
func TestDetectRevertedMergesRelocatesAMovedLineBesideADroppedOldCopy(t *testing.T) {
	t.Parallel()
	before, fixed := pkgFile("func put() {", "}"), pkgFile("func put() {", "\tcheck()", "}")
	g := fakeRevertTree{
		blobs: map[string]string{"before": before, "fixed": fixed, "old": pkgFile("func get() {", "\tcheck()", "}"), "cut": pkgFile("func get() {", "}"), "moved": pkgFile("func guard() {", "\tcheck()", "}")},
		trees: map[string]map[string]string{
			"base": {"pkg/put.go": "fixed", "pkg/get.go": "old"},
			"main": {"pkg/put.go": "fixed", "pkg/get.go": "old"},
			"tree": {"pkg/put.go": "before", "pkg/get.go": "cut", "pkg/guard.go": "moved"},
		},
		changes: []CommitFileChange{{Commit: "check the put", Path: "pkg/put.go", OldBlob: "before", NewBlob: "fixed"}},
	}
	if r := runDetect(t, g); len(r.Reverted) != 0 || len(r.Relocated) != 1 {
		t.Errorf("reverted %+v, relocated %+v; want the commit relocated", r.Reverted, r.Relocated)
	}
}

// Two added lines that differ only in their qualifier need two copies in the
// other package's file: one carried copy does not stand for both (gt-m0v8xb).
func TestDetectRevertedMergesNeedsACarriedCopyForEachAddedLine(t *testing.T) {
	t.Parallel()
	before := pkgFile("func run(path string) {", "}")
	fixed := pkgFile("func run(path string) {", "\tcfg := loadConfig(path)", "\told.names = collectNames(cfg)", "\tnext.names = collectNames(cfg)", "\tstate.ready = markReady(cfg)", "}")
	one := pkgFile("func load(path string) {", "\tcfg := loadConfig(path)", "\tout.names = collectNames(cfg)", "\tout.ready = markReady(cfg)", "}")
	g := fakeRevertTree{
		blobs: map[string]string{"before": before, "fixed": fixed, "one": one},
		trees: map[string]map[string]string{
			"base": {"pkg/run.go": "fixed"},
			"main": {"pkg/run.go": "fixed"},
			"tree": {"pkg/run.go": "before", "other/load.go": "one"},
		},
		changes: []CommitFileChange{{Commit: "name both", Path: "pkg/run.go", OldBlob: "before", NewBlob: "fixed"}},
	}
	if r := runDetect(t, g); len(r.Reverted) != 1 || len(r.Relocated) != 0 {
		t.Errorf("reverted %+v, relocated %+v; want the commit reverted", r.Reverted, r.Relocated)
	}
}
