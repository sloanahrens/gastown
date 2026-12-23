package trackerclient

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/tracker/api"
)

func TestBoardFromChildren(t *testing.T) {
	t.Parallel()
	rb := api.RigBoard{Ready: []api.Issue{{ID: "gt-1", Status: "open"}, {ID: "gt-2", Status: "open"}}}
	rb.Children = map[string][]api.ChildStatus{"gt-1": {{ID: "gt-1.1", Status: "in_progress"}}}
	b, err := BoardFrom("gt", api.DispatchBoardResponse{Rigs: map[string]api.RigBoard{"gt": rb}})
	if err != nil || len(b.Ready) != 2 || b.Ready[0].ID != "gt-1" || b.Ready[1].ID != "gt-2" {
		t.Fatalf("BoardFrom(gt) = %+v, %v; want ready gt-1 and gt-2", b.Ready, err)
	}
	if kids := b.Children["gt-1"]; len(kids) != 1 || kids[0].ID != "gt-1.1" || kids[0].Status != "in_progress" {
		t.Errorf("Children[gt-1] = %+v, want gt-1.1 in_progress", kids)
	}
	if kids, ok := b.Children["gt-2"]; !ok || kids == nil || len(kids) != 0 {
		t.Errorf("Children[gt-2] = %v, present %v; want an empty non-nil list", kids, ok)
	}
}

func TestBoardFromRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		resp api.DispatchBoardResponse
		want string
	}{
		{api.DispatchBoardResponse{Errors: map[string]string{"gt": "tracker unavailable"}}, "trackerclient: dispatch board for rig gt: tracker unavailable"},
		{api.DispatchBoardResponse{}, "trackerclient: dispatch board has no answer for rig gt"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			b, err := BoardFrom("gt", tt.resp)
			if err == nil || err.Error() != tt.want {
				t.Errorf("BoardFrom(gt) error = %v, want %q", err, tt.want)
			}
			if b.Ready != nil || b.Children != nil {
				t.Errorf("BoardFrom(gt) returned a partial board: %+v", b)
			}
		})
	}
}

// TestDispatchBoardSendsOneRequestForTheRig: one POST names the rig and opts'
// exclusions, and the served ready issue and its child come back.
func TestDispatchBoardSendsOneRequestForTheRig(t *testing.T) {
	t.Parallel()
	var asked []api.DispatchBoardRequest
	var route string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		route = r.Method + " " + r.URL.Path
		var req api.DispatchBoardRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		asked = append(asked, req)
		rb := api.RigBoard{Ready: []api.Issue{{ID: "gt-1"}}, Children: map[string][]api.ChildStatus{"gt-1": {{ID: "gt-1.1", Status: "in_progress"}}}}
		_ = json.NewEncoder(w).Encode(api.DispatchBoardResponse{Rigs: map[string]api.RigBoard{"gt": rb}})
	})
	b, err := c.DispatchBoard(beads.ReadyOptions{Unassigned: true, ExcludeLabels: []string{"gt:hold"}, ExcludeTypes: []string{"event"}, Limit: 5})
	if err != nil || route != "POST /v1/board/dispatch" || len(asked) != 1 {
		t.Fatalf("DispatchBoard = %v, %q, %d requests; want one POST /v1/board/dispatch", err, route, len(asked))
	}
	if req := asked[0]; len(req.Rigs) != 1 || req.Rigs[0] != "gt" || len(req.ExcludeLabels) != 1 || req.ExcludeLabels[0] != "gt:hold" || len(req.ExcludeTypes) != 1 || req.ExcludeTypes[0] != "event" {
		t.Errorf("request = %+v, want rig gt with the exclusions from opts", asked[0])
	}
	if kids := b.Children["gt-1"]; len(b.Ready) != 1 || b.Ready[0].ID != "gt-1" || len(kids) != 1 || kids[0].ID != "gt-1.1" || kids[0].Status != "in_progress" {
		t.Errorf("board = ready %+v, children %+v; want gt-1 ready with gt-1.1 in_progress", b.Ready, kids)
	}
}

// TestDispatchBoardAFailedCallReturnsNoBoard: a 500 is api.ErrUnavailable and no board.
func TestDispatchBoardAFailedCallReturnsNoBoard(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	})
	b, err := c.DispatchBoard(beads.ReadyOptions{})
	if !errors.Is(err, api.ErrUnavailable) || b.Ready != nil || b.Children != nil {
		t.Errorf("DispatchBoard on a 500 = %+v, %v; want no board and api.ErrUnavailable", b, err)
	}
}
