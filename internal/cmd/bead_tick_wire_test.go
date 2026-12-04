package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// errNoBeadAccess is what tickWireStore returns for a bead call: the verb must
// not reach a bead in a file-mode seat, so the call is refused as well as failed.
var errNoBeadAccess = errors.New("bead access in a file-mode seat")

// tickWireStore fails the test on any bead read or write. A file-mode tick reaches
// the outbox alone, so each call it records is a bead access the verb must not
// make (gt-jee6se).
type tickWireStore struct {
	beads.Client
	t *testing.T
}

func (s *tickWireStore) Show(id string) (*beads.Issue, error) {
	s.t.Errorf("tick read bead %s in a file-mode seat", id)
	return nil, errNoBeadAccess
}

func (s *tickWireStore) Update(id string, opts beads.UpdateOptions) error {
	s.t.Errorf("tick wrote bead %s in a file-mode seat", id)
	return errNoBeadAccess
}

func (s *tickWireStore) AppendNotes(id, text string) error {
	s.t.Errorf("tick appended a note to bead %s in a file-mode seat", id)
	return errNoBeadAccess
}

func (s *tickWireStore) AddComment(id, text string) error {
	s.t.Errorf("tick added a comment to bead %s in a file-mode seat", id)
	return errNoBeadAccess
}

// A file-mode tick records its box in the outbox result and reads no bead: the
// tickWireStore fails the test if tick calls Show, Update, AppendNotes or
// AddComment, which tick did before it routed a seat to the outbox (gt-jee6se).
func TestNoBeadAccessTickVerbWritesTheOutbox(t *testing.T) {
	t.Parallel()
	v, _, out, _, root := tickSeat(t, "first box", "second box")
	v.client = &tickWireStore{Client: beadsfake.New(), t: t}
	if err := v.tick("gt-own1", "second box"); err != nil {
		t.Fatalf("tick(%q) = %v", "second box", err)
	}
	r := outboxResult(t, root, "gt-own1")
	if r == nil || !reflect.DeepEqual(r.Ticked, []int{1}) {
		t.Fatalf("after a file-mode tick the outbox = %+v, want ticked [1]", r)
	}
	if !strings.Contains(out.String(), "written to the outbox") {
		t.Errorf("output %q does not say the tick went to the outbox", out.String())
	}
}

// A file-mode tick in a seat whose TASK.md names no bead, or cannot be read,
// refuses with the outbox refusal and writes nothing, as the note verb does. Each
// row is one refusal branch of fileOutbox or taskBeadID (gt-jee6se).
func TestNoBeadAccessTickVerbRefusesAnUnreadableSeat(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		task    string
		missing bool
	}{
		"no heading":           {task: "Prose with no task heading.\n"},
		"heading without id":   {task: "# TASK: a task\n"},
		"heading with a space": {task: "# TASK gt own1: a task\n"},
		"TASK.md missing":      {missing: true},
	}
	for name, tc := range cases {
		name, tc := name, tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := newNoteSeat(t, "gt-own1")
			taskPath := filepath.Join(root, seatTaskFilePath)
			if tc.missing {
				if err := os.Remove(taskPath); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(taskPath, []byte(tc.task), 0o644); err != nil {
				t.Fatal(err)
			}
			v, _, _ := seatVerbs(t, root)
			v.client = &tickWireStore{Client: beadsfake.New(), t: t}
			err := v.tick("gt-own1", "a box")
			if err == nil {
				t.Fatal("a tick was accepted in a seat whose TASK.md names no bead")
			}
			if !strings.Contains(err.Error(), "not writing the outbox") || !strings.Contains(err.Error(), "TASK.md") {
				t.Errorf("error %q is not the outbox refusal naming TASK.md", err)
			}
			if notes := outboxNotes(t, root); notes != nil {
				t.Errorf("the outbox holds %q after a refused tick", notes)
			}
			if r := outboxResult(t, root, "gt-own1"); r != nil {
				t.Errorf("the outbox result %+v was written by a refused tick", r)
			}
		})
	}
}
