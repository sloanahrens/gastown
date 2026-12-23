package cmd

import (
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
)

func TestSpecTrackerBoardTickReadsMakeOneBoardRequest(t *testing.T) {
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
