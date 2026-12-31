package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/land/landtest"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/townhealth"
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

// stubLandingReaders answers the landing readers without touching bd or the
// landing log: no hold, no landing and the fixed test clock.
func stubLandingReaders(r *overseerBacklogReaders) {
	r.hold = func(string) func(string) (string, error) {
		return func(string) (string, error) { return "", nil }
	}
	r.lastLanding = func(string, string) (time.Time, error) { return time.Time{}, nil }
	r.now = func() time.Time { return overseerNow }
}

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
// record holds. The board is a fake and the landing hold hook answers no hold,
// so the wiring runs without a bd process.
func TestOverseerBacklogReadsTheSandboxRegistry(t *testing.T) {
	t.Parallel()
	readers := liveOverseerBacklogReaders()
	if got, want := reflect.ValueOf(readers.records).Pointer(), reflect.ValueOf(specLiveSandboxRecords).Pointer(); got != want {
		t.Fatal("the production backlog reader set does not install specLiveSandboxRecords")
	}
	if got, want := reflect.ValueOf(readers.hold).Pointer(), reflect.ValueOf(overseerLandingHold).Pointer(); got != want {
		t.Fatal("the production backlog reader set does not install overseerLandingHold")
	}
	if got, want := reflect.ValueOf(readers.lastLanding).Pointer(), reflect.ValueOf(overseerLastLanding).Pointer(); got != want {
		t.Fatal("the production backlog reader set does not install overseerLastLanding")
	}
	if got, want := reflect.ValueOf(readers.now).Pointer(), reflect.ValueOf(time.Now).Pointer(); got != want {
		t.Fatal("the production backlog reader set does not install time.Now")
	}
	stubLandingReaders(&readers)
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
// returns it through the wiring instead of a count. The board is a fake and
// the landing hold hook answers no hold; only the records reader is the live one.
func TestOverseerBacklogRefusesARecordNamingNoSandbox(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	registry := session.SandboxRegistryDir(townRoot)
	if err := os.MkdirAll(registry, 0o755); err != nil {
		t.Fatalf("create the sandbox registry: %v", err)
	}
	writeTestFile(t, filepath.Join(registry, "-names-no-sandbox.json"), "{}")
	readers := liveOverseerBacklogReaders()
	stubLandingReaders(&readers)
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

// TestOverseerDropPaused: a held candidate on a rig that landed inside the
// landing wait budget is dropped; all others stay counted.
func TestOverseerDropPaused(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 1, 30, 0, 0, time.UTC)
	hold := "landing queue: gastown has 10 beads waiting to land (> 7)"
	a := specCandidate{Spec: specdispatch.Spec{ID: "gt-a"}, Rig: "gastown"} // empty Description is unshaped
	b := specCandidate{Spec: specdispatch.Spec{ID: "gt-b", Labels: []string{"sp:8"}}, Rig: "beads"}
	held := map[string]string{"gt-a": hold}
	recent := map[string]time.Time{"gastown": now.Add(-2 * time.Minute)}
	tests := []struct {
		name       string
		candidates []specCandidate
		queueHold  map[string]string
		lastLanded map[string]time.Time
		wantIDs    []string
		wantRefuse bool
	}{
		{"healthy pause: held, landed two minutes ago", []specCandidate{a}, held, recent, nil, false},
		{"stuck landing worker: held, last landed 32 minutes ago", []specCandidate{a}, held, map[string]time.Time{"gastown": now.Add(-32 * time.Minute)}, []string{"gt-a"}, true},
		{"held and never landed", []specCandidate{a}, held, nil, []string{"gt-a"}, true},
		{"real idle with refused beads: unshaped candidate, no queue hold", []specCandidate{a}, nil, recent, []string{"gt-a"}, true},
		{"real idle with ready beads: no hold", []specCandidate{b}, nil, nil, []string{"gt-b"}, true},
		{"two rigs: one paused and landing, one not held", []specCandidate{a, b}, held, recent, []string{"gt-b"}, true},
		{"landed exactly the landing wait budget ago", []specCandidate{a}, held, map[string]time.Time{"gastown": now.Add(-townhealth.LandingWaitBudget)}, nil, false},
		{"landing stamped after now is not a recent landing", []specCandidate{a}, held, map[string]time.Time{"gastown": now.Add(time.Minute)}, []string{"gt-a"}, true},
		{"no hold, landed exactly the sling due window ago", []specCandidate{a}, nil, map[string]time.Time{"gastown": now.Add(-overseerSlingDue)}, nil, false},
		{"no hold, landed one second past the sling due window", []specCandidate{a}, nil, map[string]time.Time{"gastown": now.Add(-overseerSlingDue - time.Second)}, []string{"gt-a"}, true},
		{"no hold, landing stamped after now is kept", []specCandidate{a}, nil, map[string]time.Time{"gastown": now.Add(time.Second)}, []string{"gt-a"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := overseerDropPaused(tc.candidates, tc.queueHold, tc.lastLanded, now)
			ids := make([]string, len(got))
			for i, c := range got {
				ids[i] = c.Spec.ID
			}
			if !slices.Equal(ids, tc.wantIDs) {
				t.Fatalf("overseerDropPaused = %v, want %v", ids, tc.wantIDs)
			}
			if err := overseerStalledRefusal(0, len(got)); (err != nil) != tc.wantRefuse {
				t.Fatalf("overseerStalledRefusal(0, %d) = %v, want refusal %v", len(got), err, tc.wantRefuse)
			}
		})
	}
}

// TestOverseerDropPausedBoardBacklog drives the wrapped board through the
// beat's backlog wiring with injected readers.
func TestOverseerDropPausedBoardBacklog(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 1, 30, 0, 0, time.UTC)
	hold := "landing queue: gastown has 10 beads waiting to land (> 7)"
	cand := func(id string, labels ...string) specCandidate {
		return specCandidate{Spec: specdispatch.Spec{ID: id, Labels: append([]string{"sp:8"}, labels...)}, Rig: "gastown"}
	}
	one := specBoardRead{Candidates: []specCandidate{cand("gt-a")}}
	reworkOnly := specBoardRead{Candidates: []specCandidate{cand("gt-r", reworkLabel)}}
	heldBoard := specBoardRead{Candidates: []specCandidate{cand("gt-a"), cand("gt-b"), cand("gt-r", reworkLabel)}}
	tests := []struct {
		name       string
		board      specBoardRead
		holdErr    error
		lastAt     time.Time
		lastErr    error
		want       int
		wantErr    string
		holdCalls  int
		lastCalls  int
		noticeOnce bool
	}{
		{"held rig that landed recently counts only rework", heldBoard, nil, now.Add(-2 * time.Minute), nil, 1, "", 1, 1, false},
		{"hold hook error refuses and names the queue read", specBoardRead{Candidates: []specCandidate{cand("gt-a"), cand("gt-b")}}, errors.New("queue unreadable"), time.Time{}, nil, 0, "reading the ready board: gastown: cannot read the landing queue, dispatching without the limit: queue unreadable", 1, 1, true},
		{"rework candidate landed 60 seconds ago counts nothing", reworkOnly, nil, now.Add(-60 * time.Second), nil, 0, "", 0, 1, false},
		{"rework candidate landed 91 seconds ago counts one", reworkOnly, nil, now.Add(-91 * time.Second), nil, 1, "", 0, 1, false},
		{"last landing read error refuses and names the rig", one, nil, time.Time{}, errors.New("landings unreadable"), 0, "reading the ready board: gastown: reading the last landing: landings unreadable", 1, 1, false},
		{"board errors skip the hold hook", specBoardRead{Candidates: one.Candidates, Errors: []string{"gastown: list failed"}}, nil, time.Time{}, nil, 0, "reading the ready board: gastown: list failed", 0, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holdCalls, lastCalls := 0, 0
			readers := overseerBacklogReaders{
				board:   func(string) func() specBoardRead { return func() specBoardRead { return tc.board } },
				records: func(string) ([]session.SandboxRecord, error) { return nil, nil },
				hold: func(string) func(string) (string, error) {
					return func(string) (string, error) { holdCalls++; return hold, tc.holdErr }
				},
				lastLanding: func(string, string) (time.Time, error) {
					lastCalls++
					return tc.lastAt, tc.lastErr
				},
				now: func() time.Time { return now },
			}
			got, err := liveOverseerOpenWork(overseerBeadsClient, readers).backlog(t.TempDir())
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if got != tc.want || gotErr != tc.wantErr {
				t.Fatalf("backlog = %d, %q; want %d with error %q", got, gotErr, tc.want, tc.wantErr)
			}
			if tc.noticeOnce {
				if n := strings.Count(gotErr, "cannot read the landing queue"); n != 1 {
					t.Fatalf("backlog error names the landing queue read %d times, want 1: %q", n, gotErr)
				}
			}
			if holdCalls != tc.holdCalls || lastCalls != tc.lastCalls {
				t.Fatalf("hold calls = %d, last landing calls = %d; want %d and %d", holdCalls, lastCalls, tc.holdCalls, tc.lastCalls)
			}
		})
	}
}

// TestOverseerLastLanding: the newest LandedAt wins, no log is the zero time,
// and an invalid rig name or a landings path that is a file is an error.
func TestOverseerLastLanding(t *testing.T) {
	t.Parallel()
	older := time.Date(2026, 12, 30, 22, 0, 0, 0, time.UTC)
	newer := older.Add(2 * time.Hour)
	t.Run("two records give the newer landing", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		landtest.WriteLandingLog(t, town, "gastown",
			land.LandingRecord{BeadID: "gt-new", LandedAt: newer},
			land.LandingRecord{BeadID: "gt-old", LandedAt: older})
		if got, err := overseerLastLanding(town, "gastown"); err != nil || !got.Equal(newer) {
			t.Fatalf("overseerLastLanding = %s, %v; want %s", got, err, newer)
		}
	})
	t.Run("no file gives the zero time and nil", func(t *testing.T) {
		t.Parallel()
		if got, err := overseerLastLanding(t.TempDir(), "gastown"); err != nil || !got.IsZero() {
			t.Fatalf("overseerLastLanding = %s, %v; want the zero time and nil", got, err)
		}
	})
	t.Run("a rig name containing a slash is an error", func(t *testing.T) {
		t.Parallel()
		if _, err := overseerLastLanding(t.TempDir(), "ga/stown"); err == nil {
			t.Fatal("overseerLastLanding accepted a rig name containing a slash")
		}
	})
	t.Run("a landings path that is a regular file is an error", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		if err := os.MkdirAll(filepath.Join(town, ".runtime"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(town, ".runtime", "landings"), "not a directory")
		if _, err := overseerLastLanding(town, "gastown"); err == nil {
			t.Fatal("overseerLastLanding read a regular file as no landing")
		}
	})
}
