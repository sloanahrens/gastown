package cmd

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
)

// fakeTrackerBoardStore is a tracker rig's store; it records each DispatchBoard call
// and each ChildrenOf call's ids.
type fakeTrackerBoardStore struct {
	beads.Client
	board           trackerclient.Board
	err             error
	opts            beads.ReadyOptions
	calls           int
	held            []*beads.Issue
	listErr         error
	childrenOf      map[string][]*beads.Issue
	childrenOfErr   error
	childrenOfCalls [][]string
}

func (f *fakeTrackerBoardStore) DispatchBoard(opts beads.ReadyOptions) (trackerclient.Board, error) {
	f.calls++
	f.opts = opts
	return f.board, f.err
}

// ChildrenOf records the ids it is asked for and returns childrenOf or childrenOfErr.
func (f *fakeTrackerBoardStore) ChildrenOf(ids ...string) (map[string][]*beads.Issue, error) {
	f.childrenOfCalls = append(f.childrenOfCalls, ids)
	return f.childrenOf, f.childrenOfErr
}

// List is the split-label read: it returns the held beads or listErr.
func (f *fakeTrackerBoardStore) List(beads.ListOptions) ([]*beads.Issue, error) {
	return f.held, f.listErr
}

// trackerBoardsOpening returns a holder whose rigs are not routed to the tracker.
func trackerBoardsOpening(store beads.Client, openErr error) *SpecTrackerBoards {
	boards := NewSpecTrackerBoards("/town", func(string, string) (beads.Client, error) { return store, openErr })
	boards.onTracker = func(string, string) (bool, error) { return false, nil }
	return boards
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

func TestSpecTrackerBoardsReturnsTheOpenErrorOfATrackerRigWithNoFallback(t *testing.T) {
	t.Parallel()
	boom := errors.New("open failed")
	boards := trackerBoardsOpening(nil, boom)
	boards.onTracker = func(string, string) (bool, error) { return true, nil }
	fallbacks := 0
	fallback := func(string) ([]*beads.Issue, error) { fallbacks++; return nil, nil }
	if _, err := boards.Ready(t.TempDir(), fallback); !errors.Is(err, boom) || fallbacks != 0 {
		t.Errorf("Ready error = %v, fallback calls = %d; want %v and 0", err, fallbacks, boom)
	}
}

func TestSpecTrackerBoardsDoltRigOpenErrorReachesTheReadyFallback(t *testing.T) {
	t.Parallel()
	want := []*beads.Issue{{ID: "gt-a"}}
	fallbacks := 0
	fallback := func(string) ([]*beads.Issue, error) { fallbacks++; return want, nil }
	got, err := trackerBoardsOpening(nil, errors.New("open failed")).Ready(t.TempDir(), fallback)
	if err != nil || !reflect.DeepEqual(got, want) || fallbacks != 1 {
		t.Errorf("Ready = %v, %v after %d fallback calls; want %v with no error after 1", got, err, fallbacks, want)
	}
}

func TestSpecTrackerBoardsDoltRigOpenErrorReachesTheChildrenFallback(t *testing.T) {
	t.Parallel()
	want := map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}}
	fallbacks := 0
	fallback := func(string, []string) (map[string][]*beads.Issue, error) { fallbacks++; return want, nil }
	got, err := trackerBoardsOpening(nil, errors.New("open failed")).Children(t.TempDir(), []string{"gt-a"}, fallback)
	if err != nil || !reflect.DeepEqual(got, want) || fallbacks != 1 {
		t.Errorf("Children = %v, %v after %d fallback calls; want %v with no error after 1", got, err, fallbacks, want)
	}
}

func TestSpecTrackerBoardsDoltRigRouteErrorIsReturnedWithNoFallback(t *testing.T) {
	t.Parallel()
	openErr, routeErr := errors.New("open failed"), errors.New("reading the route table")
	boards := trackerBoardsOpening(nil, openErr)
	boards.onTracker = func(string, string) (bool, error) { return false, routeErr }
	fallback := func(string) ([]*beads.Issue, error) {
		t.Error("Ready fallback called after a route-table error")
		return nil, nil
	}
	childrenFallback := func(string, []string) (map[string][]*beads.Issue, error) {
		t.Error("Children fallback called after a route-table error")
		return nil, nil
	}
	if _, err := boards.Ready(t.TempDir(), fallback); !errors.Is(err, routeErr) {
		t.Errorf("Ready error = %v; want the route-table error %v", err, routeErr)
	}
	if _, err := boards.Children(t.TempDir(), []string{"gt-a"}, childrenFallback); !errors.Is(err, routeErr) {
		t.Errorf("Children error = %v; want the route-table error %v", err, routeErr)
	}
}

func TestSpecTrackerBoardsDoltOpenErrorIsLoggedOnceAcrossReads(t *testing.T) {
	t.Parallel()
	boom := errors.New("open failed")
	boards, rig, fallbacks := trackerBoardsOpening(nil, boom), t.TempDir(), 0
	var logged []string
	boards.logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	readyFallback := func(string) ([]*beads.Issue, error) { fallbacks++; return nil, nil }
	childrenFallback := func(string, []string) (map[string][]*beads.Issue, error) { fallbacks++; return nil, nil }
	if _, err := boards.Ready(rig, readyFallback); err != nil {
		t.Errorf("Ready error = %v; want the fallback's nil", err)
	}
	if _, err := boards.Children(rig, []string{"gt-a"}, childrenFallback); err != nil {
		t.Errorf("Children error = %v; want the fallback's nil", err)
	}
	if fallbacks != 2 || len(logged) != 1 || !strings.Contains(logged[0], boom.Error()) {
		t.Errorf("fallback calls = %d, log lines = %q; want 2 fallback calls and the open error logged once", fallbacks, logged)
	}
}

func TestSpecTrackerBoardsDoltOpenErrorIsWrappedAsDoltFallback(t *testing.T) {
	t.Parallel()
	boom := errors.New("open failed")
	boards, rig := trackerBoardsOpening(nil, boom), t.TempDir()
	for range 2 {
		_, tracker, err := boards.load(rig)
		if tracker || !errors.Is(err, errDoltFallback) || !errors.Is(err, boom) {
			t.Errorf("load = tracker %v, error %v; want not tracker and errDoltFallback wrapping %v", tracker, err, boom)
		}
	}
}

func TestSpecTrackerBoardsAsksTheRouteForTheRigsFirstPathElement(t *testing.T) {
	t.Parallel()
	openErr := errors.New("open failed")
	var gotTown, gotRig string
	boards := trackerBoardsOpening(nil, openErr)
	boards.onTracker = func(townRoot, rigName string) (bool, error) {
		gotTown, gotRig = townRoot, rigName
		return true, nil
	}
	if _, err := boards.Ready("/town/gastown/polecats/furiosa", nil); !errors.Is(err, openErr) || gotTown != "/town" || gotRig != "gastown" {
		t.Errorf("Ready error = %v, route asked for (%q, %q); want %v and (\"/town\", \"gastown\")", err, gotTown, gotRig, openErr)
	}
}

func TestSpecTrackerBoardsChildrenShareTheReadyBoard(t *testing.T) {
	t.Parallel()
	store := &fakeTrackerBoardStore{
		board:      trackerclient.Board{Ready: []*beads.Issue{{ID: "gt-a"}}, Children: map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}}},
		childrenOf: map[string][]*beads.Issue{"gt-b": {{ID: "gt-b.1"}}},
	}
	boards, rig := trackerBoardsOpening(store, nil), t.TempDir()
	fallback := func(string, []string) (map[string][]*beads.Issue, error) {
		t.Error("fallback called for a tracker rig")
		return nil, nil
	}
	got, err := boards.Children(rig, []string{"gt-a", "gt-b"}, fallback)
	want := map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}, "gt-b": {{ID: "gt-b.1"}}}
	if !reflect.DeepEqual(store.childrenOfCalls, [][]string{{"gt-b"}}) {
		t.Errorf("ChildrenOf calls = %q; want one call for gt-b", store.childrenOfCalls)
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Children = %v, %v; want %v (gt-b read alone through ChildrenOf)", got, err, want)
	}
	if ready, err := boards.Ready(rig, nil); err != nil || len(ready) != 1 || store.calls != 1 {
		t.Errorf("Ready = %v, %v after %d board calls; want the board's one ready bead after 1 call", ready, err, store.calls)
	}
}

func TestSpecTrackerBoardsReadyThenChildrenMakeOneBoardCall(t *testing.T) {
	t.Parallel()
	want := []*beads.Issue{{ID: "gt-a"}}
	kids := map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}}
	store := &fakeTrackerBoardStore{board: trackerclient.Board{Ready: want, Children: kids}}
	boards, rig := trackerBoardsOpening(store, nil), t.TempDir()
	fallback := func(string, []string) (map[string][]*beads.Issue, error) {
		t.Error("fallback called for a tracker rig")
		return nil, nil
	}
	if got, err := boards.Ready(rig, nil); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Ready = %v, %v; want %v", got, err, want)
	}
	got, err := boards.Children(rig, []string{"gt-a"}, fallback)
	if err != nil || !reflect.DeepEqual(got, kids) || store.calls != 1 {
		t.Errorf("Children = %v, %v after %d board calls; want %v after 1 call", got, err, store.calls, kids)
	}
}

// The tick's ready read passes a rig's root and its children read the rig's
// beads directory: both are one rig, so the board is requested once.
func TestSpecTrackerBoardsRigRootAndBeadsDirShareOneBoard(t *testing.T) {
	t.Parallel()
	want := []*beads.Issue{{ID: "al-a"}}
	kids := map[string][]*beads.Issue{"al-a": {{ID: "al-a.1"}}}
	store := &fakeTrackerBoardStore{board: trackerclient.Board{Ready: want, Children: kids}}
	boards := trackerBoardsOpening(store, nil)
	if got, err := boards.Ready("/town/al", nil); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Ready = %v, %v; want %v", got, err, want)
	}
	got, err := boards.Children("/town/al/mayor/rig", []string{"al-a"}, nil)
	if err != nil || !reflect.DeepEqual(got, kids) || store.calls != 1 {
		t.Errorf("Children = %v, %v after %d board calls; want %v after 1 call", got, err, store.calls, kids)
	}
}

func TestSpecTrackerBoardsChildrenOfADoltRigUseTheFallback(t *testing.T) {
	t.Parallel()
	// A store without DispatchBoard is a Dolt rig: it has no board to read.
	boards, rig := trackerBoardsOpening(struct{ beads.Client }{}, nil), t.TempDir()
	got, err := boards.Children(rig, []string{"gt-a"}, func(dir string, ids []string) (map[string][]*beads.Issue, error) {
		return map[string][]*beads.Issue{dir: {{ID: ids[0]}}}, nil
	})
	if want := map[string][]*beads.Issue{rig: {{ID: "gt-a"}}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Children = %v, %v; want the fallback's answer %v", got, err, want)
	}
}

func TestSpecTrackerBoardsDoltRigOpensOncePerTick(t *testing.T) {
	t.Parallel()
	// A store without DispatchBoard is a Dolt rig: Ready and Children both read
	// its fallbacks, and the holder keeps that answer so the store opens once.
	opens, readyFallbacks, childrenFallbacks := 0, 0, 0
	boards := NewSpecTrackerBoards("/town", func(string, string) (beads.Client, error) {
		opens++
		return struct{ beads.Client }{}, nil
	})
	boards.onTracker = func(string, string) (bool, error) { return false, nil }
	rig := t.TempDir()
	readyFallback := func(string) ([]*beads.Issue, error) { readyFallbacks++; return nil, nil }
	childrenFallback := func(string, []string) (map[string][]*beads.Issue, error) { childrenFallbacks++; return nil, nil }
	if _, err := boards.Ready(rig, readyFallback); err != nil {
		t.Errorf("Ready error = %v; want the fallback's nil", err)
	}
	if _, err := boards.Children(rig, []string{"gt-a"}, childrenFallback); err != nil {
		t.Errorf("Children error = %v; want the fallback's nil", err)
	}
	if _, err := boards.Ready(rig, readyFallback); err != nil {
		t.Errorf("second Ready error = %v; want the fallback's nil", err)
	}
	if opens != 1 || readyFallbacks != 2 || childrenFallbacks != 1 {
		t.Errorf("opens = %d, ready fallback calls = %d, children fallback calls = %d; want 1 open, 2 ready and 1 children fallback calls", opens, readyFallbacks, childrenFallbacks)
	}
}

func TestSpecTrackerBoardsReturnsTheChildrenBoardErrorWithNoFallback(t *testing.T) {
	t.Parallel()
	boom := errors.New("tracker unavailable")
	fallback := func(string, []string) (map[string][]*beads.Issue, error) {
		t.Error("fallback called after a board error")
		return nil, nil
	}
	if _, err := trackerBoardsOpening(&fakeTrackerBoardStore{err: boom}, nil).Children(t.TempDir(), []string{"gt-a"}, fallback); !errors.Is(err, boom) {
		t.Errorf("Children error = %v; want %v with no fallback", err, boom)
	}
}

func TestSpecTrackerBoardsUnkeyedAllKeyedSkipsChildrenOf(t *testing.T) {
	t.Parallel()
	kids := map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}, "gt-b": {{ID: "gt-b.1"}}}
	store := &fakeTrackerBoardStore{board: trackerclient.Board{Children: kids}}
	fallback := func(string, []string) (map[string][]*beads.Issue, error) {
		t.Error("fallback called for a tracker rig")
		return nil, nil
	}
	got, err := trackerBoardsOpening(store, nil).Children(t.TempDir(), []string{"gt-a", "gt-b"}, fallback)
	if err != nil || !reflect.DeepEqual(got, kids) || len(store.childrenOfCalls) != 0 {
		t.Errorf("Children = %v, %v after %d ChildrenOf calls; want %v with no error and no ChildrenOf call", got, err, len(store.childrenOfCalls), kids)
	}
}

func TestSpecTrackerBoardsUnkeyedChildrenOfErrorIsReturned(t *testing.T) {
	t.Parallel()
	boom := errors.New("children read failed")
	store := &fakeTrackerBoardStore{board: trackerclient.Board{Children: map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}}}, childrenOfErr: boom}
	fallback := func(string, []string) (map[string][]*beads.Issue, error) {
		t.Error("fallback called after a ChildrenOf error")
		return nil, nil
	}
	if _, err := trackerBoardsOpening(store, nil).Children(t.TempDir(), []string{"gt-a", "gt-b"}, fallback); !errors.Is(err, boom) || len(store.childrenOfCalls) != 1 {
		t.Errorf("Children error = %v after %d ChildrenOf calls; want %v with no fallback after 1 call", err, len(store.childrenOfCalls), boom)
	}
}

func TestSpecTrackerBoardsUnkeyedStoreWithoutChildrenOfIsAnError(t *testing.T) {
	t.Parallel()
	// beads.Client declares ChildrenOf, so a non-nil store always has it; the
	// kept store here is nil, which has no method and fails the assertion.
	boards, rig := trackerBoardsOpening(nil, nil), t.TempDir()
	boards.boards[rig] = trackerBoard{children: map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}}}
	fallback := func(string, []string) (map[string][]*beads.Issue, error) {
		t.Error("fallback called for a tracker rig")
		return nil, nil
	}
	if _, err := boards.Children(rig, []string{"gt-b"}, fallback); err == nil || !strings.Contains(err.Error(), "ChildrenOf") {
		t.Errorf("Children error = %v; want an error naming ChildrenOf", err)
	}
}

func TestSpecTrackerBoardsChildrenReturnTheOpenErrorOfATrackerRigWithNoFallback(t *testing.T) {
	t.Parallel()
	boom := errors.New("open failed")
	store := &fakeTrackerBoardStore{board: trackerclient.Board{Children: map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1"}}}}}
	boards := trackerBoardsOpening(store, boom)
	boards.onTracker = func(string, string) (bool, error) { return true, nil }
	fallback := func(string, []string) (map[string][]*beads.Issue, error) {
		t.Error("fallback called after an open error")
		return nil, nil
	}
	if _, err := boards.Children(t.TempDir(), []string{"gt-a"}, fallback); !errors.Is(err, boom) || store.calls != 0 {
		t.Errorf("Children error = %v after %d board calls; want %v and 0", err, store.calls, boom)
	}
}

func TestSpecTrackerBoardsDoltTrackerRoutedOpenErrorIsRemembered(t *testing.T) {
	t.Parallel()
	boom := errors.New("open failed")
	opens, routes := 0, 0
	boards := NewSpecTrackerBoards("/town", func(string, string) (beads.Client, error) {
		opens++
		return nil, boom
	})
	boards.onTracker = func(string, string) (bool, error) {
		routes++
		return true, nil
	}
	rig := "/town/gastown/polecats/furiosa"
	for range 2 {
		if _, err := boards.Ready(rig, nil); !errors.Is(err, boom) {
			t.Errorf("Ready error = %v; want the open error %v", err, boom)
		}
	}
	if opens != 1 || routes != 1 {
		t.Errorf("opens = %d, route reads = %d; want 1 open and 1 route read", opens, routes)
	}
}

func TestSpecTrackerBoardsDoltRelativeTownRootIsAnError(t *testing.T) {
	t.Parallel()
	boom := errors.New("open failed")
	boards := NewSpecTrackerBoards("town", func(string, string) (beads.Client, error) { return nil, boom })
	boards.onTracker = func(string, string) (bool, error) {
		t.Error("route table read for a rig path that filepath.Rel cannot relate to the town root")
		return false, nil
	}
	fallback := func(string) ([]*beads.Issue, error) {
		t.Error("Ready fallback called after a relative-path error")
		return nil, nil
	}
	childrenFallback := func(string, []string) (map[string][]*beads.Issue, error) {
		t.Error("Children fallback called after a relative-path error")
		return nil, nil
	}
	rig := t.TempDir()
	if _, err := boards.Ready(rig, fallback); !errors.Is(err, boom) {
		t.Errorf("Ready error = %v; want the open error %v", err, boom)
	}
	if _, err := boards.Children(rig, []string{"gt-a"}, childrenFallback); !errors.Is(err, boom) {
		t.Errorf("Children error = %v; want the open error %v", err, boom)
	}
}
