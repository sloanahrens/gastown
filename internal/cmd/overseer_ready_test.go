package cmd

import (
	"errors"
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
			got, err := overseerBacklog(func() specBoardRead { return tc.board }, noSandboxRecords)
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

// noSandboxRecords reads a town with no live sandbox: no record and no error.
func noSandboxRecords() ([]session.SandboxRecord, error) { return nil, nil }

// TestOverseerBacklogReadsTheSandboxRecords: a record naming a candidate holds it
// out of the count, a records error is never a count, and a board error wins.
func TestOverseerBacklogReadsTheSandboxRecords(t *testing.T) {
	t.Parallel()
	errRegistry := errors.New("registry unreadable")
	two := specBoardRead{Candidates: []specCandidate{{Spec: specdispatch.Spec{ID: "gt-a"}}, {Spec: specdispatch.Spec{ID: "gt-b"}}}}
	failing := func() ([]session.SandboxRecord, error) { return nil, errRegistry }
	holdA := func() ([]session.SandboxRecord, error) {
		return []session.SandboxRecord{{Branch: "polecat/capable/gt-a"}}, nil
	}
	tests := []struct {
		name    string
		board   specBoardRead
		records func() ([]session.SandboxRecord, error)
		want    int
		wantErr string
	}{
		{"a record holding a candidate leaves it out of the count", two, holdA, 1, ""},
		{"an unreadable record set is an error, not a count", two, failing, 0, "reading the sandbox records: registry unreadable"},
		{"a board error comes before the records are read", specBoardRead{Errors: []string{"beads: timeout"}}, failing, 0, "reading the ready board: beads: timeout"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := overseerBacklog(func() specBoardRead { return tc.board }, tc.records)
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if gotErr != tc.wantErr {
				t.Fatalf("overseerBacklog error = %q, want %q", gotErr, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("overseerBacklog count = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestOverseerBacklogReadsTheSandboxRegistry: the beat's backlog reader refuses a
// registry entry that names no sandbox, instead of reading it as no holds.
func TestOverseerBacklogReadsTheSandboxRegistry(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(town, "mayor", "rigs.json"), `{"version":1,"rigs":{}}`)
	if err := os.MkdirAll(session.SandboxRegistryDir(town), 0o755); err != nil {
		t.Fatal(err)
	}
	// The space makes the name invalid under the sandbox session-name rule.
	writeTestFile(t, filepath.Join(session.SandboxRegistryDir(town), "not a sandbox.json"), `{}`)
	_, err := liveOverseerOpenWork(overseerBeadsClient).backlog(town)
	if err == nil || !strings.Contains(err.Error(), "does not name a sandbox") {
		t.Fatalf("backlog error = %v, want %q", err, "does not name a sandbox")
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
			if _, err := overseerBacklog(overseerBoard(town), noSandboxRecords); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("overseerBacklog error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}
