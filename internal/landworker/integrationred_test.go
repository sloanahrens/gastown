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
	failOn string // "list", "create" or "comment"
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
