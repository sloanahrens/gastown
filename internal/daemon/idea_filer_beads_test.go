package daemon

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// failingClient fails List and Create with err; its nil embedded Client panics on any other call.
type failingClient struct {
	beads.Client
	err error
}

func (c failingClient) List(beads.ListOptions) ([]*beads.Issue, error)   { return nil, c.err }
func (c failingClient) Create(beads.CreateOptions) (*beads.Issue, error) { return nil, c.err }

func TestBeadsIdeaFiler(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("filedLinks returns the open and closed links and skips other first lines", func(t *testing.T) {
		t.Parallel()
		f := beadsfake.New()
		f.Seed(beads.Issue{ID: ideaParent})
		var closed string
		for i, d := range []string{"Link: https://a\n\nrated", "Link: https://b\n\nrated", "no link\nLink: https://c"} {
			is, err := f.Create(beads.CreateOptions{Title: "idea", Description: d, Parent: ideaParent})
			if err != nil {
				t.Fatal(err)
			}
			if i == 1 {
				closed = is.ID
			}
		}
		if err := f.Close(closed); err != nil {
			t.Fatal(err)
		}
		got, err := beadsIdeaFiler{client: f}.filedLinks(ctx)
		if want := map[string]bool{"https://a": true, "https://b": true}; err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("filedLinks = %v, %v; want %v, nil", got, err, want)
		}
	})

	t.Run("file creates a child of the parent with the funnel label, priority 3 and the given text", func(t *testing.T) {
		t.Parallel()
		f := beadsfake.New()
		f.Seed(beads.Issue{ID: ideaParent})
		id, err := beadsIdeaFiler{client: f}.file(ctx, "idea: Alpha", "Link: https://a\n\nrated")
		is, showErr := f.Show(id)
		if err != nil || showErr != nil {
			t.Fatalf("file = %q, %v; Show error = %v", id, err, showErr)
		}
		if is.Parent != ideaParent || !reflect.DeepEqual(is.Labels, []string{ideaLabel}) || is.Priority != 3 ||
			is.Title != "idea: Alpha" || is.Description != "Link: https://a\n\nrated" || is.CreatedBy != "daemon/funnel" {
			t.Errorf("created %+v; want a child of %s labeled %s with priority 3 and the given text", *is, ideaParent, ideaLabel)
		}
	})

	t.Run("a failed list or create returns its error, and file returns an empty id", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("bd failed")
		if _, err := (beadsIdeaFiler{client: failingClient{err: boom}}).filedLinks(ctx); !errors.Is(err, boom) {
			t.Errorf("filedLinks error = %v; want %v", err, boom)
		}
		if id, err := (beadsIdeaFiler{client: failingClient{err: boom}}).file(ctx, "idea: Alpha", "Link: https://a"); id != "" || !errors.Is(err, boom) {
			t.Errorf("file = %q, %v; want \"\" and %v", id, err, boom)
		}
	})
}
