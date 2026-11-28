package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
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
	}, backlogTestNow)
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
