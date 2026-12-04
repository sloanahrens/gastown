package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/session"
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

func TestCountUnheldCandidates(t *testing.T) {
	t.Parallel()
	candidates := []specCandidate{{Spec: specdispatch.Spec{ID: "gt-abc"}}, {Spec: specdispatch.Spec{ID: "gt-def"}}, {Spec: specdispatch.Spec{ID: "gt-ghi"}}}
	tests := []struct {
		name    string
		records []session.SandboxRecord
		want    int
	}{
		{"a candidate named by a record's branch is not counted", []session.SandboxRecord{{Branch: "polecat/capable/gt-abc"}}, 2},
		{"a longer id sharing the prefix names another bead", []session.SandboxRecord{{Branch: "polecat/capable/gt-abcd"}}, 3},
		{"no records counts every candidate", nil, 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := countUnheldCandidates(candidates, tc.records); got != tc.want {
				t.Fatalf("countUnheldCandidates = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestOverseerBoardReadsAnEmptyTownsReadyBoard drives the production board over
// a town with no rigs: every call answers the ready board with no candidates
// and no errors.
func TestOverseerBoardReadsAnEmptyTownsReadyBoard(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(town, "mayor", "rigs.json"), `{"version":1,"rigs":{}}`)
	board := overseerBoard(town)
	for i := 0; i < 2; i++ {
		if read := board(); len(read.Errors) != 0 || len(read.Candidates) != 0 {
			t.Fatalf("read %d = %+v, want no candidates and no errors", i, read)
		}
	}
}

// TestOverseerBoardReportsADependencyFailureAsABoardError runs the counter over
// a board whose town settings or rig registry is broken: the read error reaches
// the counter instead of an empty board reading as zero.
func TestOverseerBoardReportsADependencyFailureAsABoardError(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, path, content, wantErr string }{
		{"malformed town settings", "settings/config.json", `{`, "loading town settings"},
		{"malformed rig registry", "mayor/rigs.json", `{"rigs":`, "cannot read the town's rig list"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			path := filepath.Join(town, filepath.FromSlash(tc.path))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, path, tc.content)
			if _, err := overseerBacklog(overseerBoard(town)); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("overseerBacklog error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}
