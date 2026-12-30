package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func landGateStatsWrite(t *testing.T, lines ...string) string {
	t.Helper()
	town := t.TempDir()
	dir := filepath.Join(town, ".runtime", "metrics")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gate-runs.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("writing gate-runs.jsonl: %v", err)
	}
	return town
}

func landGateStatsFixture(t *testing.T) string {
	return landGateStatsWrite(t,
		`{"ts":"2026-12-20T00:00:00Z","rig":"longeye","failed_check":"build"}`,
		`{"ts":"2026-12-20T10:00:00Z","rig":"gastown","failed_check":"lint"}`,
		`{"ts":"2026-12-20T11:00:00Z","rig":"gastown","passed":true,"failed_check":"lint"}`,
		`{"ts":"2026-12-20T12:00:00Z","rig":"gastown"}`,
		`{"ts":"2026-12-20T13:00:00Z","rig":"longeye","failed_check":"test"}`,
		`{"ts":"2026-12-20T14:00:00Z","rig":"gastown","failed_check":"lint"}`,
		"not a record",
	)
}

func landGateStatsOut(t *testing.T, town string, since *string) string {
	t.Helper()
	var out strings.Builder
	if err := landGateStatsRun(func() (string, error) { return town, nil }, &out, since); err != nil {
		t.Fatalf("landGateStatsRun: %v", err)
	}
	return out.String()
}

func landGateStatsCount(out, rig, check string) string {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == rig && strings.Contains(line, check) {
			return f[len(f)-1]
		}
	}
	return ""
}

func TestLandGateStatsCounts(t *testing.T) {
	t.Parallel()
	out := landGateStatsOut(t, landGateStatsFixture(t), nil)
	for _, want := range []string{
		"2026-12-20T00:00:00Z to 2026-12-20T14:00:00Z (current gate-runs file only)",
		"Runs: 6, Failed: 5",
		"Unreadable lines skipped: 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
	for _, want := range []struct{ rig, check, count string }{
		{"gastown", "lint", "2"}, {"gastown", "not recorded", "1"}, {"longeye", "build", "1"}, {"longeye", "test", "1"},
	} {
		if got := landGateStatsCount(out, want.rig, want.check); got != want.count {
			t.Errorf("%s %s = %q, want %q:\n%s", want.rig, want.check, got, want.count, out)
		}
	}
}

func TestLandGateStatsRefuses(t *testing.T) {
	t.Parallel()
	town := landGateStatsFixture(t)
	t.Run("since drops older", func(t *testing.T) {
		t.Parallel()
		since := "2026-12-20T11:00:00Z"
		out := landGateStatsOut(t, town, &since)
		if !strings.Contains(out, "Runs: 4, Failed: 3") || !strings.Contains(out, "2026-12-20T11:00:00Z to 2026-12-20T14:00:00Z") {
			t.Errorf("--since did not drop the older runs:\n%s", out)
		}
		if got := landGateStatsCount(out, "gastown", "lint"); got != "1" {
			t.Errorf("gastown lint = %q, want 1 after --since:\n%s", got, out)
		}
		if got := landGateStatsCount(out, "longeye", "build"); got != "" {
			t.Errorf("longeye build = %q, want it dropped by --since:\n%s", got, out)
		}
	})
	t.Run("bad since", func(t *testing.T) {
		t.Parallel()
		bad := "yesterday"
		err := landGateStatsRun(func() (string, error) { return town, nil }, new(strings.Builder), &bad)
		if err == nil || !strings.Contains(err.Error(), "--since") {
			t.Fatalf("bad --since err = %v, want an error naming --since", err)
		}
	})
	t.Run("failed read", func(t *testing.T) {
		t.Parallel()
		badTown := t.TempDir()
		if err := os.MkdirAll(filepath.Join(badTown, ".runtime", "metrics", "gate-runs.jsonl"), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		err := landGateStatsRun(func() (string, error) { return badTown, nil }, new(strings.Builder), nil)
		if err == nil || !strings.Contains(err.Error(), "gate-runs.jsonl") {
			t.Fatalf("failed read err = %v, want an error naming the log", err)
		}
	})
	t.Run("town not resolved", func(t *testing.T) {
		t.Parallel()
		err := landGateStatsRun(func() (string, error) { return "", errors.New("no town") }, new(strings.Builder), nil)
		if err == nil || !strings.Contains(err.Error(), "resolving the town") {
			t.Fatalf("town error = %v, want resolving the town", err)
		}
	})
	t.Run("unwritable output", func(t *testing.T) {
		t.Parallel()
		err := landGateStatsRun(func() (string, error) { return town, nil }, refusingWriter{err: errors.New("disk full")}, nil)
		if err == nil {
			t.Fatal("an unwritable output returned no error")
		}
	})
	t.Run("no runs", func(t *testing.T) {
		t.Parallel()
		out := landGateStatsOut(t, t.TempDir(), nil)
		if !strings.Contains(out, "no runs counted") || !strings.Contains(out, "Runs: 0, Failed: 0") {
			t.Errorf("empty log output:\n%s", out)
		}
	})
}
