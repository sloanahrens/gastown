package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/taskmap"
)

// backlogTestNow is the fixed clock every digest test builds with, so printed
// ages are exact and nothing depends on when the test runs.
var backlogTestNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// backlogTestBead is an open bead updated days before backlogTestNow.
func backlogTestBead(id, typ string, prio, ageDays int, assignee, title string) *beads.Issue {
	return &beads.Issue{
		ID:        id,
		Type:      typ,
		Priority:  prio,
		Assignee:  assignee,
		Title:     title,
		UpdatedAt: backlogTestNow.Add(-time.Duration(ageDays) * 24 * time.Hour).Format(time.RFC3339),
	}
}

func TestBacklogDigestPrintsEachRigPriorityCountsAndOldestFirst(t *testing.T) {
	t.Parallel()
	rigs := []backlogRig{
		{name: "gastown", beads: []*beads.Issue{
			backlogTestBead("gt-new", "task", 1, 3, "gastown/polecats/nux", "fresh"),
			backlogTestBead("gt-mid", "bug", 2, 15, "gastown/crew/dunlin", "mid"),
			backlogTestBead("gt-old", "feature", 1, 40, "gastown/polecats/pearl", "old"),
		}},
		{name: "beads", beads: []*beads.Issue{
			backlogTestBead("be-a", "task", 2, 20, "beads/crew/x", "a"),
		}},
	}
	var out bytes.Buffer
	if err := runBacklogDigest(&out, func() ([]backlogRig, error) { return rigs, nil }, backlogTestNow); err != nil {
		t.Fatal(err)
	}
	want := `gastown: 2 stale beads (P1 1, P2 1)
  gt-old [P1] gastown/polecats/pearl 40d old
  gt-mid [P2] gastown/crew/dunlin 15d mid
beads: 1 stale bead (P2 1)
  be-a [P2] beads/crew/x 20d a
`
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

// TestBacklogDigestReadsTheRegistrySortedAndKeepsAFailedRead drives the
// production lister over a town's rigs.json: the rigs come back sorted, each is
// read from its own resolved .beads, and a rig whose read failed keeps that
// error while the rigs that answered keep their beads.
func TestBacklogDigestReadsTheRegistrySortedAndKeepsAFailedRead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(town, "mayor", "rigs.json"), `{"version":1,"rigs":{"zeta":{},"alpha":{}}}`)
	alphaDir, zetaDir := filepath.Join(town, "alpha", ".beads"), filepath.Join(town, "zeta", ".beads")
	read := func(beadsDir string) ([]*beads.Issue, error) {
		switch beadsDir {
		case alphaDir:
			return []*beads.Issue{backlogTestBead("al-1", "task", 2, 15, "alpha/crew/x", "a")}, nil
		case zetaDir:
			return nil, errors.New("connection refused")
		default:
			return nil, fmt.Errorf("read %q, want a rig's .beads", beadsDir)
		}
	}
	rigs, err := readBacklogRigs(town, read)
	if err != nil {
		t.Fatal(err)
	}
	if len(rigs) != 2 || rigs[0].name != "alpha" || rigs[1].name != "zeta" {
		t.Fatalf("rigs = %+v, want alpha then zeta", rigs)
	}
	if len(rigs[0].beads) != 1 || rigs[0].err != nil {
		t.Errorf("alpha = %+v, want its bead and no error", rigs[0])
	}
	if rigs[1].err == nil || len(rigs[1].beads) != 0 {
		t.Errorf("zeta = %+v, want the read error kept", rigs[1])
	}
}

// TestBacklogDigestUnreadableRigStillPrintsTheOthers pins the failure shape: a
// rig whose read failed prints one unavailable line in its place, the rigs
// that answered still print, and the command then reports an error so it
// exits non-zero.
func TestBacklogDigestUnreadableRigStillPrintsTheOthers(t *testing.T) {
	t.Parallel()
	rigs := []backlogRig{
		{name: "bad", err: errors.New("connection refused")},
		{name: "good", beads: []*beads.Issue{
			backlogTestBead("be-old", "task", 2, 15, "beads/crew/x", "old"),
		}},
	}
	var out bytes.Buffer
	err := runBacklogDigest(&out, func() ([]backlogRig, error) { return rigs, nil }, backlogTestNow)
	if err == nil {
		t.Fatal("digest succeeded with a rig that could not be read")
	}
	want := `rig bad: unavailable (connection refused)
good: 1 stale bead (P2 1)
  be-old [P2] beads/crew/x 15d old
`
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestBacklogDigestRefusesAMalformedRigsRegistry(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(town, "mayor", "rigs.json"), `{"rigs":`)
	_, err := readBacklogRigs(town, func(string) ([]*beads.Issue, error) {
		t.Fatal("read a rig after the registry failed to load")
		return nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "loading rigs config") {
		t.Fatalf("error = %v, want a loading rigs config error", err)
	}
}

func TestBacklogDigestRefusesOutsideATown(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	err := runBacklogDigestFrom(&out, func() (string, error) {
		return "", errors.New("no workspace")
	}, readRigBeads, backlogTestNow)
	if err == nil || !strings.Contains(err.Error(), "not in a Gas Town workspace") {
		t.Fatalf("error = %v, want a not in a Gas Town workspace error", err)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q, want nothing", out.String())
	}
}

// TestBacklogDigestRefusesAnUnreadableOrEmptyTown: a rig list that cannot be
// read, and a town with no rigs, are both refused with nothing printed; an
// empty registry is not a clean backlog.
// backlogFakeStore answers List from its fixed beads, keeping only the statuses
// opts.Status names (several joined by commas), as bd does. When err is set it
// returns both its beads and err, as a failing store might.
type backlogFakeStore struct {
	beads []*beads.Issue
	err   error
}

func (s backlogFakeStore) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	if s.err != nil {
		return s.beads, s.err
	}
	want := strings.Split(opts.Status, ",")
	var out []*beads.Issue
	for _, is := range s.beads {
		if slices.Contains(want, is.Status) {
			out = append(out, is)
		}
	}
	return out, nil
}

// TestBacklogDigestListsClaimedWorkButNotDeferredClosedOrHandoff pins the read
// contract: open, in_progress, blocked and hooked beads come back, deferred and
// closed ones stay out, and a handoff bead is dropped though it stays in
// progress by design.
func TestBacklogDigestListsClaimedWorkButNotDeferredClosedOrHandoff(t *testing.T) {
	t.Parallel()
	beadWith := func(id, status string, labels ...string) *beads.Issue {
		return &beads.Issue{ID: id, Status: status, Labels: labels}
	}
	store := backlogFakeStore{beads: []*beads.Issue{
		beadWith("open-1", "open"),
		beadWith("progress-1", "in_progress"),
		beadWith("blocked-1", "blocked"),
		beadWith("hooked-1", "hooked"),
		beadWith("deferred-1", "deferred"),
		beadWith("closed-1", "closed"),
		beadWith("handoff-1", "in_progress", "handoff"),
	}}
	got, err := listStaleWork(store)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, is := range got {
		ids = append(ids, is.ID)
	}
	want := []string{"open-1", "progress-1", "blocked-1", "hooked-1"}
	if !slices.Equal(ids, want) {
		t.Errorf("ids = %v, want %v", ids, want)
	}
}

func TestBacklogDigestReportsAFailedListWithNoBeads(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("connection refused")
	store := backlogFakeStore{
		beads: []*beads.Issue{{ID: "partial-1", Status: "open"}},
		err:   wantErr,
	}
	got, err := listStaleWork(store)
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
	if len(got) != 0 {
		t.Errorf("beads = %v, want none", got)
	}
}

func TestBacklogDigestRefusesAnUnreadableOrEmptyTown(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		list backlogLister
		want string
	}{
		{
			name: "lister failure",
			list: func() ([]backlogRig, error) {
				return nil, errors.New("loading rigs config: unreadable")
			},
			want: "unreadable",
		},
		{
			name: "no rigs registered",
			list: func() ([]backlogRig, error) { return nil, nil },
			want: "no rigs registered",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runBacklogDigest(&out, tc.list, backlogTestNow)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Errorf("printed %q, want nothing", out.String())
			}
		})
	}
}

func backlogTestTown(t *testing.T, rigs string) string {
	t.Helper()
	town := t.TempDir()
	mustMkdirAll(t, filepath.Join(town, "mayor"))
	writeTestFile(t, filepath.Join(town, "mayor", "rigs.json"), rigs)
	return town
}

func TestBacklogDigestPrintsTownAndClaudeTrackers(t *testing.T) {
	t.Parallel()
	town := backlogTestTown(t, `{"version":1,"rigs":{"gastown":{}}}`)
	mustMkdirAll(t, filepath.Join(town, "claude-beads"))
	beadsByDir := map[string][]*beads.Issue{
		beads.ResolveBeadsDir(town):                                {backlogTestBead("hq-1", "task", 1, 20, "mayor", "town")},
		beads.ResolveBeadsDir(filepath.Join(town, "claude-beads")): {backlogTestBead("claude-1", "bug", 3, 30, "user", "claude")},
	}
	read := func(dir string) ([]*beads.Issue, error) { return beadsByDir[dir], nil }
	var out bytes.Buffer
	if err := runBacklogDigestFrom(&out, func() (string, error) { return town, nil }, read, backlogTestNow); err != nil {
		t.Fatal(err)
	}
	want := `gastown: no stale beads
town: 1 stale bead (P1 1)
  hq-1 [P1] mayor 20d town
claude: 1 stale bead (P3 1)
  claude-1 [P3] user 30d claude
`
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestBacklogDigestTrackerRows(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		claude    string // the claude-beads entry: none, a file, a symlink loop or a directory
		townErr   error
		claudeErr error
		want      string
	}{
		{"no claude-beads directory", "", nil, nil, "gastown: no stale beads\ntown: no stale beads\n"},
		{"claude-beads is a file", "file", nil, nil, "rig claude: unavailable (claude-beads is not a directory)"},
		{"claude-beads cannot be stat'ed", "loop", nil, nil, "rig claude: unavailable (stat "},
		{"failed town read", "", errors.New("connection refused"), nil, "rig town: unavailable (connection refused)"},
		{"failed claude read", "dir", nil, errors.New("connection refused"), "rig claude: unavailable (connection refused)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := backlogTestTown(t, `{"version":1,"rigs":{"gastown":{}}}`)
			claudeRoot := filepath.Join(town, "claude-beads")
			switch tc.claude {
			case "file":
				writeTestFile(t, claudeRoot, "x")
			case "loop":
				mustSymlink(t, "claude-beads", claudeRoot)
			case "dir":
				mustMkdirAll(t, claudeRoot)
			}
			readErrs := map[string]error{
				beads.ResolveBeadsDir(town):       tc.townErr,
				beads.ResolveBeadsDir(claudeRoot): tc.claudeErr,
			}
			read := func(dir string) ([]*beads.Issue, error) { return nil, readErrs[dir] }
			var out bytes.Buffer
			err := runBacklogDigestFrom(&out, func() (string, error) { return town, nil }, read, backlogTestNow)
			if !strings.Contains(out.String(), tc.want) || strings.Contains(out.String(), "claude") != (tc.claude != "") {
				t.Errorf("output:\n%s\nwant %q", out.String(), tc.want)
			}
			if unavailable := strings.Contains(out.String(), "unavailable"); (err != nil) != unavailable {
				t.Errorf("error = %v, want an error exactly when a line is unavailable", err)
			}
		})
	}
}

// TestBacklogDigestClaudeStatOutcomes injects lstat and stat: only an lstat
// not-exist leaves the claude row out. A stat error after a good lstat, the
// not-exist one included (a dangling link), keeps its error on the row. The
// fake lstat returns no info, so the code must not read it.
func TestBacklogDigestClaudeStatOutcomes(t *testing.T) {
	t.Parallel()
	town := backlogTestTown(t, `{"version":1,"rigs":{"gastown":{}}}`)
	read := func(string) ([]*beads.Issue, error) { return nil, nil }
	boom := errors.New("boom")
	notExist := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	fails := func(string) (os.FileInfo, error) { return nil, boom }
	lstatOK := func(string) (os.FileInfo, error) { return nil, nil }
	cases := []struct {
		name    string
		lstat   func(string) (os.FileInfo, error)
		stat    func(string) (os.FileInfo, error)
		wantRow bool
		wantErr error
	}{
		{"lstat not-exist gives no claude row", notExist, fails, false, nil},
		{"lstat error gives a claude row", fails, notExist, true, boom},
		{"stat not-exist after a good lstat gives a claude row", lstatOK, notExist, true, os.ErrNotExist},
		{"stat error after a good lstat gives a claude row", lstatOK, fails, true, boom},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows, err := readBacklogTrackers(town, read, tc.lstat, tc.stat)
			if err != nil {
				t.Fatal(err)
			}
			hasRow := len(rows) > 0 && rows[len(rows)-1].name == "claude"
			if hasRow != tc.wantRow {
				t.Fatalf("claude row = %v, want %v; rows %+v", hasRow, tc.wantRow, rows)
			}
			if tc.wantRow && !errors.Is(rows[len(rows)-1].err, tc.wantErr) {
				t.Errorf("claude err = %v, want %v", rows[len(rows)-1].err, tc.wantErr)
			}
		})
	}
}

// TestBacklogDigestRefusesARigNamedLikeATracker: a rig named "town" or "claude"
// would print under the tracker's name, so the list is refused with the rig
// named and no tracker row is added.
func TestBacklogDigestRefusesARigNamedLikeATracker(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"town", "claude"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			town := backlogTestTown(t, fmt.Sprintf(`{"version":1,"rigs":{%q:{}}}`, name))
			read := func(string) ([]*beads.Issue, error) { return nil, nil }
			rows, err := readBacklogTrackers(town, read, os.Lstat, os.Stat)
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", name)) {
				t.Fatalf("error = %v, want one naming rig %q", err, name)
			}
			if rows != nil {
				t.Errorf("rows = %+v, want none", rows)
			}
		})
	}
}

func TestBacklogDigestEmptyRegistryWithTrackersRefused(t *testing.T) {
	t.Parallel()
	town := backlogTestTown(t, `{"version":1,"rigs":{}}`)
	for _, dir := range []string{".beads", "claude-beads"} {
		mustMkdirAll(t, filepath.Join(town, dir))
	}
	var out bytes.Buffer
	read := func(string) ([]*beads.Issue, error) { return nil, nil }
	err := runBacklogDigestFrom(&out, func() (string, error) { return town, nil }, read, backlogTestNow)
	if err == nil || !strings.Contains(err.Error(), "no rigs registered") {
		t.Fatalf("error = %v, want no rigs registered", err)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q, want nothing", out.String())
	}
}

func TestBacklogDigestHelpAndTaskMapNameTheTrackers(t *testing.T) {
	t.Parallel()
	entry, ok := taskmap.Lookup("backlog digest")
	if !ok {
		t.Fatal("backlog digest has no task map entry")
	}
	for name, text := range map[string]string{"help": backlogDigestCmd.Long, "task map": entry.Use} {
		for _, phrase := range []string{"town tracker", "claude tracker"} {
			if !strings.Contains(text, phrase) {
				t.Errorf("%s does not contain %q: %s", name, phrase, text)
			}
		}
	}
}
