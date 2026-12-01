package polecat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
)

// respawnStatePath and legacyRespawnStatePath spell the two paths out rather
// than calling the production helpers: a helper that drifts off .runtime/ or
// off the legacy witness/ file has to fail a test, not move it (gt-la690).
func respawnStatePath(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "bead-respawn-counts.json")
}

func legacyRespawnStatePath(townRoot string) string {
	return filepath.Join(townRoot, "witness", "bead-respawn-counts.json")
}

// writeRespawnStateFile plants a state file the production code did not write,
// for fixtures that start from counts already on disk.
func writeRespawnStateFile(t *testing.T, path string, state *beadRespawnState) {
	t.Helper()
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

// mustRecord is RecordBeadRespawn for the fixtures that expect it to land.
func mustRecord(t *testing.T, townRoot, beadID string) int {
	t.Helper()
	count, err := RecordBeadRespawn(townRoot, beadID)
	if err != nil {
		t.Fatalf("RecordBeadRespawn(%s): %v", beadID, err)
	}
	return count
}

func TestRecordBeadRespawn_Increments(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	count := mustRecord(t, tmpDir, "bead-1")
	if count != 1 {
		t.Errorf("first RecordBeadRespawn = %d, want 1", count)
	}

	count = mustRecord(t, tmpDir, "bead-1")
	if count != 2 {
		t.Errorf("second RecordBeadRespawn = %d, want 2", count)
	}

	if _, err := os.Stat(respawnStatePath(tmpDir)); err != nil {
		t.Errorf("state not at .runtime/bead-respawn-counts.json: %v", err)
	}
	if _, err := os.Stat(legacyRespawnStatePath(tmpDir)); err == nil {
		t.Error("wrote the legacy witness/ state file")
	}
}

func TestShouldBlockRespawn_Threshold(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	// Below threshold.
	for i := 0; i < config.DefaultRecoveryMaxBeadRespawns-1; i++ {
		mustRecord(t, tmpDir, "bead-2")
	}
	if ShouldBlockRespawn(tmpDir, "bead-2") {
		t.Error("ShouldBlockRespawn = true before reaching threshold")
	}

	// At threshold.
	mustRecord(t, tmpDir, "bead-2")
	if !ShouldBlockRespawn(tmpDir, "bead-2") {
		t.Error("ShouldBlockRespawn = false at threshold")
	}
}

func TestResetBeadRespawnCount(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	mustRecord(t, tmpDir, "bead-3")
	mustRecord(t, tmpDir, "bead-3")

	if err := ResetBeadRespawnCount(tmpDir, "bead-3"); err != nil {
		t.Fatalf("ResetBeadRespawnCount error: %v", err)
	}

	if ShouldBlockRespawn(tmpDir, "bead-3") {
		t.Error("ShouldBlockRespawn = true after reset")
	}

	// Re-increment should start from 1.
	count := mustRecord(t, tmpDir, "bead-3")
	if count != 1 {
		t.Errorf("RecordBeadRespawn after reset = %d, want 1", count)
	}
}

func TestRecordBeadRespawn_ConcurrentSafe(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	const goroutines = 20
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			if _, err := RecordBeadRespawn(tmpDir, "bead-race"); err != nil {
				t.Errorf("RecordBeadRespawn: %v", err)
			}
		}()
	}
	wg.Wait()

	// After all goroutines, the count must equal the number of increments.
	state, err := loadBeadRespawnState(tmpDir)
	if err != nil {
		t.Fatalf("loadBeadRespawnState: %v", err)
	}
	rec, ok := state.Beads["bead-race"]
	if !ok {
		t.Fatal("bead-race record not found")
	}
	if rec.Count != goroutines {
		t.Errorf("concurrent count = %d, want %d", rec.Count, goroutines)
	}
}

func TestShouldBlockRespawn_UnknownBead(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	if ShouldBlockRespawn(tmpDir, "nonexistent") {
		t.Error("ShouldBlockRespawn = true for unknown bead")
	}
}

// TestRespawnReadsTheLegacyStateBeforeAnyMigration: the first read of a town
// built before the move happens before anything writes the new file, and it
// must already see the witness/ counts — reading them as absent hands every
// bead its respawn budget back (gt-la690).
func TestRespawnReadsTheLegacyStateBeforeAnyMigration(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	writeRespawnStateFile(t, legacyRespawnStatePath(tmpDir), &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{
			"bead-blocked": {BeadID: "bead-blocked", Count: config.DefaultRecoveryMaxBeadRespawns},
			"bead-legacy":  {BeadID: "bead-legacy", Count: 2},
		},
	})

	if !ShouldBlockRespawn(tmpDir, "bead-blocked") {
		t.Error("ShouldBlockRespawn = false for a legacy count at the threshold")
	}

	state, err := loadBeadRespawnState(tmpDir)
	if err != nil {
		t.Fatalf("loadBeadRespawnState: %v", err)
	}
	if rec := state.Beads["bead-legacy"]; rec == nil || rec.Count != 2 {
		t.Errorf("legacy count read as %+v, want bead-legacy 2", rec)
	}

	// A read moves nothing: only a completed write clears the old file.
	if _, err := os.Stat(legacyRespawnStatePath(tmpDir)); err != nil {
		t.Errorf("the read-only path deleted the legacy state: %v", err)
	}
	if _, err := os.Stat(respawnStatePath(tmpDir)); err == nil {
		t.Error("the read-only path wrote the new state file")
	}
}

// TestRespawnMigrationMergesAndClearsTheLegacyFile: both files can hold real
// increments — the town ran the old and the new binary across the move — so the
// first write merges them per bead and only then clears witness/ (gt-la690).
func TestRespawnMigrationMergesAndClearsTheLegacyFile(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	older := time.Unix(1000, 0).UTC()
	newer := time.Unix(2000, 0).UTC()

	writeRespawnStateFile(t, respawnStatePath(tmpDir), &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{
			"bead-a": {BeadID: "bead-a", Count: 2, LastRespawn: newer},
			"bead-b": {BeadID: "bead-b", Count: 1, LastRespawn: older},
		},
	})
	legacy := legacyRespawnStatePath(tmpDir)
	writeRespawnStateFile(t, legacy, &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{
			"bead-a": {BeadID: "bead-a", Count: 5, LastRespawn: older},
			"bead-c": {BeadID: "bead-c", Count: 4, LastRespawn: older},
		},
	})
	if err := os.WriteFile(legacy+".flock", nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Another file in witness/, so the directory itself is not the migration's
	// to remove.
	keep := filepath.Join(tmpDir, "witness", "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}

	// bead-b is on both sides of the merge and incremented here: the write that
	// migrates is also the write that records.
	if count := mustRecord(t, tmpDir, "bead-b"); count != 2 {
		t.Errorf("RecordBeadRespawn on the migrating write = %d, want 2", count)
	}

	state, err := loadBeadRespawnState(tmpDir)
	if err != nil {
		t.Fatalf("loadBeadRespawnState after migration: %v", err)
	}
	if rec := state.Beads["bead-a"]; rec == nil || rec.Count != 5 || !rec.LastRespawn.Equal(newer) {
		t.Errorf("bead-a after merge = %+v, want count 5 and the later last_respawn", rec)
	}
	if rec := state.Beads["bead-c"]; rec == nil || rec.Count != 4 || !rec.LastRespawn.Equal(older) {
		t.Errorf("bead-c after merge = %+v, want the legacy record carried over", rec)
	}
	if rec := state.Beads["bead-b"]; rec == nil || rec.Count != 2 {
		t.Errorf("bead-b after merge = %+v, want count 2", rec)
	}

	if _, err := os.Stat(legacy); err == nil {
		t.Error("the legacy state file survived the migration")
	}
	if _, err := os.Stat(legacy + ".flock"); err == nil {
		t.Error("the legacy flock file survived the migration")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("the migration removed a file it does not own: %v", err)
	}

	// The second write reads the new file alone and counts on from the merge.
	if count := mustRecord(t, tmpDir, "bead-b"); count != 3 {
		t.Errorf("RecordBeadRespawn after migration = %d, want 3", count)
	}
}

// TestRespawnMigrationRemovesTheEmptyWitnessDir: witness/ is empty once the
// state file and its flock are gone, and the migration is what makes the
// retired directory deletable (gt-la690).
func TestRespawnMigrationRemovesTheEmptyWitnessDir(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	writeRespawnStateFile(t, legacyRespawnStatePath(tmpDir), &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{
			"bead-legacy": {BeadID: "bead-legacy", Count: 2},
		},
	})

	if count := mustRecord(t, tmpDir, "bead-legacy"); count != 3 {
		t.Errorf("RecordBeadRespawn over a legacy-only town = %d, want 3", count)
	}

	if _, err := os.Stat(filepath.Dir(legacyRespawnStatePath(tmpDir))); err == nil {
		t.Error("the empty witness directory survived the migration")
	}
}

// TestRespawnCorruptStateDeletesNothing: a file that will not parse stops the
// read-modify-write and leaves both files exactly as they were. Merging what
// could be read and deleting the rest would drop the counts that did not parse
// — the bead-budget reset the migration exists to prevent (gt-la690).
//
// The corrupt legacy file behaves differently on purpose — the reset moves that
// one aside (TestResetBeadRespawnCountQuarantinesCorruptLegacyFile) — so its
// refusals are asserted in TestRespawnCorruptLegacyStateRefusesWriters.
func TestRespawnCorruptStateDeletesNothing(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	if err := os.MkdirAll(filepath.Dir(respawnStatePath(townRoot)), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(respawnStatePath(townRoot), []byte(`{"beads":{"bead-1":{"count":3`), 0600); err != nil {
		t.Fatal(err)
	}
	writeRespawnStateFile(t, legacyRespawnStatePath(townRoot), &beadRespawnState{Beads: map[string]*beadRespawnRecord{
		"bead-1": {BeadID: "bead-1", Count: 2},
	}})

	before := map[string][]byte{}
	for _, path := range []string{respawnStatePath(townRoot), legacyRespawnStatePath(townRoot)} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = data
	}

	if _, err := loadBeadRespawnState(townRoot); err == nil {
		t.Error("loadBeadRespawnState = nil error, want a parse error")
	}
	if _, err := RecordBeadRespawn(townRoot, "bead-1"); err == nil {
		t.Error("RecordBeadRespawn = nil error, want a refusal")
	}
	if err := ResetBeadRespawnCount(townRoot, "bead-1"); err == nil {
		t.Error("ResetBeadRespawnCount = nil error, want a refusal")
	}

	for path, want := range before {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s was deleted: %v", path, err)
		}
		if string(got) != string(want) {
			t.Errorf("%s was rewritten: got %s, want %s", path, got, want)
		}
	}
}

// TestRespawnCorruptLegacyStateRefusesWriters: readers and writers other than
// the reset refuse a corrupt legacy file and edit neither file, keeping its
// bytes for the manual recovery the quarantine exists to allow (gt-la690).
func TestRespawnCorruptLegacyStateRefusesWriters(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	writeRespawnStateFile(t, respawnStatePath(townRoot), &beadRespawnState{Beads: map[string]*beadRespawnRecord{
		"bead-1": {BeadID: "bead-1", Count: 2},
	}})
	legacy := legacyRespawnStatePath(townRoot)
	if err := os.MkdirAll(filepath.Dir(legacy), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte(`{"beads":{"bead-1":{"count":3`), 0600); err != nil {
		t.Fatal(err)
	}

	before := map[string][]byte{}
	for _, path := range []string{respawnStatePath(townRoot), legacy} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = data
	}

	if _, err := loadBeadRespawnState(townRoot); err == nil {
		t.Error("loadBeadRespawnState = nil error, want a parse error")
	}
	if _, err := RecordBeadRespawn(townRoot, "bead-1"); err == nil {
		t.Error("RecordBeadRespawn = nil error, want a refusal")
	}

	for path, want := range before {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s was deleted: %v", path, err)
		}
		if string(got) != string(want) {
			t.Errorf("%s was rewritten: got %s, want %s", path, got, want)
		}
	}
}

// TestResetBeadRespawnCountQuarantinesCorruptLegacyFile: a truncated legacy
// file blocks every bead and every writer refuses on it, so `gt sling
// respawn-reset` is the way out: it moves the file aside, resets the bead and
// leaves the live counts of the others alone. The refusal on the way in names
// that command (gt-jw3ed).
func TestResetBeadRespawnCountQuarantinesCorruptLegacyFile(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeRespawnStateFile(t, respawnStatePath(townRoot), &beadRespawnState{Beads: map[string]*beadRespawnRecord{
		"bead-1": {BeadID: "bead-1", Count: config.DefaultRecoveryMaxBeadRespawns},
		"bead-2": {BeadID: "bead-2", Count: 2},
	}})
	truncated := []byte(`{"beads":{"bead-1":{"count":3`)
	legacy := legacyRespawnStatePath(townRoot)
	if err := os.MkdirAll(filepath.Dir(legacy), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, truncated, 0600); err != nil {
		t.Fatal(err)
	}

	_, err := loadBeadRespawnState(townRoot)
	if err == nil || !strings.Contains(err.Error(), "gt sling respawn-reset") {
		t.Errorf("loadBeadRespawnState error = %v, want one naming gt sling respawn-reset", err)
	}
	if !ShouldBlockRespawn(townRoot, "bead-3") {
		t.Fatal("ShouldBlockRespawn = false on a corrupt legacy file, want true until the reset runs")
	}

	if err := ResetBeadRespawnCount(townRoot, "bead-1"); err != nil {
		t.Fatalf("ResetBeadRespawnCount on a corrupt legacy file: %v", err)
	}

	if _, err := os.Stat(legacy); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("corrupt legacy file still in place: %v", err)
	}
	aside, err := filepath.Glob(legacy + ".corrupt-*")
	if err != nil || len(aside) != 1 {
		t.Fatalf("quarantined files = %v (err %v), want exactly one", aside, err)
	}
	if got, err := os.ReadFile(aside[0]); err != nil || string(got) != string(truncated) {
		t.Errorf("quarantined file = %q (err %v), want the original bytes", got, err)
	}
	if ShouldBlockRespawn(townRoot, "bead-1") {
		t.Error("ShouldBlockRespawn(bead-1) = true after the reset, want false")
	}
	state, err := loadBeadRespawnState(townRoot)
	if err != nil {
		t.Fatalf("loadBeadRespawnState after the reset: %v", err)
	}
	if rec := state.Beads["bead-2"]; rec == nil || rec.Count != 2 {
		t.Errorf("bead-2 record = %+v, want its count of 2 kept", rec)
	}
}

// TestResetBeadRespawnCountReportsAFailedQuarantine: when the corrupt legacy
// file cannot be moved, the reset fails and changes nothing — the file keeps
// its bytes, the bead keeps its count — and the error names both the parse
// failure and the failed move, so the operator knows the town is still blocked
// and why (gt-601lm).
func TestResetBeadRespawnCountReportsAFailedQuarantine(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	live := &beadRespawnState{Beads: map[string]*beadRespawnRecord{
		"bead-1": {BeadID: "bead-1", Count: 2},
	}}
	writeRespawnStateFile(t, respawnStatePath(townRoot), live)
	legacy := legacyRespawnStatePath(townRoot)
	truncated := []byte(`{"beads":{"bead-1":{"count":3`)
	if err := os.MkdirAll(filepath.Dir(legacy), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, truncated, 0600); err != nil {
		t.Fatal(err)
	}
	// A read-only witness directory makes the rename fail the way a full or
	// read-only filesystem does, which is the failure this branch reports.
	witnessDir := filepath.Dir(legacy)
	//testpolicy:allow no-exec-files — the target is the fixture directory: a read-only dir needs its search bit
	if err := os.Chmod(witnessDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		//testpolicy:allow no-exec-files — the target is the fixture directory: traversal needs its search bit back
		_ = os.Chmod(witnessDir, 0o755)
	})

	err := ResetBeadRespawnCount(townRoot, "bead-1")
	if err == nil {
		t.Fatal("ResetBeadRespawnCount = nil error, want the failed quarantine reported")
	}
	for _, want := range []string{"parsing respawn state", "moving corrupt respawn state aside"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("ResetBeadRespawnCount error = %v, want it to name %q", err, want)
		}
	}

	if got, rerr := os.ReadFile(legacy); rerr != nil || string(got) != string(truncated) {
		t.Errorf("corrupt legacy file = %q (err %v), want its bytes untouched", got, rerr)
	}
	if aside, _ := filepath.Glob(legacy + ".corrupt-*"); len(aside) != 0 {
		t.Errorf("quarantined files = %v, want none when the move failed", aside)
	}
	state, rerr := readBeadRespawnStateFile(respawnStatePath(townRoot))
	if rerr != nil {
		t.Fatalf("live state: %v", rerr)
	}
	if rec := state.Beads["bead-1"]; rec == nil || rec.Count != 2 {
		t.Errorf("bead-1 record = %+v, want its count of 2 left alone", rec)
	}
}

// TestQuarantineLegacyRespawnStateToleratesAnAlreadyGoneFile: someone else can
// remove the corrupt file between the read that found it and the rename. The
// reset wants it gone, so a missing file is success with nothing to report
// rather than an error that leaves the town blocked a second time (gt-601lm).
func TestQuarantineLegacyRespawnStateToleratesAnAlreadyGoneFile(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	legacy := legacyRespawnStatePath(townRoot)
	if err := os.MkdirAll(filepath.Dir(legacy), 0755); err != nil {
		t.Fatal(err)
	}

	aside, err := quarantineLegacyRespawnState(townRoot)
	if err != nil {
		t.Fatalf("quarantineLegacyRespawnState on a missing file: %v", err)
	}
	if aside != "" {
		t.Errorf("aside = %q, want empty when there was nothing to move", aside)
	}
	if moved, _ := filepath.Glob(legacy + ".corrupt-*"); len(moved) != 0 {
		t.Errorf("quarantined files = %v, want none", moved)
	}
}

// TestRespawnStateTreatsATruncatedFileAsCorruption: a state file that does not
// parse is reported, never read as an empty state. Reading it as empty re-armed
// the breaker for every bead at once — one truncated write and a town's whole
// respawn budget was gone (gt-u3hc1).
func TestRespawnStateTreatsATruncatedFileAsCorruption(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	for i := 0; i < config.DefaultRecoveryMaxBeadRespawns; i++ {
		mustRecord(t, tmpDir, "bead-corrupt")
	}
	if !ShouldBlockRespawn(tmpDir, "bead-corrupt") {
		t.Fatal("breaker not armed by the fixture")
	}

	// The half-written file a crash between truncate and write leaves behind.
	stateFile := respawnStatePath(tmpDir)
	if err := os.WriteFile(stateFile, []byte(`{"beads":{"bead-corrupt":{"count":3`), 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := loadBeadRespawnState(tmpDir); err == nil {
		t.Error("loadBeadRespawnState on a truncated file = nil error, want a parse error")
	}
	if _, err := RecordBeadRespawn(tmpDir, "bead-corrupt"); err == nil {
		t.Error("RecordBeadRespawn on a truncated file = nil error, want a refusal")
	}
	if !ShouldBlockRespawn(tmpDir, "bead-corrupt") {
		t.Error("ShouldBlockRespawn on a truncated file = false: corruption re-armed the breaker")
	}
}

// TestRespawnStateFailsClosedWhenTheLockCannotBeTaken: a lock that cannot be
// taken stops the read-modify-write instead of running without it. The old code
// guarded on `flockErr == nil` alone and so took the unlocked path on every
// failure, which is how concurrent patrols lost each other's counts (gt-u3hc1).
func TestRespawnStateFailsClosedWhenTheLockCannotBeTaken(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	if err := saveBeadRespawnState(tmpDir, emptyBeadRespawnState()); err != nil {
		t.Fatal(err)
	}
	// A directory where the lock file belongs: flockAcquire opens it read-write
	// and gets EISDIR. Unlike a mode, that fails for every uid.
	if err := os.MkdirAll(respawnStatePath(tmpDir)+".flock", 0755); err != nil {
		t.Fatal(err)
	}

	if count, err := RecordBeadRespawn(tmpDir, "bead-1"); err == nil {
		t.Errorf("RecordBeadRespawn with an untakeable lock = %d, nil; want a refusal", count)
	}
	if err := ResetBeadRespawnCount(tmpDir, "bead-1"); err == nil {
		t.Error("ResetBeadRespawnCount with an untakeable lock = nil error, want a refusal")
	}
	if !ShouldBlockRespawn(tmpDir, "bead-1") {
		t.Error("ShouldBlockRespawn with an untakeable lock = false, want the fail-closed true")
	}
}

// TestSaveBeadRespawnStateReplacesInPlaceOfTruncating: the state is written
// beside its destination and renamed over it. os.WriteFile truncates in place,
// so a crash mid-write leaves the unparseable file that reads as empty — and a
// rename also replaces a destination no one can open for writing (gt-u3hc1).
func TestSaveBeadRespawnStateReplacesInPlaceOfTruncating(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	stateFile := respawnStatePath(tmpDir)
	if err := os.MkdirAll(filepath.Dir(stateFile), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateFile, []byte("{}"), 0400); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(stateFile)
	if err != nil {
		t.Fatal(err)
	}

	state := emptyBeadRespawnState()
	state.Beads["bead-1"] = &beadRespawnRecord{BeadID: "bead-1", Count: 2}
	if err := saveBeadRespawnState(tmpDir, state); err != nil {
		t.Fatalf("saveBeadRespawnState over a read-only state file: %v", err)
	}

	after, err := os.Stat(stateFile)
	if err != nil {
		t.Fatalf("stat after save: %v", err)
	}
	if os.SameFile(before, after) {
		t.Error("the state file was truncated and rewritten in place, not replaced by a rename")
	}
	reloaded, err := loadBeadRespawnState(tmpDir)
	if err != nil {
		t.Fatalf("loadBeadRespawnState after save: %v", err)
	}
	if rec := reloaded.Beads["bead-1"]; rec == nil || rec.Count != 2 {
		t.Errorf("reloaded bead-1 = %+v, want count 2", rec)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(stateFile), ".bead-respawn-counts-*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("temp files left behind: %v", leftovers)
	}
}

// TestRespawnStateCreatesTheStateDir: the flock file's open creates no parent
// directories, so a first run in a fresh town failed to take the lock at all.
// The lock file standing beside the state file is what shows the lock was
// taken rather than skipped (gt-u3hc1).
func TestRespawnStateCreatesTheStateDir(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir() // no .runtime/ subdirectory

	mustRecord(t, tmpDir, "bead-fresh")

	flock := respawnStatePath(tmpDir) + ".flock"
	if _, err := os.Stat(flock); err != nil {
		t.Errorf("no lock file after the first record, so the lock was never taken: %v", err)
	}
	if ShouldBlockRespawn(tmpDir, "bead-fresh") {
		t.Error("ShouldBlockRespawn = true after a single respawn")
	}
}

// TestRespawnLimitSparesReworkRounds: a bead slung four times, each sling after
// the landing worker refused its last submission, is still dispatchable
// (gt-tatcn).
func TestRespawnLimitSparesReworkRounds(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const bead = "bead-rework"
	base := time.Now().UTC()

	for round := 1; round <= 4; round++ {
		// Each round's submission lands after the sling that started it,
		// the state the bead is slung from after a refusal.
		cleared, err := ResetBeadRespawnForRound(townRoot, bead, base.Add(time.Duration(round)*time.Minute))
		if err != nil {
			t.Fatalf("round %d: ResetBeadRespawnForRound: %v", round, err)
		}
		if round == 1 && cleared {
			t.Fatalf("round %d cleared a count the bead had not spent yet", round)
		}
		if round > 1 && !cleared {
			t.Errorf("round %d cleared nothing; the round before it submitted", round)
		}
		if ShouldBlockRespawn(townRoot, bead) {
			t.Fatalf("round %d was refused: four rounds of work spent the bead's respawn budget", round)
		}
		mustRecord(t, townRoot, bead)
	}
}

// TestRespawnLimitHoldsForAReworkBeadThatKeepsDying: the bead came back from a
// refusal and its polecat has died at start ever since. The refusal is not a
// licence to keep slinging it — the spawns since the submission are deaths, and
// the fourth sling is refused (gt-tatcn).
func TestRespawnLimitHoldsForAReworkBeadThatKeepsDying(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const bead = "bead-rework-dying"

	// The submission of the round the landing worker refused, before every
	// spawn below it.
	refused := time.Now().UTC().Add(-time.Minute)
	for attempt := 1; attempt <= config.DefaultRecoveryMaxBeadRespawns; attempt++ {
		cleared, err := ResetBeadRespawnForRound(townRoot, bead, refused)
		if err != nil {
			t.Fatalf("attempt %d: ResetBeadRespawnForRound: %v", attempt, err)
		}
		if cleared && attempt > 1 {
			t.Fatalf("attempt %d cleared the death the attempt before it recorded", attempt)
		}
		if ShouldBlockRespawn(townRoot, bead) {
			t.Fatalf("attempt %d was refused; the bead dies before it can spend its own limit", attempt)
		}
		mustRecord(t, townRoot, bead)
	}
	if !ShouldBlockRespawn(townRoot, bead) {
		t.Error("ShouldBlockRespawn after three deaths = false; want the rework bead refused")
	}
}

// TestRespawnLimitHoldsForStartupDeaths: a bead whose polecat dies before it
// can submit three times is still refused a fourth sling (gt-tatcn, gt-u3hc1).
func TestRespawnLimitHoldsForStartupDeaths(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const bead = "bead-dying"

	for attempt := 1; attempt <= config.DefaultRecoveryMaxBeadRespawns; attempt++ {
		// Nothing to clear: the bead carries no submission.
		cleared, err := ResetBeadRespawnForRound(townRoot, bead, time.Time{})
		if err != nil {
			t.Fatalf("attempt %d: ResetBeadRespawnForRound: %v", attempt, err)
		}
		if cleared {
			t.Fatalf("attempt %d cleared a count with no submission behind it", attempt)
		}
		if ShouldBlockRespawn(townRoot, bead) {
			t.Fatalf("attempt %d was refused; the bead dies before it can spend its own limit", attempt)
		}
		mustRecord(t, townRoot, bead)
	}
	if !ShouldBlockRespawn(townRoot, bead) {
		t.Error("ShouldBlockRespawn after three deaths = false; want the bead refused")
	}
}

// TestResetBeadRespawnForRound_StaleSubmissionIsNotARound: a submission older
// than the last respawn belongs to the round before it, and that round's sling
// never submitted — the death the limit counts (gt-tatcn).
func TestResetBeadRespawnForRound_StaleSubmissionIsNotARound(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const bead = "bead-stale"

	mustRecord(t, townRoot, bead)
	cleared, err := ResetBeadRespawnForRound(townRoot, bead, time.Now().UTC().Add(-time.Hour))
	if err != nil {
		t.Fatalf("ResetBeadRespawnForRound: %v", err)
	}
	if cleared {
		t.Error("a submission older than the last respawn cleared the count")
	}
	if count := mustRecord(t, townRoot, bead); count != 2 {
		t.Errorf("count after the sling = %d, want 2", count)
	}
}

// TestResetBeadRespawnForRound_UnreadableStateIsReported: a state file that
// cannot be read is an error, never a silent clear — the count is the only
// record that the bead is near its limit (gt-u3hc1).
func TestResetBeadRespawnForRound_UnreadableStateIsReported(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const bead = "bead-corrupt"

	mustRecord(t, townRoot, bead)
	// The half-written file a crash between truncate and write leaves behind.
	if err := os.WriteFile(respawnStatePath(townRoot), []byte(`{"beads":{"bead-corrupt":{"count":1`), 0600); err != nil {
		t.Fatal(err)
	}

	cleared, err := ResetBeadRespawnForRound(townRoot, bead, time.Now().UTC())
	if err == nil {
		t.Error("ResetBeadRespawnForRound on a truncated file = nil error, want a refusal")
	}
	if cleared {
		t.Error("ResetBeadRespawnForRound on a truncated file reported a cleared count")
	}
}

// respawnCountNow is the count a bead has on disk, zero when it has no record.
func respawnCountNow(t *testing.T, townRoot, beadID string) int {
	t.Helper()
	state, err := readLiveBeadRespawnState(townRoot)
	if err != nil {
		t.Fatalf("readLiveBeadRespawnState: %v", err)
	}
	if rec, ok := state.Beads[beadID]; ok {
		return rec.Count
	}
	return 0
}

// markRecord is RecordBeadRespawnMark for the fixtures that expect it to land.
func markRecord(t *testing.T, townRoot, beadID string) RespawnMark {
	t.Helper()
	mark, err := RecordBeadRespawnMark(townRoot, beadID)
	if err != nil {
		t.Fatalf("RecordBeadRespawnMark(%s): %v", beadID, err)
	}
	return mark
}

// TestGiveBackBeadRespawn: the increment one sling attempt recorded comes off
// again when that attempt started no polecat, and nothing else changes. A reset
// since the attempt stands, including when a later increment brings the count
// back to the attempt's own (gt-cjmt5).
func TestGiveBackBeadRespawn(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		prior      int  // increments recorded before the attempt
		noRecord   bool // the attempt recorded nothing, so its mark is zero
		resetAfter bool // the bead is reset after the attempt recorded
		later      int  // increments recorded after the attempt, after any reset
		want       int
	}{
		{name: "the attempt's increment is removed", prior: 1, want: 1},
		{name: "a first increment leaves no record behind", prior: 0, want: 0},
		{name: "an attempt that recorded nothing gives nothing back", prior: 1, noRecord: true, want: 1},
		{name: "a reset since the attempt stands", prior: 1, resetAfter: true, want: 0},
		{name: "an increment recorded after a reset is not taken", resetAfter: true, later: 1, want: 1},
		{name: "increments recorded after the attempt stay", prior: 1, later: 2, want: 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			for i := 0; i < tt.prior; i++ {
				mustRecord(t, townRoot, "bead-back")
			}
			var mark RespawnMark
			if !tt.noRecord {
				mark = markRecord(t, townRoot, "bead-back")
			}
			if tt.resetAfter {
				if err := ResetBeadRespawnCount(townRoot, "bead-back"); err != nil {
					t.Fatalf("ResetBeadRespawnCount: %v", err)
				}
			}
			for i := 0; i < tt.later; i++ {
				mustRecord(t, townRoot, "bead-back")
			}

			if err := GiveBackBeadRespawn(townRoot, "bead-back", mark); err != nil {
				t.Fatalf("GiveBackBeadRespawn: %v", err)
			}

			if got := respawnCountNow(t, townRoot, "bead-back"); got != tt.want {
				t.Errorf("count after the give-back = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestGiveBackBeadRespawn_ConcurrentAttemptsEitherOrder: two attempts that both
// recorded in one run each take off only their own increment, whichever gives
// back first, so neither strands the other's increment in the count.
func TestGiveBackBeadRespawn_ConcurrentAttemptsEitherOrder(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"first attempt gives back first", "second attempt gives back first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			first := markRecord(t, townRoot, "bead-pair")
			second := markRecord(t, townRoot, "bead-pair")

			marks := []RespawnMark{first, second}
			if order == "second attempt gives back first" {
				marks = []RespawnMark{second, first}
			}
			for _, mark := range marks {
				if err := GiveBackBeadRespawn(townRoot, "bead-pair", mark); err != nil {
					t.Fatalf("GiveBackBeadRespawn: %v", err)
				}
			}

			if got := respawnCountNow(t, townRoot, "bead-pair"); got != 0 {
				t.Errorf("count after both give-backs = %d, want 0", got)
			}
		})
	}
}

// TestRespawnCounts_ListsSortedWithAtLimit: the panel lists every tracked bead
// by count then id and marks the ones at the limit the sling blocks on
// (gt-6ttbf0).
func TestRespawnCounts_ListsSortedWithAtLimit(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	limit := config.DefaultRecoveryMaxBeadRespawns
	writeRespawnStateFile(t, respawnStatePath(townRoot), &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{
			"bead-limit": {BeadID: "bead-limit", Count: limit},
			"bead-two":   {BeadID: "bead-two", Count: 2},
			"bead-one":   {BeadID: "bead-one", Count: 1},
		},
	})

	counts, err := RespawnCounts(townRoot)
	if err != nil {
		t.Fatalf("RespawnCounts: %v", err)
	}

	want := []RespawnCount{
		{Bead: "bead-one", Count: 1, Limit: limit},
		{Bead: "bead-two", Count: 2, Limit: limit},
		{Bead: "bead-limit", Count: limit, Limit: limit, AtLimit: true},
	}
	if !reflect.DeepEqual(counts, want) {
		t.Errorf("RespawnCounts = %+v, want %+v", counts, want)
	}
}

// TestRespawnCounts_UsesConfiguredLimit: the panel's Limit and AtLimit come from
// the town's settings/config.json, not the compiled-in default. A town that
// raises max_bead_respawns must see its own limit, and a bead at the default
// count must not read as blocked (gt-6ttbf0, gt-tio7xn).
func TestRespawnCounts_UsesConfiguredLimit(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	configured := config.DefaultRecoveryMaxBeadRespawns + 2
	settings := config.NewTownSettings()
	settings.Operational = &config.OperationalConfig{
		Recovery: &config.RecoveryThresholds{MaxBeadRespawns: &configured},
	}
	if err := config.SaveTownSettings(config.TownSettingsPath(townRoot), settings); err != nil {
		t.Fatalf("SaveTownSettings: %v", err)
	}

	writeRespawnStateFile(t, respawnStatePath(townRoot), &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{
			"bead-past-default":  {BeadID: "bead-past-default", Count: config.DefaultRecoveryMaxBeadRespawns},
			"bead-at-configured": {BeadID: "bead-at-configured", Count: configured},
		},
	})

	counts, err := RespawnCounts(townRoot)
	if err != nil {
		t.Fatalf("RespawnCounts: %v", err)
	}

	want := []RespawnCount{
		{Bead: "bead-past-default", Count: config.DefaultRecoveryMaxBeadRespawns, Limit: configured},
		{Bead: "bead-at-configured", Count: configured, Limit: configured, AtLimit: true},
	}
	if !reflect.DeepEqual(counts, want) {
		t.Errorf("RespawnCounts = %+v, want %+v", counts, want)
	}
}

// TestRespawnCounts_SortsByCountFirst: the count orders the list ahead of the
// id. Eight beads in shuffled counts, so a listing that leaves them in the
// state map's iteration order cannot pass by chance (gt-6ttbf0).
func TestRespawnCounts_SortsByCountFirst(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeRespawnStateFile(t, respawnStatePath(townRoot), &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{
			"bead-0": {BeadID: "bead-0", Count: 5},
			"bead-1": {BeadID: "bead-1", Count: 2},
			"bead-2": {BeadID: "bead-2", Count: 7},
			"bead-3": {BeadID: "bead-3", Count: 1},
			"bead-4": {BeadID: "bead-4", Count: 4},
			"bead-5": {BeadID: "bead-5", Count: 6},
			"bead-6": {BeadID: "bead-6", Count: 3},
			"bead-7": {BeadID: "bead-7", Count: 0},
		},
	})

	counts, err := RespawnCounts(townRoot)
	if err != nil {
		t.Fatalf("RespawnCounts: %v", err)
	}

	var got []int
	for _, c := range counts {
		got = append(got, c.Count)
	}
	want := []int{0, 1, 2, 3, 4, 5, 6, 7}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("counts listed as %v, want %v", got, want)
	}
}

// TestRespawnCounts_TiesSortByBeadID: beads on the same count come out in id
// order, so the panel's rows do not shuffle between reads (gt-6ttbf0).
//
// Ten tied beads, not three: a listing that skips the id tie-break leaves them
// in the state map's iteration order, and ten ids make the chance that order is
// already sorted one in 3,628,800.
func TestRespawnCounts_TiesSortByBeadID(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	beads := map[string]*beadRespawnRecord{}
	var want []string
	for _, id := range []string{"bead-09", "bead-08", "bead-07", "bead-06", "bead-05", "bead-04", "bead-03", "bead-02", "bead-01", "bead-00"} {
		beads[id] = &beadRespawnRecord{BeadID: id, Count: 2}
	}
	for i := 0; i < 10; i++ {
		want = append(want, fmt.Sprintf("bead-%02d", i))
	}
	writeRespawnStateFile(t, respawnStatePath(townRoot), &beadRespawnState{Beads: beads})

	counts, err := RespawnCounts(townRoot)
	if err != nil {
		t.Fatalf("RespawnCounts: %v", err)
	}

	var got []string
	for _, c := range counts {
		got = append(got, c.Bead)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tied beads listed as %v, want %v", got, want)
	}
}

// TestRespawnCounts_CorruptStateFileIsAnError: a state that will not parse is an
// error and no list — an empty list would show the panel a town with no bead
// near its limit (gt-6ttbf0).
func TestRespawnCounts_CorruptStateFileIsAnError(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(respawnStatePath(townRoot)), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(respawnStatePath(townRoot), []byte(`{"beads":{"bead-1":{"count":3`), 0600); err != nil {
		t.Fatal(err)
	}

	counts, err := RespawnCounts(townRoot)
	if err == nil {
		t.Fatalf("RespawnCounts = %+v, nil error, want a parse error", counts)
	}
	if counts != nil {
		t.Errorf("RespawnCounts returned %+v alongside its error, want no list", counts)
	}
}

// TestRespawnCounts_NullRecordIsAnError: a state that holds a null record for a
// bead is an error naming the bead, and no list. Skipping the record would let
// the panel show a bead the state file tracks as never respawned (gt-34xb8p).
func TestRespawnCounts_NullRecordIsAnError(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeRespawnStateFile(t, respawnStatePath(townRoot), &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{
			"bead-1": {BeadID: "bead-1", Count: 1},
			"bead-2": nil,
		},
	})

	counts, err := RespawnCounts(townRoot)
	if err == nil {
		t.Fatalf("RespawnCounts = %+v, nil error, want a null-record error", counts)
	}
	if !strings.Contains(err.Error(), "bead-2") {
		t.Errorf("error %q does not name the bead with the null record", err)
	}
	if counts != nil {
		t.Errorf("RespawnCounts returned %+v alongside its error, want no list", counts)
	}
}

// TestRespawnCounts_CorruptSettingsFileIsAnError: a settings file that will not
// parse is an error, never the compiled-in default shown under the panel's claim
// that its limit is the one the sling blocks on (gt-34xb8p).
func TestRespawnCounts_CorruptSettingsFileIsAnError(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeRespawnStateFile(t, respawnStatePath(townRoot), &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{
			"bead-1": {BeadID: "bead-1", Count: 1},
		},
	})
	settingsPath := config.TownSettingsPath(townRoot)
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte(`{"operational":`), 0600); err != nil {
		t.Fatal(err)
	}

	counts, err := RespawnCounts(townRoot)
	if err == nil {
		t.Fatalf("RespawnCounts = %+v, nil error, want the settings parse error", counts)
	}
	if counts != nil {
		t.Errorf("RespawnCounts returned %+v alongside its error, want no list", counts)
	}
}

// TestRespawnCounts_UnreadableStateFileIsAnError: a file that cannot be read is
// an error too. The state path is a directory here, which fails the open for
// every user, root included, where a permission bit may not (gt-6ttbf0).
func TestRespawnCounts_UnreadableStateFileIsAnError(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.MkdirAll(respawnStatePath(townRoot), 0755); err != nil {
		t.Fatal(err)
	}

	counts, err := RespawnCounts(townRoot)
	if err == nil {
		t.Fatalf("RespawnCounts = %+v, nil error, want a read error", counts)
	}
	if counts != nil {
		t.Errorf("RespawnCounts returned %+v alongside its error, want no list", counts)
	}
}

// TestRespawnCounts_UnreadableTownRootIsAnError: a town root that is a regular
// file cannot be traversed to the state, so the panel gets an error, not a town
// with no bead near its limit (gt-6ttbf0).
func TestRespawnCounts_UnreadableTownRootIsAnError(t *testing.T) {
	t.Parallel()
	townRoot := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(townRoot, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}

	counts, err := RespawnCounts(townRoot)
	if err == nil {
		t.Fatalf("RespawnCounts = %+v, nil error, want a read error", counts)
	}
	if counts != nil {
		t.Errorf("RespawnCounts returned %+v alongside its error, want no list", counts)
	}
}

// TestRespawnCounts_LeavesStateFileByteIdentical: the panel's read never
// rewrites the counts file, so it cannot re-arm a bead's budget (gt-6ttbf0).
func TestRespawnCounts_LeavesStateFileByteIdentical(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeRespawnStateFile(t, respawnStatePath(townRoot), &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{
			"bead-1": {BeadID: "bead-1", Count: 1},
			"bead-2": {BeadID: "bead-2", Count: 2},
		},
	})
	path := respawnStatePath(townRoot)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := RespawnCounts(townRoot); err != nil {
		t.Fatalf("RespawnCounts: %v", err)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading state after RespawnCounts: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("state file rewritten:\nbefore %q\nafter  %q", before, after)
	}
}

// TestRespawnCounts_NeedsNoLockFile: the panel reads in the dashboard pod on a
// read-only town mount and must return the counts without opening the .flock
// beside the state. The lock path planted here is a symlink to itself, which
// fails every open for every user (gt-9lyfrj).
func TestRespawnCounts_NeedsNoLockFile(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	limit := config.DefaultRecoveryMaxBeadRespawns
	writeRespawnStateFile(t, respawnStatePath(townRoot), &beadRespawnState{
		Beads: map[string]*beadRespawnRecord{"bead-one": {BeadID: "bead-one", Count: 1}},
	})
	stateDir := filepath.Dir(respawnStatePath(townRoot))
	lockPath := respawnStatePath(townRoot) + ".flock"
	if err := os.Symlink(lockPath, lockPath); err != nil {
		t.Fatalf("planting the unopenable lock path: %v", err)
	}
	before, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatalf("reading the state dir: %v", err)
	}
	counts, err := RespawnCounts(townRoot)
	if err != nil {
		t.Fatalf("RespawnCounts with an unopenable lock path: %v", err)
	}
	want := []RespawnCount{{Bead: "bead-one", Count: 1, Limit: limit}}
	if !reflect.DeepEqual(counts, want) {
		t.Errorf("RespawnCounts = %+v, want %+v", counts, want)
	}

	after, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatalf("reading the state dir after RespawnCounts: %v", err)
	}
	if !slices.EqualFunc(after, before, func(a, b os.DirEntry) bool { return a.Name() == b.Name() }) {
		t.Errorf("RespawnCounts changed the state directory: before %v, after %v", before, after)
	}
}
