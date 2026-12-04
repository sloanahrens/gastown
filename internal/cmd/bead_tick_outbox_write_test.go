package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// tickSeat stages a file-mode seat gt-own1 whose TASK.md carries boxes and
// returns the verbs, the store, the output, the seat and the seat root.
func tickSeat(t *testing.T, boxes ...string) (*beadVerbs, *callingStore, *bytes.Buffer, *seatOutbox, string) {
	t.Helper()
	root := newNoteSeat(t, "gt-own1")
	parsed := make([]taskfile.Box, len(boxes))
	for i, box := range boxes {
		parsed[i] = taskfile.Box{Text: box}
	}
	task := taskfile.Assemble(taskfile.Input{BeadID: "gt-own1", Title: "a task", Boxes: parsed})
	if err := os.WriteFile(filepath.Join(root, seatTaskFilePath), []byte(task), 0o644); err != nil {
		t.Fatal(err)
	}
	v, store, out := seatVerbs(t, root)
	seat, err := v.fileOutbox()
	if err != nil {
		t.Fatal(err)
	}
	if seat == nil {
		t.Fatal("the staged seat is not in file mode")
	}
	return v, store, out, seat, root
}

// A tick records the box in the outbox result.json and keeps one ascending
// list; a repeat writes nothing (gt-2cun08).
func TestNoBeadAccessTickToOutboxWritesAndKeeps(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		ticks []string
		want  []int
		out   string
	}{
		{"the first tick on a seat with no result and no notes starts a deferred result", []string{"second box"}, []int{1}, "Ticked"},
		{"a second tick keeps the first, ascending", []string{"second box", "first box"}, []int{0, 1}, "Ticked"},
		{"a repeat writes nothing", []string{"second box", "first box", "first box"}, []int{0, 1}, "already has"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			v, store, out, seat, root := tickSeat(t, "first box", "second box")
			for _, box := range c.ticks {
				if err := v.tickToOutbox(seat, "gt-own1", box); err != nil {
					t.Fatalf("tick %q = %v", box, err)
				}
			}
			r := outboxResult(t, root, "gt-own1")
			if r == nil || !reflect.DeepEqual(r.Ticked, c.want) {
				t.Fatalf("after ticking %v the outbox = %+v, want ticked %v", c.ticks, r, c.want)
			}
			if r.Status != outbox.StatusDeferred {
				t.Errorf("status = %q, want the deferred result an unfinished run writes", r.Status)
			}
			if notes := outboxNotes(t, root); notes != nil {
				t.Errorf("a tick wrote notes %q", notes)
			}
			if !strings.Contains(out.String(), c.out) {
				t.Errorf("output %q does not name %q", out.String(), c.out)
			}
			if len(store.calls) != 0 {
				t.Errorf("the bead store was written in file mode: %v", store.calls)
			}
		})
	}
}

// Another bead, a box TASK.md does not carry, an unreadable or unparsable
// TASK.md and an outbox the tick cannot use each refuse and change no result
// (gt-2cun08).
func TestNoBeadAccessTickToOutboxRefuses(t *testing.T) {
	t.Parallel()
	const invalid = `{"bead_id":"gt-other","status":"done"}`
	cases := map[string]struct {
		bead, box, previous string
		arrange             func(t *testing.T, root string)
		want                []string
	}{
		"another bead":         {"gt-other", "first box", "", nil, []string{"only its own bead", "gt-own1"}},
		"a box not in TASK.md": {"gt-own1", "no such box", "", nil, []string{"acceptance box", "first box"}},
		"an unreadable TASK.md": {"gt-own1", "first box", "", func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, seatTaskFilePath)); err != nil {
				t.Fatal(err)
			}
		}, []string{"TASK.md"}},
		"a TASK.md whose boxes do not parse": {"gt-own1", "first box", "", func(t *testing.T, root string) {
			broken := "# TASK gt-own1: a task\n\n## Acceptance\n\nnot a box\n"
			if err := os.WriteFile(filepath.Join(root, seatTaskFilePath), []byte(broken), 0o644); err != nil {
				t.Fatal(err)
			}
		}, []string{"TASK.md", "boxes cannot be read"}},
		"unreadable notes": {"gt-own1", "first box", "", func(t *testing.T, root string) {
			if err := os.MkdirAll(filepath.Join(root, outbox.Dir, outbox.NotesFile), 0o755); err != nil {
				t.Fatal(err)
			}
		}, []string{"notes cannot be read"}},
		"unreadable result": {"gt-own1", "first box", "", func(t *testing.T, root string) {
			if err := os.MkdirAll(filepath.Join(root, outbox.Dir, outbox.ResultFile), 0o755); err != nil {
				t.Fatal(err)
			}
		}, []string{"result cannot be read"}},
		"a result that does not validate": {"gt-own1", "first box", invalid, nil, []string{"does not validate"}},
	}
	for name, c := range cases {
		name, c := name, c
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v, store, _, seat, root := tickSeat(t, "first box", "second box")
			if c.previous != "" {
				writeOutboxResult(t, root, c.previous)
			}
			if c.arrange != nil {
				c.arrange(t, root)
			}
			err := v.tickToOutbox(seat, c.bead, c.box)
			if err == nil {
				t.Fatal("the tick was accepted")
			}
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
			path := filepath.Join(root, outbox.Dir, outbox.ResultFile)
			if c.previous == "" {
				if info, statErr := os.Stat(path); statErr == nil && info.Mode().IsRegular() {
					t.Errorf("a refused tick wrote the outbox result %s", path)
				}
			} else if got, readErr := os.ReadFile(path); readErr != nil || string(got) != c.previous {
				t.Errorf("result.json = %q (read error %v) after a refused tick, want the previous %q", got, readErr, c.previous)
			}
			if len(store.calls) != 0 {
				t.Errorf("the bead store was written for a refused tick: %v", store.calls)
			}
		})
	}
}

// A result.json that replaced its acceptance block moves the tick index onto
// that block: "the second box" sits at TASK.md index 1 but at replacement index
// 0, and the tick records 0, the index untickedBoxes reads back (gt-mo8pp0).
func TestNoBeadAccessTickToOutboxReadsTheReplacementBlock(t *testing.T) {
	t.Parallel()
	const previous = `{"bead_id":"gt-own1","status":"deferred","acceptance":"## Acceptance\n- [ ] the second box\n- [ ] a replacement-only box"}`
	v, store, _, seat, root := tickSeat(t, "first box", "the second box")
	writeOutboxResult(t, root, previous)
	if err := v.tickToOutbox(seat, "gt-own1", "the second box"); err != nil {
		t.Fatalf("tick = %v", err)
	}
	r := outboxResult(t, root, "gt-own1")
	if r == nil || !reflect.DeepEqual(r.Ticked, []int{0}) {
		t.Fatalf("the outbox = %+v, want ticked [0] in the replacement block", r)
	}
	if len(store.calls) != 0 {
		t.Errorf("the bead store was written in file mode: %v", store.calls)
	}
}

// A tick whose write fails at the rename keeps the result.json it started with,
// so a killed seat never leaves the outbox half-written (gt-mo8pp0).
func TestNoBeadAccessTickToOutboxFailedWriteKeepsThePreviousResult(t *testing.T) {
	t.Parallel()
	const previous = `{"bead_id":"gt-own1","status":"deferred","ticked_boxes":[0]}`
	v, store, _, seat, root := tickSeat(t, "first box", "second box")
	path := writeOutboxResult(t, root, previous)
	v.outboxFS = failingOutboxFS{renameErr: errors.New("the seat was killed mid-write")}
	if err := v.tickToOutbox(seat, "gt-own1", "second box"); err == nil {
		t.Fatal("a tick whose rename failed reported success")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != previous {
		t.Errorf("result.json = %q (read error %v) after a failed tick, want the previous %q", got, err, previous)
	}
	if len(store.calls) != 0 {
		t.Errorf("the bead store was written for a failed tick: %v", store.calls)
	}
}
