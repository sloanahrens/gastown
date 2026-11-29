package squashrehearsal

import (
	"database/sql"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// fixedClock answers its one instant.
type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time { return c.now }

// quietSleeper never waits; squashInput only carries it.
type quietSleeper struct{}

func (*quietSleeper) Sleep(time.Duration) {}

// TestSquashRehearseSquashInput holds squashInput to every field it wires and
// the cut its keep days leave.
func TestSquashRehearseSquashInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	clock, sleeper, db := fixedClock{now: now}, &quietSleeper{}, new(sql.DB)

	in := squashInput(ctx, Config{KeepDays: 3}, db, clock, sleeper)

	exec, ok := in.Exec.(doltsquash.SQLExec)
	if !ok || exec.Conn != db {
		t.Fatalf("Exec = %#v, want a SQLExec over the given handle", in.Exec)
	}
	marker, ok := in.Marker.(*ServerMarker)
	if !ok || marker.Exec != in.Exec || marker.Ctx != ctx {
		t.Fatalf("Marker = %#v, want a *ServerMarker over the same exec with the ctx", in.Marker)
	}
	if in.Clock != clock || in.Sleeper != sleeper {
		t.Errorf("Clock, Sleeper = %#v, %#v, want the given pair", in.Clock, in.Sleeper)
	}
	if want := now.Add(-3 * 24 * time.Hour); !in.Cut.Equal(want) {
		t.Errorf("Cut = %v, want %v, the clock's now minus 3 keep days", in.Cut, want)
	}
}
