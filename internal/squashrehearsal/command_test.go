package squashrehearsal

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// TestSquashRehearseCommand holds Command to three exits: 2 for a refused
// line that runs nothing, 0 for a clean execute, and 1 for a failed one.
func TestSquashRehearseCommand(t *testing.T) {
	t.Parallel()
	record := filepath.Join(t.TempDir(), "record.json")
	valid := []string{"--addr", "127.0.0.1:3308", "--database", "rehearsal_1", "--token", "abcdefgh12345678", "--record", record}
	t.Run("refused command line", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ran := false
		code := Command(t.Context(), append(append([]string{}, valid...), "--keep-days=0"), &stdout, &stderr, func(context.Context, Config) error {
			ran = true
			return nil
		})
		if code != 2 {
			t.Fatalf("Command(bad line) = %d, want 2", code)
		}
		if ran {
			t.Fatal("Command(bad line) ran execute, want it not run")
		}
		if !strings.Contains(stderr.String(), "keep-days 0 is below 1") || stdout.Len() != 0 {
			t.Fatalf("bad line: stdout %q, stderr %q, want the keep-days refusal and no stdout", stdout.String(), stderr.String())
		}
	})
	t.Run("clean run", func(t *testing.T) {
		t.Parallel()
		var got Config
		var stdout, stderr bytes.Buffer
		code := Command(t.Context(), valid, &stdout, &stderr, func(_ context.Context, cfg Config) error {
			got = cfg
			return nil
		})
		if got.RecordPath != record || got.Target.Database != "rehearsal_1" {
			t.Fatalf("execute got config %+v, want record %q and database %q", got, record, "rehearsal_1")
		}
		if want := "clean: record " + record + "\n"; code != 0 || stdout.String() != want || stderr.Len() != 0 {
			t.Fatalf("clean run: code %d, stdout %q, stderr %q, want 0, %q and no stderr", code, stdout.String(), stderr.String(), want)
		}
	})
	t.Run("failed run", func(t *testing.T) {
		t.Parallel()
		runErr := errors.New("squash: relation not found")
		var stdout, stderr bytes.Buffer
		code := Command(t.Context(), valid, &stdout, &stderr, func(context.Context, Config) error {
			return runErr
		})
		if code != 1 || !strings.Contains(stderr.String(), runErr.Error()) || stdout.Len() != 0 {
			t.Fatalf("failed run: code %d, stdout %q, stderr %q, want 1, no stdout and the error on stderr", code, stdout.String(), stderr.String())
		}
	})
}
