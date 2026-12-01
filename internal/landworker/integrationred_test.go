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
	for _, tc := range []struct {
		name   string
		log    func(context.Context, PostLand) (string, error)
		titles []string
	}{
		{"two fails", func(context.Context, PostLand) (string, error) {
			return "landed-test: FAIL a TestA\nlanded-test: FAIL b TestB\n", nil
		}, []string{"post-land integration red: gastown a TestA", "post-land integration red: gastown b TestB"}},
		{"nil log", nil, []string{"post-land integration red: gastown (no test named)"}},
		{"failing log", func(context.Context, PostLand) (string, error) {
			return "", errors.New("open log: permission denied")
		}, []string{"post-land integration red: gastown (no test named)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bd := &integrationRedTestBeads{Fake: beadsfake.New()}
			r := &IntegrationRed{Rig: "gastown", Beads: bd, Log: tc.log}
			r.Red(context.Background(), "integration", PostLand{BeadID: "gt-land1", Commit: "c0ffee"}, PostLandResult{ExitCode: 1})
			open, err := bd.List(beads.ListOptions{Status: "open", Label: LabelPostLandIntegrationRed, Priority: -1})
			var got []string
			for _, is := range open {
				got = append(got, is.Title)
				if !strings.Contains(is.Description, "commit c0ffee") || !strings.Contains(is.Description, "landed by gt-land1") {
					t.Fatalf("bead %q description %q; want the landed commit and bead", is.Title, is.Description)
				}
			}
			slices.Sort(got)
			slices.Sort(tc.titles)
			if err != nil || !slices.Equal(got, tc.titles) {
				t.Fatalf("open %q, err %v; want %q", got, err, tc.titles)
			}
			if reds, err := bd.List(beads.ListOptions{Status: "open", Label: LabelRedMain, Priority: -1}); err != nil || len(reds) != 0 {
				t.Fatalf("red-main beads %v, err %v; want nothing reverted", reds, err)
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
