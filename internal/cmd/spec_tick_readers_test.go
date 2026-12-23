package cmd

import (
	"errors"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
)

func TestSpecTickReadersMakeOneBoardRequest(t *testing.T) {
	t.Parallel()
	store := &fakeTrackerBoardStore{board: trackerclient.Board{
		Ready:    []*beads.Issue{{ID: "gt-a"}},
		Children: map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}},
	}}
	rig, readyFallbacks, childrenFallbacks := t.TempDir(), 0, 0
	ready, children := specTickReaders(trackerBoardsOpening(store, nil),
		func(string) ([]*beads.Issue, error) { readyFallbacks++; return nil, nil },
		func(string, []string) (map[string][]*beads.Issue, error) { childrenFallbacks++; return nil, nil })
	if got, err := ready(rig); err != nil || len(got) != 1 {
		t.Errorf("ready = %v, %v; want the board's one ready bead", got, err)
	}
	want := map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}}
	if got, err := children(rig, []string{"gt-a"}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("children = %v, %v; want %v", got, err, want)
	}
	if store.calls != 1 || readyFallbacks != 0 || childrenFallbacks != 0 {
		t.Errorf("board calls = %d, ready fallback = %d, children fallback = %d; want 1, 0 and 0", store.calls, readyFallbacks, childrenFallbacks)
	}
}

func TestSpecTickReadersDoltRigUsesItsOwnFallbacks(t *testing.T) {
	t.Parallel()
	// A store without DispatchBoard is a Dolt rig: it has no board, so none is read.
	rig := t.TempDir()
	wantReady := []*beads.Issue{{ID: "gt-fallback"}}
	wantKids := map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}}
	var readyCalls, childrenCalls int
	var readyArg, childrenDir string
	var childrenIDs []string
	ready, children := specTickReaders(trackerBoardsOpening(struct{ beads.Client }{}, nil),
		func(rigPath string) ([]*beads.Issue, error) { readyCalls++; readyArg = rigPath; return wantReady, nil },
		func(dir string, ids []string) (map[string][]*beads.Issue, error) {
			childrenCalls++
			childrenDir, childrenIDs = dir, ids
			return wantKids, nil
		})
	if got, err := ready(rig); err != nil || !reflect.DeepEqual(got, wantReady) || readyCalls != 1 || readyArg != rig {
		t.Errorf("ready = %v, %v after %d ready fallback calls with %q; want %v after 1 call with %q", got, err, readyCalls, readyArg, wantReady, rig)
	}
	if got, err := children(rig, []string{"gt-a", "gt-b"}); err != nil || !reflect.DeepEqual(got, wantKids) || childrenCalls != 1 || childrenDir != rig || !reflect.DeepEqual(childrenIDs, []string{"gt-a", "gt-b"}) {
		t.Errorf("children = %v, %v after %d children fallback calls with %q and %v; want %v after 1 call with %q and [gt-a gt-b]", got, err, childrenCalls, childrenDir, childrenIDs, wantKids, rig)
	}
}

func TestSpecTickReadersReadyBoardErrorIsReturnedWithNoFallback(t *testing.T) {
	t.Parallel()
	boom := errors.New("tracker unavailable")
	var readyFallbacks, childrenFallbacks int
	ready, _ := specTickReaders(trackerBoardsOpening(&fakeTrackerBoardStore{err: boom}, nil),
		func(string) ([]*beads.Issue, error) { readyFallbacks++; return nil, nil },
		func(string, []string) (map[string][]*beads.Issue, error) { childrenFallbacks++; return nil, nil })
	if _, err := ready(t.TempDir()); !errors.Is(err, boom) || readyFallbacks != 0 || childrenFallbacks != 0 {
		t.Errorf("ready error = %v, ready fallback = %d, children fallback = %d; want %v, 0 and 0", err, readyFallbacks, childrenFallbacks, boom)
	}
}

func TestSpecTickReadersChildrenBoardErrorIsReturnedWithNoFallback(t *testing.T) {
	t.Parallel()
	boom := errors.New("tracker unavailable")
	var readyFallbacks, childrenFallbacks int
	_, children := specTickReaders(trackerBoardsOpening(&fakeTrackerBoardStore{err: boom}, nil),
		func(string) ([]*beads.Issue, error) { readyFallbacks++; return nil, nil },
		func(string, []string) (map[string][]*beads.Issue, error) { childrenFallbacks++; return nil, nil })
	if _, err := children(t.TempDir(), []string{"gt-a"}); !errors.Is(err, boom) || readyFallbacks != 0 || childrenFallbacks != 0 {
		t.Errorf("children error = %v, ready fallback = %d, children fallback = %d; want %v, 0 and 0", err, readyFallbacks, childrenFallbacks, boom)
	}
}
