package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// ideaParent is the bead the funnel's idea beads hang under, and ideaLabel marks
// them (gt-ab44y6).
const (
	ideaParent = "hq-13iw9"
	ideaLabel  = "funnel-idea"
)

// ideaFiler is the beads surface fileIdeas needs: the links already filed under
// ideaParent, open or closed, and one create.
type ideaFiler interface {
	filedLinks(ctx context.Context) (map[string]bool, error)
	file(ctx context.Context, title, description string) (string, error)
}

// fileIdeas files each idea whose trimmed link is not yet filed and returns the
// new bead ids in order. A failed file is kept and the loop goes on.
func fileIdeas(ctx context.Context, f ideaFiler, week string, ideas []peopleeater.WeeklyIdeaText) ([]string, error) {
	if len(ideas) == 0 {
		return nil, nil
	}
	filed, err := f.filedLinks(ctx)
	if err != nil {
		return nil, fmt.Errorf("idea_filer: list filed ideas: %w", err)
	}
	if filed == nil {
		filed = map[string]bool{}
	}
	var ids []string
	var errs []error
	for _, i := range ideas {
		link := strings.TrimSpace(i.Link)
		if filed[link] {
			continue
		}
		title, description := peopleeater.IdeaBeadText(week, i)
		id, err := f.file(ctx, title, description)
		if err != nil {
			errs = append(errs, fmt.Errorf("idea_filer: file %q: %w", link, err))
			continue
		}
		filed[link] = true
		ids = append(ids, id)
	}
	return ids, errors.Join(errs...)
}
