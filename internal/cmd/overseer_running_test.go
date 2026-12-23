package cmd

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/schedulerrun"
)

func TestOverseerRunningSeats(t *testing.T) {
	t.Parallel()
	snapshotErr := errors.New("seat store unreadable")
	tests := []struct {
		name    string
		seats   schedulerrun.Seats
		err     error
		want    int
		wantErr string
	}{
		{name: "no seat working", want: 0},
		{name: "four seats working", seats: schedulerrun.Seats{Working: 4}, want: 4},
		{name: "snapshot error", err: snapshotErr, wantErr: "reading running seats"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := overseerRunningSeats(t.TempDir(), func(string, bool) (schedulerrun.Seats, error) {
				return tt.seats, tt.err
			})
			switch {
			case tt.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !errors.Is(err, snapshotErr) {
					t.Fatalf("overseerRunningSeats = %d, %v, want an error naming %q that wraps the snapshot error", got, err, tt.wantErr)
				}
			case err != nil:
				t.Fatalf("overseerRunningSeats = %d, %v, want no error", got, err)
			case got != tt.want:
				t.Errorf("overseerRunningSeats = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestOverseerSeatsFromSnapshot pins the mapping the beat reads: a seat inside
// its spawn grace counts as running, so a seat the sling just started does not
// make the beat refuse as stalled (gt-ygo2pc).
func TestOverseerSeatsFromSnapshot(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		snapshot polecatCapacitySnapshot
		want     int
	}{
		{name: "a spawning seat is running", snapshot: polecatCapacitySnapshot{Spawning: 1}, want: 1},
		{name: "working and spawning seats are added", snapshot: polecatCapacitySnapshot{Working: 2, Spawning: 1}, want: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := overseerSeatsFromSnapshot(tt.snapshot).Working
			if got != tt.want {
				t.Errorf("overseerSeatsFromSnapshot(%+v).Working = %d, want %d", tt.snapshot, got, tt.want)
			}
		})
	}
	t.Run("a lone spawning seat is not a stall", func(t *testing.T) {
		t.Parallel()
		snapshot := func(string, bool) (schedulerrun.Seats, error) {
			return overseerSeatsFromSnapshot(polecatCapacitySnapshot{Spawning: 1}), nil
		}
		got, err := overseerRunningSeats(t.TempDir(), snapshot)
		if err != nil {
			t.Fatalf("overseerRunningSeats: %v", err)
		}
		if err := overseerStalledRefusal(got, 1); err != nil {
			t.Errorf("overseerStalledRefusal(%d, 1) = %v, want nil: a spawning seat is running", got, err)
		}
	})
	t.Run("every snapshot field reaches its own seat field", func(t *testing.T) {
		t.Parallel()
		snapshot := polecatCapacitySnapshot{
			Max:             20,
			Working:         2,
			RecoveryBlocked: 3,
			Spawning:        4,
			ReusableIdle:    5,
			Parked:          7,
			PendingMR:       8,
			Reservations:    9,
			Free:            10,
			ActiveSessions:  11,
		}
		want := schedulerrun.Seats{Max: 20, Working: 6, RecoveryBlocked: 3, ReusableIdle: 5, Parked: 7, PendingMR: 8}
		if got := overseerSeatsFromSnapshot(snapshot); got != want {
			t.Errorf("overseerSeatsFromSnapshot(%+v) = %+v, want %+v: each seat field takes its own snapshot field, Working adds Spawning, and Reservations and Free stay zero", snapshot, got, want)
		}
	})
}

// TestOverseerRunningSeatsReadsWithoutSweeping pins the snapshot call the
// reader makes: the town root it was given, and clean=false so a heartbeat
// check never sweeps stale seat reservations (gt-1l9x7e).
func TestOverseerRunningSeatsReadsWithoutSweeping(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var gotTown string
	var gotClean bool
	_, err := overseerRunningSeats(town, func(townRoot string, clean bool) (schedulerrun.Seats, error) {
		gotTown, gotClean = townRoot, clean
		return schedulerrun.Seats{}, nil
	})
	if err != nil || gotTown != town || gotClean {
		t.Fatalf("snapshot(%q, %v), %v, want (%q, false) with no error", gotTown, gotClean, err, town)
	}
}

// TestOverseerSeatsScansAnUncappedTown: at scheduler.max_polecats -1 or 0 the
// admission snapshot never scans a seat, so a failing session listing is an
// error only from the uncapped scan the beat reads (gt-k7qlpp).
func TestOverseerSeatsScansAnUncappedTown(t *testing.T) {
	t.Parallel()
	for _, maxPolecats := range []int{-1, 0} {
		t.Run(fmt.Sprintf("cap %d", maxPolecats), func(t *testing.T) {
			t.Parallel()
			t.Run("a failing session listing is an error", func(t *testing.T) {
				t.Parallel()
				townRoot := setupPolecatCapacityTestTown(t, maxPolecats)
				listErr := errors.New("tmux down")
				townSessionListers.Store(townRoot, func() ([]string, error) { return nil, listErr })
				if _, err := overseerSeats(townRoot, false); !errors.Is(err, listErr) {
					t.Fatalf("overseerSeats error = %v, want one wrapping the listing error", err)
				}
				running := liveOverseerOpenWork(func(string) beads.Client { return beadsfake.New() })
				if _, err := running.running(townRoot); !errors.Is(err, listErr) {
					t.Fatalf("running error = %v, want one wrapping the listing error", err)
				}
			})
			t.Run("an empty town reads no seat working", func(t *testing.T) {
				t.Parallel()
				if seats, err := overseerSeats(setupPolecatCapacityTestTown(t, maxPolecats), false); err != nil {
					t.Fatalf("overseerSeats: %v", err)
				} else if seats.Working != 0 {
					t.Fatalf("overseerSeats Working = %d, want 0", seats.Working)
				}
			})
		})
	}
}
