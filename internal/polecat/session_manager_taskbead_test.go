package polecat

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/rig"
)

// taskBeadTestCountingBeads counts the Show reads a launch's helper makes
// against the fake store behind it.
type taskBeadTestCountingBeads struct {
	beads.Client
	shows int
}

func (c *taskBeadTestCountingBeads) Show(id string) (*beads.Issue, error) {
	c.shows++
	return c.Client.Show(id)
}

// TestSessionManagerTaskBeadPicksTheLaunchWorkBead drives taskBead through each
// branch: the issue the launch validated, a TaskBead read once, a TaskBead that
// cannot be read or is terminal, and neither set.
func TestSessionManagerTaskBeadPicksTheLaunchWorkBead(t *testing.T) {
	t.Parallel()
	// The validated issue carries a title the store does not, so a result that
	// reads the bead again shows as the store's title.
	validated := &beads.Issue{ID: "gt-open", Title: "already read", Status: "open"}
	tests := []struct {
		name         string
		opts         SessionStartOptions
		issue        *beads.Issue
		wantID       string
		wantIssue    bool
		wantTitle    string
		wantShows    int
		wantWarnings int
	}{
		{
			name:      "issue set is returned with no read",
			opts:      SessionStartOptions{Issue: "gt-open"},
			issue:     validated,
			wantID:    "gt-open",
			wantIssue: true,
			wantTitle: "already read",
		},
		{
			name:      "issue set ignores task bead with no read",
			opts:      SessionStartOptions{Issue: "gt-open", TaskBead: "gt-closed"},
			issue:     validated,
			wantID:    "gt-open",
			wantIssue: true,
			wantTitle: "already read",
		},
		{
			name:      "task bead read once",
			opts:      SessionStartOptions{TaskBead: "gt-open"},
			wantID:    "gt-open",
			wantIssue: true,
			wantTitle: "open work",
			wantShows: 1,
		},
		{
			name:         "task bead unreadable gives id with one warning",
			opts:         SessionStartOptions{TaskBead: "gt-missing"},
			wantID:       "gt-missing",
			wantShows:    1,
			wantWarnings: 1,
		},
		{
			name:         "task bead closed gives id with one warning",
			opts:         SessionStartOptions{TaskBead: "gt-closed"},
			wantID:       "gt-closed",
			wantShows:    1,
			wantWarnings: 1,
		},
		{
			name:         "task bead tombstoned gives id with one warning",
			opts:         SessionStartOptions{TaskBead: "gt-tomb"},
			wantID:       "gt-tomb",
			wantShows:    1,
			wantWarnings: 1,
		},
		{
			name: "neither set reads nothing",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := beadsfake.New()
			db.Seed(
				beads.Issue{ID: "gt-open", Title: "open work", Status: "open"},
				beads.Issue{ID: "gt-closed", Title: "closed work", Status: "closed"},
				beads.Issue{ID: "gt-tomb", Title: "tombstoned work", Status: "tombstone"},
			)
			counter := &taskBeadTestCountingBeads{Client: db}
			var warnings []string
			m := newTestSessionManager(&rig.Rig{Name: "gastown", Path: filepath.Join(t.TempDir(), "gastown")})
			m.beadsAt = func(string) beads.Client { return counter }
			m.warn = func(format string, args ...any) {
				warnings = append(warnings, fmt.Sprintf(format, args...))
			}

			gotID, gotIssue := m.taskBead(tc.opts, tc.issue, t.TempDir())

			if gotID != tc.wantID {
				t.Errorf("work bead id = %q, want %q", gotID, tc.wantID)
			}
			if tc.wantIssue {
				if gotIssue == nil {
					t.Fatalf("issue = nil, want the issue titled %q", tc.wantTitle)
				}
				if gotIssue.Title != tc.wantTitle {
					t.Errorf("issue title = %q, want %q", gotIssue.Title, tc.wantTitle)
				}
			} else if gotIssue != nil {
				t.Errorf("issue = %+v, want nil", *gotIssue)
			}
			if counter.shows != tc.wantShows {
				t.Errorf("bead reads = %d, want %d", counter.shows, tc.wantShows)
			}
			if len(warnings) != tc.wantWarnings {
				t.Fatalf("warnings = %q, want %d", warnings, tc.wantWarnings)
			}
			if tc.wantWarnings > 0 && !strings.Contains(warnings[0], tc.opts.TaskBead) {
				t.Errorf("warning %q does not name task bead %q", warnings[0], tc.opts.TaskBead)
			}
		})
	}
}
