package daemon

import (
	"context"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
)

// beadsIdeaFiler is the production ideaFiler: it lists and creates idea beads
// through the town's beads client, so the daemon, which has bd, files them.
type beadsIdeaFiler struct {
	client beads.Client
}

// filedLinks returns the links of the idea beads under ideaParent, open or closed.
func (b beadsIdeaFiler) filedLinks(context.Context) (map[string]bool, error) {
	issues, err := b.client.List(beads.ListOptions{Parent: ideaParent, Status: "all"})
	if err != nil {
		return nil, err
	}
	filed := map[string]bool{}
	for _, is := range issues {
		first, _, _ := strings.Cut(is.Description, "\n")
		if link, ok := strings.CutPrefix(first, "Link: "); ok {
			filed[strings.TrimSpace(link)] = true
		}
	}
	return filed, nil
}

// file creates one idea bead under ideaParent and returns its id.
func (b beadsIdeaFiler) file(_ context.Context, title, description string) (string, error) {
	is, err := b.client.Create(beads.CreateOptions{
		Title: title, Description: description, Parent: ideaParent,
		Labels: []string{ideaLabel}, Priority: 3, Actor: "daemon/funnel",
	})
	if err != nil {
		return "", err
	}
	return is.ID, nil
}
