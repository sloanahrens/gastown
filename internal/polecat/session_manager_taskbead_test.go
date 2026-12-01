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
			name:         "task bead unreadable gives no id with one warning",
			opts:         SessionStartOptions{TaskBead: "gt-missing"},
			wantID:       "",
			wantShows:    1,
			wantWarnings: 1,
		},
		{
			name:         "task bead closed gives no id with one warning",
			opts:         SessionStartOptions{TaskBead: "gt-closed"},
			wantID:       "",
			wantShows:    1,
			wantWarnings: 1,
		},
		{
			name:         "task bead tombstoned gives no id with one warning",
			opts:         SessionStartOptions{TaskBead: "gt-tomb"},
			wantID:       "",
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

// taskBeadTestShownBeads records the id of every Show a launch makes against
// the bead store behind it.
type taskBeadTestShownBeads struct {
	beads.Client
	shown []string
}

func (c *taskBeadTestShownBeads) Show(id string) (*beads.Issue, error) {
	c.shown = append(c.shown, id)
	return c.Client.Show(id)
}

// TestLaunchTaskBeadSandboxWorkBead starts a sandbox seat from a TaskBead alone
// and checks the SpawnSpec Prepare receives: the work bead is named only when
// the bead was read and is usable, and the task file carries its title. A bead
// the seat cannot use does not fail the launch.
func TestLaunchTaskBeadSandboxWorkBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		taskBead     string
		wantWorkBead string
		wantTitle    string // in the task file; empty when the seat gets none
	}{
		{
			name:         "usable task bead names the work bead and builds the task file",
			taskBead:     "gt-open",
			wantWorkBead: "gt-open",
			wantTitle:    "open work",
		},
		{name: "unreadable task bead names no work bead and no task file", taskBead: "gt-missing"},
		{name: "closed task bead names no work bead and no task file", taskBead: "gt-closed"},
		{name: "tombstoned task bead names no work bead and no task file", taskBead: "gt-tomb"},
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
			b, err := launchOnSandboxWith(t, "http://forgejo:3000/owner/gastown.git", "host.docker.internal", SessionStartOptions{TaskBead: tc.taskBead}, db)
			if err == nil || !strings.Contains(err.Error(), "stop after prepare") {
				t.Fatalf("launch = %v, want the backend's stop error: a task bead the seat cannot use must not fail the launch", err)
			}
			if b.got == nil {
				t.Fatal("Prepare was never called, so no SpawnSpec was built")
			}
			if b.got.WorkBeadID != tc.wantWorkBead {
				t.Errorf("SpawnSpec.WorkBeadID = %q, want %q", b.got.WorkBeadID, tc.wantWorkBead)
			}
			if tc.wantTitle == "" {
				if len(b.got.TaskFile) != 0 {
					t.Errorf("SpawnSpec.TaskFile = %q, want no task file", b.got.TaskFile)
				}
				return
			}
			if !strings.Contains(string(b.got.TaskFile), tc.wantTitle) {
				t.Errorf("SpawnSpec.TaskFile = %q, want the task bead's title %q", b.got.TaskFile, tc.wantTitle)
			}
		})
	}
}

// TestLaunchHostTmuxReadsNoTaskBead: a host tmux start never reads its TaskBead.
// Reaching session creation shows the launch got past where a sandbox reads it.
func TestLaunchHostTmuxReadsNoTaskBead(t *testing.T) {
	t.Parallel()
	_, rigPath, workDir, w := launchTown(t)
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-open", Title: "open work", Status: "open"})
	reads := &taskBeadTestShownBeads{Client: db}
	created := false
	m := &SessionManager{
		tmux: recordingCreateTmux{newFakeSessionTmux(), &created},
		rig:  &rig.Rig{Name: "gastown", Path: rigPath},
		gits: w.opener(),
	}
	m.beadsAt = func(string) beads.Client { return reads }

	err := m.launch("Toast", m.SessionName("Toast"), SessionStartOptions{WorkDir: workDir, TaskBead: "gt-open"})
	if !created {
		t.Fatalf("launch = %v; the session was never created, so the read is not shown to be skipped", err)
	}
	for _, id := range reads.shown {
		if id == "gt-open" {
			t.Errorf("host tmux launch read task bead %q, want no read", id)
		}
	}
}
