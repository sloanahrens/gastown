package cmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// seatTailCounter counts the calls that touch gt-blocked.
type seatTailCounter struct {
	beads.Client
	calls int
}

func (c *seatTailCounter) Show(id string) (*beads.Issue, error) {
	c.count(id)
	return c.Client.Show(id)
}

func (c *seatTailCounter) AppendNotes(id, note string) error {
	c.count(id)
	return c.Client.AppendNotes(id, note)
}

func (c *seatTailCounter) AddComment(id, text string) error {
	c.count(id)
	return c.Client.AddComment(id, text)
}

func (c *seatTailCounter) count(id string) {
	if id == "gt-blocked" {
		c.calls++
	}
}

// TestDoneBeadTail: a file-mode seat's DEFERRED and ESCALATED exits touch no
// bead and purge nothing, yet record the turn's end; a host session still does both.
func TestDoneBeadTail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seat bool
		exit string
	}{
		{"seat deferred", true, done.ExitDeferred},
		{"seat escalated", true, done.ExitEscalated},
		{"host deferred", false, done.ExitDeferred},
		{"host escalated", false, done.ExitEscalated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := escalatedTown(t)
			db := beadsfake.New(beadsfake.WithPrefix("gt"))
			seedEscalatedBead(db)
			counted := &seatTailCounter{Client: db}
			cwd := filepath.Join(townRoot, "gastown")
			if tc.seat {
				_, cwd = newDoneFileSeat(t, taskfile.ModeFiles)
			}
			purges := 0
			env := submittedSpanEnv(counted)
			env.purge = func(string, string) { purges++ }
			if _, err := updateAgentStateOnDoneIn(env, cwd, townRoot, tc.exit, "gt-blocked", beads.AgentFieldUpdates{}); err != nil {
				t.Fatalf("gt done %s: %v", tc.exit, err)
			}
			if rec := readDoneIntent(t, townRoot); rec.ExitType != tc.exit {
				t.Errorf("intent record exit = %q, want %q", rec.ExitType, tc.exit)
			}
			got, err := db.Show("gt-blocked")
			if err != nil {
				t.Fatalf("show gt-blocked: %v", err)
			}
			hasNote := strings.Contains(got.Notes, "TURN END")
			if tc.seat && (counted.calls != 0 || purges != 0 || hasNote) {
				t.Errorf("seat calls = %d, purges = %d, TURN END = %t; want 0, 0, false", counted.calls, purges, hasNote)
			}
			if !tc.seat && (counted.calls == 0 || purges == 0 || !hasNote) {
				t.Errorf("host calls = %d, purges = %d, TURN END = %t; want a call, a purge and the note", counted.calls, purges, hasNote)
			}
		})
	}
}
