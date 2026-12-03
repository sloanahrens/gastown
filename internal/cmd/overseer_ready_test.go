package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/specdispatch"
)

func TestOverseerBacklogCountsTheReadyBoard(t *testing.T) {
	t.Parallel()
	three := specBoardRead{Candidates: []specCandidate{
		{Spec: specdispatch.Spec{ID: "gt-a"}},
		{Spec: specdispatch.Spec{ID: "gt-b"}},
		{Spec: specdispatch.Spec{ID: "gt-c"}},
	}}
	tests := []struct {
		name    string
		board   specBoardRead
		want    int
		wantErr string
	}{
		{name: "no candidates", board: specBoardRead{}, want: 0},
		{name: "three candidates", board: three, want: 3},
		{
			name: "board with errors",
			board: specBoardRead{
				Candidates: []specCandidate{{Spec: specdispatch.Spec{ID: "gt-a"}}},
				Errors:     []string{"gastown: list failed", "beads: timeout"},
			},
			want:    0,
			wantErr: "reading the ready board: gastown: list failed; beads: timeout",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := overseerBacklog(func() specBoardRead { return tc.board })
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("overseerBacklog error = %v, want nil", err)
				}
			} else if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("overseerBacklog error = %v, want %q", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("overseerBacklog count = %d, want %d", got, tc.want)
			}
		})
	}
}
