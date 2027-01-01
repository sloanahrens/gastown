package beads

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type escalationReadCall struct{ env, args []string }

// newEscalationReadBeads records each bd call; the --allow-stale probe is not recorded.
func newEscalationReadBeads(workDir, stdout string, runErr error) (*Beads, *[]escalationReadCall) {
	var calls []escalationReadCall
	run := func(_ context.Context, _ string, env, args []string) ([]byte, []byte, error) {
		if len(args) == 2 && args[0] == "--allow-stale" && args[1] == "version" {
			return []byte("Error: unknown flag: --allow-stale\n"), nil, nil
		}
		calls = append(calls, escalationReadCall{env: append([]string(nil), env...), args: append([]string(nil), args...)})
		return []byte(stdout), nil, runErr
	}
	return New(workDir, WithEnv([]string{}), WithEnvRunner(run)), &calls
}

// TestReadEscalationStore drives the per-store escalation read, so no bd runs.
// Dropping pinnedToBeadsDir breaks the rig BEADS_DIR check, and --limit=0 the args check.
func TestReadEscalationStore(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	rigStore := filepath.Join(t.TempDir(), ".beads")
	writeDatabaseMetadata(t, rigStore, "gt")
	assertListArgs := func(t *testing.T, args []string) {
		t.Helper()
		for _, want := range []string{"list", "--label=gt:escalation", "--status=open", "--include-infra", "--limit=0", "--json"} {
			if !slices.Contains(args, want) {
				t.Fatalf("bd args = %q, missing %q", args, want)
			}
		}
	}
	t.Run("rig store", func(t *testing.T) {
		t.Parallel()
		b, calls := newEscalationReadBeads(workDir, "[]", nil)
		got, err := readEscalationStore(b, escalationStore{Name: rigStore, BeadsDir: rigStore}, string(StatusOpen))
		if err != nil || len(got) != 0 || len(*calls) != 1 {
			t.Fatalf("readEscalationStore = %v, %v, %d calls; want no issues, no error, 1 call", got, err, len(*calls))
		}
		assertListArgs(t, (*calls)[0].args)
		if dir, ok := lastEnvValue((*calls)[0].env, "BEADS_DIR"); !ok || dir != rigStore {
			t.Errorf("BEADS_DIR = %q (set %v), want the rig store %q", dir, ok, rigStore)
		}
	})
	t.Run("town store", func(t *testing.T) {
		t.Parallel()
		b, calls := newEscalationReadBeads(workDir, "[]", nil)
		_, err := readEscalationStore(b, escalationStore{Name: "the town", BeadsDir: rigStore, Town: true}, string(StatusOpen))
		if err != nil || len(*calls) != 1 {
			t.Fatalf("readEscalationStore = %v, %d calls; want no error, 1 call", err, len(*calls))
		}
		assertListArgs(t, (*calls)[0].args)
		if dir, _ := lastEnvValue((*calls)[0].env, "BEADS_DIR"); dir == rigStore {
			t.Errorf("town store BEADS_DIR = %q, want routing, not the rig store dir", dir)
		}
	})
	for _, tc := range []struct {
		name, stdout string
		runErr       error
		want         string
	}{{"runner error", "", errors.New("bd list failed"), "bd list failed"},
		{"non-JSON output", "not json", nil, "parsing bd list output"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, _ := newEscalationReadBeads(workDir, tc.stdout, tc.runErr)
			got, err := readEscalationStore(b, escalationStore{BeadsDir: rigStore}, string(StatusOpen))
			if err == nil || got != nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("readEscalationStore = %v, %v; want no issues and an error matching %q", got, err, tc.want)
			}
		})
	}
	t.Run("two issues", func(t *testing.T) {
		t.Parallel()
		b, _ := newEscalationReadBeads(workDir, `[{"id":"gt-esc1"},{"id":"hq-esc2"}]`, nil)
		got, err := readEscalationStore(b, escalationStore{BeadsDir: rigStore}, string(StatusOpen))
		if err != nil || len(got) != 2 || got[0].ID != "gt-esc1" || got[1].ID != "hq-esc2" {
			t.Fatalf("readEscalationStore = %v, %d issues, %v; want gt-esc1 and hq-esc2", got, len(got), err)
		}
	})
}
