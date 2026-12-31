package landworker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// integrationRedTestBeads is the package's beads fake with one failing op.
type integrationRedTestBeads struct {
	*beadsfake.Fake
	failOn   string // "list", "create", "comment", "show" or "update"
	metadata string // when set, Show returns the bead with these bytes as its metadata
	updates  int    // the number of Update calls
}

func (b *integrationRedTestBeads) List(o beads.ListOptions) ([]*beads.Issue, error) {
	if b.failOn == "list" {
		return nil, errors.New("list failed")
	}
	return b.Fake.List(o)
}
func (b *integrationRedTestBeads) Create(o beads.CreateOptions) (*beads.Issue, error) {
	if b.failOn == "create" {
		b.failOn = ""
		return nil, errors.New("create failed")
	}
	return b.Fake.Create(o)
}
func (b *integrationRedTestBeads) AddComment(id, text string) error {
	if b.failOn == "comment" {
		b.failOn = ""
		return errors.New("comment failed")
	}
	return b.Fake.AddComment(id, text)
}
func (b *integrationRedTestBeads) Show(id string) (*beads.Issue, error) {
	if b.failOn == "show" {
		return nil, errors.New("show failed")
	}
	is, err := b.Fake.Show(id)
	if is != nil && b.metadata != "" {
		cp := *is
		cp.Metadata = []byte(b.metadata)
		is = &cp
	}
	return is, err
}
func (b *integrationRedTestBeads) Update(id string, o beads.UpdateOptions) error {
	b.updates++
	if b.failOn == "update" {
		return errors.New("update failed")
	}
	return b.Fake.Update(id, o)
}

func TestIntegrationRedFilesOrComments(t *testing.T) {
	t.Parallel()
	bd := &integrationRedTestBeads{Fake: beadsfake.New()}
	r := &IntegrationRed{Rig: "gastown", Beads: bd}
	fs := []IntegrationFinding{{"red a", "commit c1: a failed"}, {"red b", "commit c1: b failed"}}
	r.File(PostLand{BeadID: "gt-land1", Commit: "c1"}, fs)
	first, err := bd.List(beads.ListOptions{Status: "open", Label: LabelPostLandIntegrationRed, Priority: -1})
	if err != nil || len(first) != 2 {
		t.Fatalf("open %v, err %v; want one bead per finding", first, err)
	}
	r.File(PostLand{BeadID: "gt-land2", Commit: "c2"}, fs)
	if again, err := bd.List(beads.ListOptions{Status: "open", Label: LabelPostLandIntegrationRed, Priority: -1}); err != nil || len(again) != 2 {
		t.Fatalf("open %v, err %v; want the open titles commented, not filed twice", again, err)
	}
	for _, is := range first {
		cs, err := bd.Comments(is.ID)
		if err != nil || len(cs) != 1 || !strings.Contains(cs[0].Text, "gt-land2") || !strings.Contains(cs[0].Text, "commit c1:") {
			t.Fatalf("comments on %q: %v, err %v; want the second landing and the detail", is.Title, cs, err)
		}
		if is.Priority != 1 || !slices.Contains(is.Labels, LabelPostLandIntegrationRed) || slices.Contains(is.Labels, LabelRedMain) ||
			!slices.Contains([]string{fs[0].Title, fs[1].Title}, is.Title) || !strings.Contains(is.Description, "gt-land1") ||
			!(strings.Contains(is.Description, fs[0].Detail) || strings.Contains(is.Description, fs[1].Detail)) {
			t.Fatalf("bead %+v; want P1, its finding, the label and the landing", is)
		}
	}
}

func TestIntegrationRedRedReadsLog(t *testing.T) {
	t.Parallel()
	const prefix = "post-land integration red: gastown "
	for _, tc := range []struct {
		name   string
		log    func(context.Context, PostLand) (string, error)
		pre    []string // open before the red run, by title after prefix
		titles []string
		closed []string
	}{
		{"two fails", func(context.Context, PostLand) (string, error) {
			return "landed-test: FAIL a TestA\nlanded-test: FAIL b TestB\n", nil
		}, nil, []string{"post-land integration red: gastown a TestA", "post-land integration red: gastown b TestB"}, nil},
		{"nil log", nil, nil, []string{"post-land integration red: gastown (no test named)"}, nil},
		{"failing log", func(context.Context, PostLand) (string, error) {
			return "", errors.New("open log: permission denied")
		}, nil, []string{"post-land integration red: gastown (no test named)"}, nil},
		{"one fail files, one pass closes", func(context.Context, PostLand) (string, error) {
			return "landed-test: FAIL a TestA\nlanded-test: PASS b TestB\n", nil
		}, []string{"b TestB"}, []string{"post-land integration red: gastown a TestA"}, []string{"post-land integration red: gastown b TestB"}},
		{"unreadable log closes nothing", func(context.Context, PostLand) (string, error) {
			return "landed-test: PASS b TestB\n", errors.New("open log: connection reset") // a partial log must not be trusted
		}, []string{"b TestB"}, []string{prefix + "(no test named)", prefix + "b TestB"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bd := &integrationRedTestBeads{Fake: beadsfake.New()}
			for _, key := range tc.pre {
				if _, err := bd.Create(beads.CreateOptions{Title: prefix + key, Labels: []string{LabelPostLandIntegrationRed}, Priority: 1}); err != nil {
					t.Fatalf("pre-create %q: %v", key, err)
				}
			}
			r := &IntegrationRed{Rig: "gastown", Beads: bd, Log: tc.log}
			r.Red(context.Background(), "integration", PostLand{BeadID: "gt-land1", Commit: "c0ffee"}, PostLandResult{ExitCode: 1})
			open, err := bd.List(beads.ListOptions{Status: "open", Label: LabelPostLandIntegrationRed, Priority: -1})
			var got []string
			for _, is := range open {
				got = append(got, is.Title)
				if !slices.Contains(tc.pre, strings.TrimPrefix(is.Title, prefix)) &&
					(!strings.Contains(is.Description, "commit c0ffee") || !strings.Contains(is.Description, "landed by gt-land1")) {
					t.Fatalf("bead %q description %q; want the landed commit and bead", is.Title, is.Description)
				}
			}
			all, err := bd.Fake.List(beads.ListOptions{Status: "all", Label: LabelPostLandIntegrationRed, Priority: -1})
			var closed []string
			for _, is := range all {
				if is.Status == "closed" {
					closed = append(closed, is.Title)
				}
			}
			slices.Sort(got)
			slices.Sort(tc.titles)
			slices.Sort(closed)
			slices.Sort(tc.closed)
			if err != nil || !slices.Equal(got, tc.titles) || !slices.Equal(closed, tc.closed) {
				t.Fatalf("open %q, closed %q, err %v; want %q and %q", got, closed, err, tc.titles, tc.closed)
			}
			if reds, err := bd.List(beads.ListOptions{Status: "open", Label: LabelRedMain, Priority: -1}); err != nil || len(reds) != 0 {
				t.Fatalf("red-main beads %v, err %v; want nothing reverted", reds, err)
			}
		})
	}
}

func TestIntegrationRedGreenClosesPassed(t *testing.T) {
	t.Parallel()
	const prefix = "post-land integration red: gastown "
	for _, tc := range []struct {
		name   string
		nilLog bool
		log    string
		logErr error
		failOn string
		closed []string
		logHas string
	}{
		{"pass closes one; skip, other package and no-test close nothing", false,
			"landed-test: PASS pkgA TestOne\nlanded-test: SKIP pkgB TestTwo\nlanded-test: PASS pkgC TestOne\n", nil, "", []string{"pkgA TestOne:true"}, ""},
		{"empty log closes none", false, "", nil, "", nil, "no test outcome"},
		{"no integration test changed closes none", false, "no integration test changed", nil, "", nil, "no test outcome"},
		{"nil log", true, "", nil, "", nil, "reading"},
		{"unreadable log", false, "", errors.New("open log: permission denied"), "", nil, "reading"},
		{"unparsable log", false, "landed-test: PASS\n", nil, "", nil, "parsing"},
		{"failed list", false, "landed-test: PASS pkgA TestOne\n", nil, "list", nil, "listing"},
		{"failed close", false, "landed-test: PASS pkgA TestOne\n", nil, "close", nil, "closing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bd := &integrationRedTestBeads{Fake: beadsfake.New(), failOn: tc.failOn}
			for _, key := range []string{"pkgA TestOne", "pkgB TestTwo", "(no test named)"} {
				opts := beads.CreateOptions{Title: prefix + key, Labels: []string{LabelPostLandIntegrationRed}}
				if tc.failOn == "close" {
					opts.Assignee = "someone-else" // a bead assigned to another actor refuses the fake's close
				}
				if _, err := bd.Create(opts); err != nil {
					t.Fatalf("create %q: %v", key, err)
				}
			}
			var logs []string
			r := &IntegrationRed{Rig: "gastown", Beads: bd, Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}
			if !tc.nilLog {
				r.Log = func(context.Context, PostLand) (string, error) { return tc.log, tc.logErr }
			}
			r.Green(context.Background(), "integration", PostLand{BeadID: "gt-land2", Commit: "c2"}, PostLandResult{})
			if tc.logHas != "" && !strings.Contains(strings.Join(logs, "\n"), tc.logHas) {
				t.Fatalf("logs %q; want %q", logs, tc.logHas)
			}
			all, err := bd.Fake.List(beads.ListOptions{Status: "all", Label: LabelPostLandIntegrationRed, Priority: -1})
			var closed []string
			for _, is := range all {
				if is.Status == "closed" {
					closed = append(closed, strings.TrimPrefix(is.Title, prefix)+":"+fmt.Sprint(strings.Contains(is.CloseReason, "c2")))
				}
			}
			if err != nil || !slices.Equal(closed, tc.closed) {
				t.Fatalf("closed %q, err %v; want %q", closed, err, tc.closed)
			}
		})
	}
}

func TestIntegrationRedFailedCallsAreLogged(t *testing.T) {
	t.Parallel()
	a := IntegrationFinding{"red a", "commit c1: a failed"}
	b := IntegrationFinding{"red b", "commit c1: b failed"}
	for _, tc := range []struct {
		failOn string
		want   int
		logHas string
	}{
		{"list", 2, "listing open"},
		{"create", 1, a.Title},
		{"comment", 2, a.Title},
	} {
		t.Run(tc.failOn, func(t *testing.T) {
			t.Parallel()
			bd := &integrationRedTestBeads{Fake: beadsfake.New(), failOn: tc.failOn}
			var logs []string
			r := &IntegrationRed{Rig: "gastown", Beads: bd, Logf: func(f string, args ...any) { logs = append(logs, fmt.Sprintf(f, args...)) }}
			if tc.failOn == "comment" {
				r.File(PostLand{BeadID: "gt-land1", Commit: "c1"}, []IntegrationFinding{a}) // a is open, so the next call comments on it
			}
			r.File(PostLand{BeadID: "gt-land1", Commit: "c1"}, []IntegrationFinding{a, b})
			bd.failOn = ""
			if is, err := bd.List(beads.ListOptions{Status: "open", Label: LabelPostLandIntegrationRed, Priority: -1}); err != nil || len(is) != tc.want || !strings.Contains(strings.Join(logs, "\n"), tc.logHas) {
				t.Fatalf("open %v, err %v, logs %q; want %d filed and %q logged", is, err, logs, tc.want, tc.logHas)
			}
		})
	}
}

// createFailsByTitle is the beads fake whose Create fails for each title in fail, with that title's error.
type createFailsByTitle struct {
	*beadsfake.Fake
	fail map[string]error
}

func (b createFailsByTitle) Create(o beads.CreateOptions) (*beads.Issue, error) {
	if err := b.fail[o.Title]; err != nil {
		return nil, err
	}
	return b.Fake.Create(o)
}

// TestIntegrationRedFileReturnsEveryWriteError: File returns the error of every failed write, and nil when every write lands.
func TestIntegrationRedFileReturnsEveryWriteError(t *testing.T) {
	t.Parallel()
	errA := errors.New("disk full for red a")
	errB := errors.New("disk full for red b")
	a := IntegrationFinding{"red a", "commit c1: a failed"}
	b := IntegrationFinding{"red b", "commit c1: b failed"}
	r := &IntegrationRed{Rig: "gastown", Beads: createFailsByTitle{beadsfake.New(), map[string]error{"red a": errA, "red b": errB}}}
	err := r.File(PostLand{BeadID: "gt-land1", Commit: "c1"}, []IntegrationFinding{a, b})
	if !errors.Is(err, errA) || !errors.Is(err, errB) {
		t.Fatalf("File returned %v; want both failed creates joined", err)
	}
	ok := &IntegrationRed{Rig: "gastown", Beads: beadsfake.New()}
	if err := ok.File(PostLand{BeadID: "gt-land1", Commit: "c1"}, []IntegrationFinding{a, b}); err != nil {
		t.Fatalf("File with every write landing returned %v; want nil", err)
	}
}

// TestIntegrationRedGreenClosesOnlyCoveredRed: a pass closes a bead whose red
// commit it contains; any other keeps the bead open, with one logged line naming it.
func TestIntegrationRedGreenClosesOnlyCoveredRed(t *testing.T) {
	t.Parallel()
	contains := func(a, d string) (bool, error) { return a == "red1" && d == "c2", nil }
	none := func(string, string) (bool, error) { return false, nil }
	failing := func(string, string) (bool, error) { return false, errors.New("git failed") }
	for _, tc := range []struct {
		name       string
		red        string // the bead's red_commit, "" for none
		isAncestor func(a, d string) (bool, error)
		failOn     string
		closed     bool
		logHas     string // in the line logged about an open bead
	}{
		{name: "no red commit closes", isAncestor: none, closed: true},
		{name: "nil IsAncestor closes", red: "red1", closed: true},
		{name: "red commit contained closes", red: "red1", isAncestor: contains, closed: true},
		{name: "red commit not contained stays open", red: "red1", isAncestor: none, logHas: "red1, which c2 does not contain"},
		{name: "ancestry error stays open", red: "red1", isAncestor: failing, logHas: "git failed"},
		{name: "failed show stays open", red: "red1", isAncestor: contains, failOn: "show", logHas: "show failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bd := &integrationRedTestBeads{Fake: beadsfake.New()}
			is, err := bd.Create(beads.CreateOptions{Title: "post-land integration red: gastown pkgA TestOne", Labels: []string{LabelPostLandIntegrationRed}, Priority: 1})
			if err != nil {
				t.Fatal(err)
			}
			if tc.red != "" {
				if err := bd.Update(is.ID, beads.UpdateOptions{SetMetadata: []string{redCommitKey + "=" + tc.red}}); err != nil {
					t.Fatal(err)
				}
			}
			bd.failOn = tc.failOn
			var logs []string
			r := &IntegrationRed{Rig: "gastown", Beads: bd, IsAncestor: tc.isAncestor,
				Log:  func(context.Context, PostLand) (string, error) { return "landed-test: PASS pkgA TestOne\n", nil },
				Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}
			r.Green(context.Background(), "integration", PostLand{BeadID: "gt-land2", Commit: "c2"}, PostLandResult{})
			got, err := bd.Fake.Show(is.ID)
			if err != nil || (got.Status == "closed") != tc.closed {
				t.Fatalf("bead %s %+v, err %v; want closed %v", is.ID, got, err, tc.closed)
			}
			var kept []string
			for _, l := range logs {
				if strings.Contains(l, is.ID) {
					kept = append(kept, l)
				}
			}
			if tc.closed && len(kept) != 0 || !tc.closed && (len(kept) != 1 || !strings.Contains(kept[0], tc.logHas)) {
				t.Fatalf("logs %q for %s; want closed %v, and one line with %q when open", kept, is.ID, tc.closed, tc.logHas)
			}
		})
	}
}

// TestIntegrationRedFileRecordsRedCommit: File records the commit a bead is red at,
// on a create and on a comment; it keeps a stored commit the new red descends from,
// and writes when the ancestry cannot be read.
func TestIntegrationRedFileRecordsRedCommit(t *testing.T) {
	t.Parallel()
	a := IntegrationFinding{"red a", "commit c1: a failed"}
	none := func(string, string) (bool, error) { return false, nil }
	c1Before := func(x, y string) (bool, error) { return x == "c1" && y == "c2", nil }
	unreadable := func(string, string) (bool, error) { return false, errors.New("git failed") }
	for _, tc := range []struct {
		name       string
		reds       []string // the commits filed, in order
		isAncestor func(a, d string) (bool, error)
		want       string   // the red commit the one bead holds
		logHas     []string // substrings one logged line must all contain, when set
	}{
		{"create", []string{"c1"}, nil, "c1", nil},
		{"comment moves to a newer commit", []string{"c1", "c2"}, none, "c2", nil},
		{"late red of an ancestor keeps the mark", []string{"c2", "c1"}, c1Before, "c2", nil},
		{"unreadable ancestry writes", []string{"c2", "c1"}, unreadable, "c1", []string{"git failed", "recording c1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bd := &integrationRedTestBeads{Fake: beadsfake.New()}
			var logs []string
			r := &IntegrationRed{Rig: "gastown", Beads: bd, IsAncestor: tc.isAncestor,
				Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}
			for _, c := range tc.reds {
				if err := r.File(PostLand{BeadID: "gt-land-" + c, Commit: c}, []IntegrationFinding{a}); err != nil {
					t.Fatal(err)
				}
			}
			open, err := bd.List(beads.ListOptions{Status: "open", Label: LabelPostLandIntegrationRed, Priority: -1})
			if err != nil || len(open) != 1 {
				t.Fatalf("open %v, err %v; want the one bead, filed once", open, err)
			}
			is, err := bd.Show(open[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := redCommit(is); err != nil || got != tc.want {
				t.Fatalf("red_commit %q, err %v; want %q", got, err, tc.want)
			}
			if tc.logHas != nil && !slices.ContainsFunc(logs, func(l string) bool {
				for _, s := range tc.logHas {
					if !strings.Contains(l, s) {
						return false
					}
				}
				return true
			}) {
				t.Fatalf("logs %q; want one line with all of %q", logs, tc.logHas)
			}
		})
	}
}

// TestIntegrationRedFileReturnsAFailedRedCommitWrite: a failed read or write of the
// red commit is joined into File's error.
func TestIntegrationRedFileReturnsAFailedRedCommitWrite(t *testing.T) {
	t.Parallel()
	for _, failOn := range []string{"show", "update"} {
		r := &IntegrationRed{Rig: "gastown", Beads: &integrationRedTestBeads{Fake: beadsfake.New(), failOn: failOn}}
		if err := r.File(PostLand{BeadID: "gt-land1", Commit: "c1"}, []IntegrationFinding{{"red a", "commit c1: a failed"}}); err == nil || !strings.Contains(err.Error(), failOn+" failed") {
			t.Fatalf("File with %s failing returned %v", failOn, err)
		}
	}
}

// TestIntegrationRedFileReturnsAnUnreadableRedCommit: a stored mark that is not a
// string fails File, naming red_commit and the bead, and writes nothing.
func TestIntegrationRedFileReturnsAnUnreadableRedCommit(t *testing.T) {
	t.Parallel()
	bd := &integrationRedTestBeads{Fake: beadsfake.New()}
	is, err := bd.Create(beads.CreateOptions{Title: "red a", Labels: []string{LabelPostLandIntegrationRed}, Priority: 1})
	if err != nil {
		t.Fatal(err)
	}
	bd.metadata = `{"red_commit":3}`
	r := &IntegrationRed{Rig: "gastown", Beads: bd}
	err = r.File(PostLand{BeadID: "gt-land1", Commit: "c1"}, []IntegrationFinding{{"red a", "commit c1: a failed"}})
	if err == nil || !strings.Contains(err.Error(), "red_commit") || !strings.Contains(err.Error(), is.ID) {
		t.Fatalf("File returned %v; want an error naming red_commit and %s", err, is.ID)
	}
	if bd.updates != 0 {
		t.Fatalf("File called Update %d times; want none for an unreadable mark", bd.updates)
	}
}

// TestRedCommitReadsOnlyAString: metadata that is not an object, or a red_commit
// that is not a string, is an error, never an absent mark.
func TestRedCommitReadsOnlyAString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		meta, want string
		wantErr    bool
	}{
		{"", "", false},
		{`{"other":"x"}`, "", false},
		{`{"red_commit":"c1"}`, "c1", false},
		{`["c1"]`, "", true},
		{`{"red_commit":3}`, "", true},
	} {
		got, err := redCommit(&beads.Issue{ID: "gt-x", Metadata: []byte(tc.meta)})
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Fatalf("redCommit(%s) = %q, err %v; want %q, error %v", tc.meta, got, err, tc.want, tc.wantErr)
		}
	}
}
