package daemon

import (
	"context"
	"fmt"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// ideaSeams are the weekly fetch and the filer; fields, so a test can fake them.
type ideaSeams struct {
	weekly func(ctx context.Context, token string) (peopleeater.Weekly, error)
	file   func(ctx context.Context, week string, ideas []peopleeater.WeeklyIdeaText) ([]string, error)
}

// ideaState is the last week whose ideas were filed.
type ideaState struct{ filedWeek string }

// fileWeeklyIdeas files a week's try-rated ideas once. A failure leaves filedWeek
// unchanged so the next call retries; the filer skips links it already filed.
func fileWeeklyIdeas(ctx context.Context, st *ideaState, s ideaSeams, token string) error {
	w, err := s.weekly(ctx, token)
	if err != nil {
		return fmt.Errorf("people_eater: weekly: %w", err)
	}
	if w.Scores.Week == "" || w.Scores.Week == st.filedWeek {
		return nil
	}
	if _, err := s.file(ctx, w.Scores.Week, peopleeater.TryIdeas(w)); err != nil {
		return fmt.Errorf("people_eater: file ideas: %w", err)
	}
	st.filedWeek = w.Scores.Week
	return nil
}
