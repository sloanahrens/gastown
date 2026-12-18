package cmd

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/steveyegge/gastown/internal/storypoints/estimate"
)

// TestSpecLintEstimateFirstNamesABusyEmbedder: an estimate run that ended on a
// busy embedder is refused naming the embedder and the wait, not the raw
// context error; any other estimate error is returned as the run gave it
// (gt-u1brlc).
func TestSpecLintEstimateFirstNamesABusyEmbedder(t *testing.T) {
	t.Parallel()
	errOther := errors.New("jev unreachable")
	for _, tc := range []struct {
		name    string
		runErr  error
		sameErr bool
		wantMsg string
	}{
		{
			name:    "the embedder missed the deadline",
			runErr:  fmt.Errorf("storypoints/estimate: %w: %w", estimate.ErrEmbedderBusy, context.DeadlineExceeded),
			wantMsg: "embedder busy: Ollama did not answer in " + specLintEstimateWait.String(),
		},
		{
			name:    "another estimate error",
			runErr:  errOther,
			sameErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := func(context.Context, string) (specEstimateOutcome, error) {
				return specEstimateOutcome{}, tc.runErr
			}
			spec := cleanSpec("gt-est", 2, "2026-01-01")
			_, err := specLintEstimateFirst(context.Background(), spec.ID, spec, run)
			if err == nil {
				t.Fatal("specLintEstimateFirst returned no error for a failed run")
			}
			if tc.sameErr {
				if err != tc.runErr {
					t.Fatalf("error = %v, want the run's error %v unchanged", err, tc.runErr)
				}
				return
			}
			if err.Error() != tc.wantMsg {
				t.Errorf("error = %q, want %q", err.Error(), tc.wantMsg)
			}
		})
	}
}
