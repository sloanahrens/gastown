package trackerclient

import (
	"testing"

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
