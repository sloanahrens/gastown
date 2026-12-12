package cmd

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

func TestListClosedBeadsSince(t *testing.T) {
	t.Parallel()
	at := func(h, m int) time.Time { return time.Date(2026, 12, 12, h, m, 0, 0, time.UTC) }
	clk := clockwork.NewFakeClockAt(at(8, 0))
	fake := beadsfake.New(beadsfake.WithClock(clk))
	closed := func(note string) *beads.Issue {
		is := mustCreateBead(t, fake, beads.CreateOptions{Title: note})
		if err := fake.AppendNotes(is.ID, note); err != nil {
			t.Fatal(err)
		}
		if err := fake.Close(is.ID); err != nil {
			t.Fatal(err)
		}
		return is
	}
	closed("old note")
	clk.Advance(2 * time.Hour)
	recent := closed("recent note")
	mustCreateBead(t, fake, beads.CreateOptions{Title: "open note"})

	got, err := listClosedBeadsSince(fake, at(9, 30))
	if err != nil {
		t.Fatalf("listClosedBeadsSince: %v", err)
	}
	if want := (seatCheckBead{ID: recent.ID, Notes: "recent note", Closed: at(10, 0)}); len(got) != 1 || got[0] != want {
		t.Errorf("listClosedBeadsSince = %+v; want only %+v: the old and open beads are left out", got, want)
	}

	t.Run("a listing error is returned wrapped and names the window", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("bd unreachable")
		_, err := listClosedBeadsSince(brokenReadClient{Client: fake, list: true, err: boom}, at(9, 30))
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "since "+at(9, 30).Format(time.RFC3339)) {
			t.Fatalf("err = %v; want a wrap of %v naming the window", err, boom)
		}
	})
}
