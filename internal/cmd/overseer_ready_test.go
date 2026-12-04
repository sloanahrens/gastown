package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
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

// TestOverseerBacklogReadsTheSandboxRegistry: the production reader set installs
// the live registry reader, and the beat's backlog leaves out a candidate a
// record holds. The board is a fake, so the wiring runs without the production
// board read's bd process.
func TestOverseerBacklogReadsTheSandboxRegistry(t *testing.T) {
	t.Parallel()
	readers := liveOverseerBacklogReaders()
	if got, want := reflect.ValueOf(readers.records).Pointer(), reflect.ValueOf(specLiveSandboxRecords).Pointer(); got != want {
		t.Fatal("the production backlog reader set does not install specLiveSandboxRecords")
	}
	readers.board = func(string) func() specBoardRead {
		return func() specBoardRead {
			return specBoardRead{Candidates: []specCandidate{
				{Spec: specdispatch.Spec{ID: "gt-a"}},
				{Spec: specdispatch.Spec{ID: "gt-b"}},
			}}
		}
	}
	readers.records = func(string) ([]session.SandboxRecord, error) {
		return []session.SandboxRecord{{Branch: "polecat/capable/gt-a"}}, nil
	}
	got, err := liveOverseerOpenWork(overseerBeadsClient, readers).backlog(t.TempDir())
	if err != nil || got != 1 {
		t.Fatalf("backlog = %d, %v; want 1, nil for the one candidate no record holds", got, err)
	}
}

// TestOverseerBacklogRefusesARecordNamingNoSandbox: a registry entry that names
// no sandbox is the production records reader's refusal, and the beat's backlog
// returns it through the wiring instead of a count. The board is a fake; only
// the records reader is the live one.
func TestOverseerBacklogRefusesARecordNamingNoSandbox(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	registry := session.SandboxRegistryDir(townRoot)
	if err := os.MkdirAll(registry, 0o755); err != nil {
		t.Fatalf("create the sandbox registry: %v", err)
	}
	writeTestFile(t, filepath.Join(registry, "-names-no-sandbox.json"), "{}")
	readers := liveOverseerBacklogReaders()
	readers.board = func(string) func() specBoardRead {
		return func() specBoardRead {
			return specBoardRead{Candidates: []specCandidate{{Spec: specdispatch.Spec{ID: "gt-a"}}}}
		}
	}
	if _, err := liveOverseerOpenWork(overseerBeadsClient, readers).backlog(townRoot); err == nil || !strings.Contains(err.Error(), "does not name a sandbox") {
		t.Fatalf("backlog error = %v, want the refusal that the registry entry does not name a sandbox", err)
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
