package squashrehearsal

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// TestSquashRehearseParseCommand: parseCommand turns a refused command line
// into false with its reason on stderr, and a good one into its config with
// nothing written. Keep-days 0 is a refusal ParseConfig does not print itself,
// so its reason can only come from parseCommand.
func TestSquashRehearseParseCommand(t *testing.T) {
	t.Parallel()
	record := filepath.Join(t.TempDir(), "record.json")
	valid := []string{"--addr", "127.0.0.1:3308", "--database", "rehearsal_1", "--token", "abcdefgh12345678", "--record", record}
	t.Run("good command line", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		cfg, ok := parseCommand(valid, &stderr)
		if !ok {
			t.Fatalf("parseCommand(valid) = false, want true; stderr %q", stderr.String())
		}
		if cfg.RecordPath != record || cfg.Target.Database != "rehearsal_1" {
			t.Fatalf("parseCommand(valid) config = %+v, want record %q and database %q", cfg, record, "rehearsal_1")
		}
		if stderr.Len() != 0 {
			t.Fatalf("parseCommand(valid) wrote %q to stderr, want nothing", stderr.String())
		}
	})
	t.Run("keep-days zero", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		args := append(append([]string{}, valid...), "--keep-days=0")
		if _, ok := parseCommand(args, &stderr); ok {
			t.Fatalf("parseCommand(%v) = true, want false", args)
		}
		if !strings.Contains(stderr.String(), "keep-days 0 is below 1") {
			t.Fatalf("stderr = %q, want it to name keep-days 0", stderr.String())
		}
	})
	t.Run("unknown flag", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		args := append(append([]string{}, valid...), "--bogus")
		if _, ok := parseCommand(args, &stderr); ok {
			t.Fatalf("parseCommand(%v) = true, want false", args)
		}
	})
}
