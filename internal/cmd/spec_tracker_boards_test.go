package cmd

import (
	"errors"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
)

// fakeTrackerBoardStore is a tracker rig's store; it records each DispatchBoard call.
type fakeTrackerBoardStore struct {
	beads.Client
	board   trackerclient.Board
	err     error
	opts    beads.ReadyOptions
	calls   int
	held    []*beads.Issue
	listErr error
}

func (f *fakeTrackerBoardStore) DispatchBoard(opts beads.ReadyOptions) (trackerclient.Board, error) {
	f.calls++
	f.opts = opts
	return f.board, f.err
}

// List is the split-label read: it returns the held beads or listErr.
func (f *fakeTrackerBoardStore) List(beads.ListOptions) ([]*beads.Issue, error) {
	return f.held, f.listErr
}

func trackerBoardsOpening(store beads.Client, openErr error) *SpecTrackerBoards {
	return NewSpecTrackerBoards("/town", func(string, string) (beads.Client, error) { return store, openErr })
}

func TestSpecTrackerBoardsReadsTheBoardOncePerRig(t *testing.T) {
	t.Parallel()
	want := []*beads.Issue{{ID: "gt-a"}}
	store := &fakeTrackerBoardStore{board: trackerclient.Board{Ready: want}}
	boards, rig, fallbacks := trackerBoardsOpening(store, nil), t.TempDir(), 0
	fallback := func(string) ([]*beads.Issue, error) { fallbacks++; return nil, nil }
	for range 2 {
		if got, err := boards.Ready(rig, fallback); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Ready = %v, %v; want %v", got, err, want)
		}
	}
	if store.calls != 1 || !reflect.DeepEqual(store.opts, specReadyOptions()) || fallbacks != 0 {
		t.Errorf("DispatchBoard calls = %d, opts = %+v, fallback calls = %d; want 1 call with specReadyOptions() and 0", store.calls, store.opts, fallbacks)
	}
}

func TestSpecTrackerBoardsHoldsTheSplitHeldBeadsOnce(t *testing.T) {
	t.Parallel()
	store := &fakeTrackerBoardStore{
		board: trackerclient.Board{Ready: []*beads.Issue{{ID: "gt-a"}}},
		held:  []*beads.Issue{{ID: "gt-a"}, {ID: "gt-b"}},
	}
	want := []*beads.Issue{{ID: "gt-a"}, {ID: "gt-b"}}
	if got, err := trackerBoardsOpening(store, nil).Ready(t.TempDir(), nil); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Ready = %v, %v; want %v with no error", got, err, want)
	}
}

func TestSpecTrackerBoardsReturnsTheSplitReadErrorWithTheBoard(t *testing.T) {
	t.Parallel()
	boom := errors.New("split list failed")
	want := []*beads.Issue{{ID: "gt-a"}}
	store := &fakeTrackerBoardStore{board: trackerclient.Board{Ready: want}, listErr: boom}
	got, err := trackerBoardsOpening(store, nil).Ready(t.TempDir(), nil)
	var partial *specPartialBoardError
	if !errors.As(err, &partial) || !errors.Is(err, boom) || !reflect.DeepEqual(got, want) {
		t.Errorf("Ready = %v, %v; want the board %v with a specPartialBoardError wrapping %v", got, err, want, boom)
	}
}

func TestSpecTrackerBoardsKeepsTheBoardErrorWithNoFallback(t *testing.T) {
	t.Parallel()
	boom := errors.New("tracker unavailable")
	store := &fakeTrackerBoardStore{err: boom}
	boards, rig, fallbacks := trackerBoardsOpening(store, nil), t.TempDir(), 0
	fallback := func(string) ([]*beads.Issue, error) { fallbacks++; return nil, nil }
	for range 2 {
		if _, err := boards.Ready(rig, fallback); !errors.Is(err, boom) {
			t.Errorf("Ready error = %v, want %v", err, boom)
		}
	}
	if store.calls != 1 || fallbacks != 0 {
		t.Errorf("DispatchBoard calls = %d, fallback calls = %d; want 1 and 0", store.calls, fallbacks)
	}
}

func TestSpecTrackerBoardsReturnsTheOpenErrorWithNoFallback(t *testing.T) {
	t.Parallel()
	boom := errors.New("open failed")
	fallbacks := 0
	fallback := func(string) ([]*beads.Issue, error) { fallbacks++; return nil, nil }
	if _, err := trackerBoardsOpening(nil, boom).Ready(t.TempDir(), fallback); !errors.Is(err, boom) || fallbacks != 0 {
		t.Errorf("Ready error = %v, fallback calls = %d; want %v and 0", err, fallbacks, boom)
	}
}
