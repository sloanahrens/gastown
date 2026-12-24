package scorecard

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// warnLines returns a warn seam that appends each line it is given, formatted,
// to lines. A test reads the warnings through it instead of swapping os.Stderr.
func warnLines(lines *[]string) func(format string, args ...any) {
	return func(format string, args ...any) {
		*lines = append(*lines, fmt.Sprintf(format, args...))
	}
}

// goneShowBeads answers Show one id at a time and fails any batch that names a
// bead the store no longer holds with beads.ErrNotFound, as bd fails a show
// whose line holds a missing id.
type goneShowBeads struct {
	issues  map[string]*beads.Issue
	gone    map[string]bool
	shows   []string
	batches [][]string
}

func (g *goneShowBeads) Show(id string) (*beads.Issue, error) {
	g.shows = append(g.shows, id)
	if issue, ok := g.issues[id]; ok {
		return issue, nil
	}
	return nil, fmt.Errorf("%w: %s", beads.ErrNotFound, id)
}

func (g *goneShowBeads) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	g.batches = append(g.batches, append([]string(nil), ids...))
	for _, id := range ids {
		if g.gone[id] {
			return nil, fmt.Errorf("bd show: %w", beads.ErrNotFound)
		}
	}
	out := map[string]*beads.Issue{}
	for _, id := range ids {
		if issue, ok := g.issues[id]; ok {
			out[id] = issue
		}
	}
	return out, nil
}

// warnShowErr says the count on one line, with the rig when it is given one,
// and hands the errors a caller still has to warn about back to it; a count of
// zero and an error holding no count are the caller's whole.
func TestWarnShowErr(t *testing.T) {
	t.Parallel()
	realErr := errors.New("dolt down")
	zero := &GoneError{N: 0}
	wrapped := fmt.Errorf("reading the batch: %w", &GoneError{N: 1})
	cases := []struct {
		name    string
		subject string
		err     error
		lines   []string
		// want is returned as it is.
		want error
		// keeps names an error the result must still hold.
		keeps error
	}{
		{name: "no error", err: nil},
		{name: "an error with no count", err: realErr, want: realErr},
		{name: "a count of zero", err: zero, want: zero},
		{name: "the count alone", err: &GoneError{N: 3}, lines: []string{"3 beads gone"}},
		{name: "the count of a rig", subject: "gastown", err: &GoneError{N: 3}, lines: []string{"3 beads gone in gastown"}},
		{name: "the count joined with a real error", err: errors.Join(&GoneError{N: 2}, realErr),
			lines: []string{"2 beads gone"}, keeps: realErr},
		{name: "a count wrapped in another error", err: wrapped, lines: []string{"1 beads gone"}, want: wrapped},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var lines []string
			got := warnShowErr(warnLines(&lines), c.subject, c.err)
			if !reflect.DeepEqual(lines, c.lines) {
				t.Fatalf("warned %q, want %q", lines, c.lines)
			}
			switch {
			case c.want != nil:
				if got != c.want {
					t.Errorf("warnShowErr = %v, want %v as it is", got, c.want)
				}
			case c.keeps != nil:
				if !errors.Is(got, c.keeps) {
					t.Errorf("warnShowErr = %v, want the real error kept", got)
				}
				var gone *GoneError
				if errors.As(got, &gone) {
					t.Errorf("warnShowErr = %v, want the count taken out", got)
				}
			default:
				if got != nil {
					t.Errorf("warnShowErr = %v, want nil", got)
				}
			}
		})
	}
}

// The dispatch adapter says the count once too, and keeps the bead it read.
func TestDispatchPrefetchSaysGoneBeadsOnce(t *testing.T) {
	t.Parallel()
	store := &goneShowBeads{
		issues: map[string]*beads.Issue{"gt-d1": {ID: "gt-d1"}},
		gone:   map[string]bool{"gt-d2": true},
	}
	a := newDispatchAdapter(t.TempDir(), func() (beadReader, error) { return store, nil })
	var warnings []string
	a.warn = warnLines(&warnings)

	a.Prefetch(context.Background(), []Item{{ID: "gt-d1"}, {ID: "gt-d2"}})

	if !reflect.DeepEqual(warnings, []string{"1 beads gone"}) {
		t.Fatalf("warned %q, want one line %q", warnings, "1 beads gone")
	}
	if a.shown["gt-d1"] == nil {
		t.Errorf("shown = %v, want the bead the store holds", a.shown)
	}
}

// The town notes' batch says the count once, names the rig it is of, and keeps
// the bead the store holds; the rigs that read through it warn only about what
// else failed.
func TestTownNotesShowAllSaysGoneBeadsOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run := func(_ context.Context, argv []string) ([]byte, []byte, error) {
		switch argv[0] {
		case "list":
			return []byte(`[{"id":"gt-a","status":"open"}]`), nil, nil
		case "show":
			for _, arg := range argv {
				if arg == "gt-gone" {
					return []byte(`{"error":{"kind":"not_found"}}`), []byte("issue not found"), errors.New("exit status 1")
				}
			}
			return []byte(`[{"id":"gt-a","status":"open"}]`), nil, nil
		}
		return nil, nil, fmt.Errorf("unexpected bd call %v", argv)
	}
	tn := &townNotes{town: dir, stores: map[string]*beads.Beads{
		"gastown": beads.New(dir, beads.WithRunner(run)),
	}}
	var warnings []string
	tn.warn = warnLines(&warnings)

	got, gotErr := tn.ShowAll("gastown", []string{"gt-a", "gt-gone"})

	if !reflect.DeepEqual(warnings, []string{"1 beads gone in gastown"}) {
		t.Fatalf("warned %q, want one line %q", warnings, "1 beads gone in gastown")
	}
	if gotErr != nil {
		t.Errorf("ShowAll error = %v, want the count taken out", gotErr)
	}
	if len(got) != 1 || got["gt-a"] == nil {
		t.Errorf("ShowAll = %v, want the bead the store holds", got)
	}
}
