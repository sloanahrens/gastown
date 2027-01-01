package cmd

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	if err := landGateStatsRun(func() (string, error) { return town, nil }, &out, since, false); err != nil {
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
		err := landGateStatsRun(func() (string, error) { return town, nil }, new(strings.Builder), &bad, false)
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
		err := landGateStatsRun(func() (string, error) { return badTown, nil }, new(strings.Builder), nil, false)
		if err == nil || !strings.Contains(err.Error(), "gate-runs.jsonl") {
			t.Fatalf("failed read err = %v, want an error naming the log", err)
		}
	})
	t.Run("town not resolved", func(t *testing.T) {
		t.Parallel()
		err := landGateStatsRun(func() (string, error) { return "", errors.New("no town") }, new(strings.Builder), nil, false)
		if err == nil || !strings.Contains(err.Error(), "resolving the town") {
			t.Fatalf("town error = %v, want resolving the town", err)
		}
	})
	t.Run("unwritable output", func(t *testing.T) {
		t.Parallel()
		err := landGateStatsRun(func() (string, error) { return town, nil }, refusingWriter{err: errors.New("disk full")}, nil, false)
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

func TestLandGateStatsJSON(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, town string) landGateStatsReport {
		t.Helper()
		var out strings.Builder
		if err := landGateStatsRun(func() (string, error) { return town, nil }, &out, nil, true); err != nil {
			t.Fatalf("landGateStatsRun --json: %v", err)
		}
		var got landGateStatsReport
		if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
			t.Fatalf("decoding JSON: %v\n%s", err, out.String())
		}
		return got
	}
	t.Run("matches the table", func(t *testing.T) {
		t.Parallel()
		town := landGateStatsFixture(t)
		got := run(t, town)
		table := landGateStatsOut(t, town, nil)
		if got.Runs != 6 || got.Failed != 5 || got.Unreadable != 1 {
			t.Errorf("totals = %d runs, %d failed, %d unreadable; want 6, 5, 1", got.Runs, got.Failed, got.Unreadable)
		}
		if want := "gate stats: " + got.Oldest + " to " + got.Newest + " "; !strings.Contains(table, want) {
			t.Errorf("table does not show the JSON window %q:\n%s", want, table)
		}
		want := []landGateStatsRow{
			{"gastown", "lint", 2}, {"gastown", "not recorded", 1},
			{"longeye", "build", 1}, {"longeye", "test", 1},
		}
		if !slices.Equal(got.Counts, want) {
			t.Errorf("counts = %+v, want %+v", got.Counts, want)
		}
		for _, row := range got.Counts {
			if c := landGateStatsCount(table, row.Rig, row.FailedCheck); c != strconv.Itoa(row.Count) {
				t.Errorf("table %s %s = %q, JSON says %d", row.Rig, row.FailedCheck, c, row.Count)
			}
		}
	})
	t.Run("no records", func(t *testing.T) {
		t.Parallel()
		got := run(t, t.TempDir())
		if got.Runs != 0 || got.Failed != 0 || got.Unreadable != 0 {
			t.Errorf("totals = %d runs, %d failed, %d unreadable; want zero", got.Runs, got.Failed, got.Unreadable)
		}
		if got.Counts == nil || len(got.Counts) != 0 {
			t.Errorf("counts = %#v, want an empty list, not null", got.Counts)
		}
		if got.Oldest != "" || got.Newest != "" {
			t.Errorf("window = %q to %q, want empty", got.Oldest, got.Newest)
		}
	})
	t.Run("unwritable output", func(t *testing.T) {
		t.Parallel()
		err := landGateStatsRun(func() (string, error) { return t.TempDir(), nil }, refusingWriter{err: errors.New("disk full")}, nil, true)
		if err == nil || !strings.Contains(err.Error(), "writing the gate stats report") {
			t.Fatalf("--json write err = %v, want the report write error", err)
		}
	})
}

func landGateStatsDecode(t *testing.T, town string, since *string) landGateStatsReport {
	t.Helper()
	var out strings.Builder
	if err := landGateStatsRun(func() (string, error) { return town, nil }, &out, since, true); err != nil {
		t.Fatalf("landGateStatsRun --json: %v", err)
	}
	var got landGateStatsReport
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatalf("decoding JSON: %v\n%s", err, out.String())
	}
	return got
}

func TestLandGateStatsJSONFailedTests(t *testing.T) {
	t.Parallel()
	town := landGateStatsWrite(t,
		`{"ts":"2026-12-31T10:00:00Z","rig":"gastown","failed_tests_read":"named","failed_tests_dropped":2,"failed_tests":[{"pkg":"p/cmd","test":"TestA","on_base":"yes","file_changed":"no"},{"pkg":"p/land","test":"TestB","file_changed":"yes"}]}`,
		`{"ts":"2026-12-31T11:00:00Z","rig":"gastown","failed_tests_read":"named","failed_tests":[{"pkg":"p/cmd","test":"TestA","file_changed":"yes"}]}`,
		`{"ts":"2026-12-31T12:00:00Z","rig":"longeye","failed_tests_read":"none_named","failed_tests_dropped":1}`,
		`{"ts":"2026-12-31T13:00:00Z","rig":"longeye","failed_tests_read":"log_unreadable"}`,
		`{"ts":"2026-12-31T14:00:00Z","rig":"gastown"}`,
	)
	got := landGateStatsDecode(t, town, nil)
	wantRead := map[string]int{"named": 2, "none_named": 1, "log_unreadable": 1, "not_recorded": 1}
	if !maps.Equal(got.TestsRead, wantRead) || got.TestsDropped != 3 {
		t.Errorf("tests_read = %v, tests_dropped = %d; want %v and 3", got.TestsRead, got.TestsDropped, wantRead)
	}
	if want := []landGateStatsTest{
		{Rig: "gastown", Pkg: "p/cmd", Test: "TestA", Runs: 2, OnBaseUnchanged: 1}, {Rig: "gastown", Pkg: "p/land", Test: "TestB", Runs: 1},
	}; !slices.Equal(got.Tests, want) {
		t.Errorf("tests = %+v, want %+v", got.Tests, want)
	}
}

func TestLandGateStatsJSONFailedTestOrderAndDuplicate(t *testing.T) {
	t.Parallel()
	town := landGateStatsWrite(t,
		`{"ts":"2026-12-31T10:00:00Z","rig":"beta","failed_tests":[{"pkg":"a","test":"TestA"}]}`,
		`{"ts":"2026-12-31T11:00:00Z","rig":"alpha","failed_tests":[{"pkg":"b","test":"TestA"}]}`,
		`{"ts":"2026-12-31T12:00:00Z","rig":"alpha","failed_tests":[{"pkg":"a","test":"TestZ"}]}`,
		`{"ts":"2026-12-31T13:00:00Z","rig":"alpha","failed_tests":[{"pkg":"a","test":"TestA"},{"pkg":"a","test":"TestA"}]}`,
	)
	got := landGateStatsDecode(t, town, nil)
	if want := []landGateStatsTest{
		{Rig: "alpha", Pkg: "a", Test: "TestA", Runs: 1}, {Rig: "alpha", Pkg: "a", Test: "TestZ", Runs: 1},
		{Rig: "alpha", Pkg: "b", Test: "TestA", Runs: 1}, {Rig: "beta", Pkg: "a", Test: "TestA", Runs: 1},
	}; !slices.Equal(got.Tests, want) {
		t.Errorf("tests = %+v, want %+v", got.Tests, want)
	}
}

func TestLandGateStatsJSONFailedTestExcludes(t *testing.T) {
	t.Parallel()
	town := landGateStatsWrite(t,
		`{"ts":"2026-12-30T10:00:00Z","rig":"gastown","failed_tests_read":"named","failed_tests_dropped":4,"failed_tests":[{"pkg":"p","test":"TestOld","on_base":"yes","file_changed":"no"}]}`,
		`{"ts":"2026-12-31T10:00:00Z","rig":"gastown","passed":true,"failed_tests_read":"named","failed_tests_dropped":5,"failed_tests":[{"pkg":"p","test":"TestPassed","on_base":"yes","file_changed":"no"}]}`,
		`{"ts":"2026-12-31T11:00:00Z","rig":"gastown","failed_tests_read":"none_named"}`,
	)
	since := "2026-12-31T00:00:00Z"
	got := landGateStatsDecode(t, town, &since)
	wantRead := map[string]int{"named": 0, "none_named": 1, "log_unreadable": 0, "not_recorded": 0}
	if got.Failed != 1 || !maps.Equal(got.TestsRead, wantRead) || got.TestsDropped != 0 {
		t.Errorf("failed = %d, tests_read = %v, tests_dropped = %d; want 1, %v and 0", got.Failed, got.TestsRead, got.TestsDropped, wantRead)
	}
	if got.Tests == nil || len(got.Tests) != 0 {
		t.Errorf("tests = %#v, want an empty list, not null", got.Tests)
	}
}

// landGateStatsLines returns each non-blank table line with its fields joined by one space,
// so a test can compare a tab-aligned row without counting padding.
func landGateStatsLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			lines = append(lines, strings.Join(f, " "))
		}
	}
	return lines
}

func TestLandGateStatsTableFailedTests(t *testing.T) {
	t.Parallel()
	town := landGateStatsWrite(t,
		`{"ts":"2026-12-31T10:00:00Z","rig":"gastown","failed_tests_read":"named","failed_tests":[{"pkg":"p/cmd","test":"TestA","on_base":"yes","file_changed":"no"}]}`,
		`{"ts":"2026-12-31T11:00:00Z","rig":"gastown","failed_tests_read":"named","failed_tests":[{"pkg":"p/cmd","test":"TestA","on_base":"yes","file_changed":"yes"},{"pkg":"p/land","test":"TestB","on_base":"no","file_changed":"no"}]}`,
		`{"ts":"2026-12-31T12:00:00Z","rig":"gastown","failed_tests_read":"none_named","failed_tests_dropped":2}`,
	)
	lines := landGateStatsLines(landGateStatsOut(t, town, nil))
	read := "Failed tests read: named 2, none_named 1, log_unreadable 0, not recorded 0; tests dropped 2"
	i := slices.Index(lines, read)
	if i < 0 {
		t.Fatalf("no read line %q in output:\n%s", read, strings.Join(lines, "\n"))
	}
	want := []string{
		read,
		"Rig Package Test Runs On base, file unchanged",
		"gastown p/cmd TestA 2 1",
		"gastown p/land TestB 1 0",
	}
	if !slices.Equal(lines[i:], want) {
		t.Errorf("lines after the read line = %q, want %q", lines[i:], want)
	}
}

func TestLandGateStatsTableNoNamedTest(t *testing.T) {
	t.Parallel()
	town := landGateStatsWrite(t,
		`{"ts":"2026-12-31T10:00:00Z","rig":"gastown","failed_check":"lint","failed_tests_read":"log_unreadable"}`,
		`{"ts":"2026-12-31T11:00:00Z","rig":"longeye","failed_tests_read":"none_named","failed_tests_dropped":1}`,
	)
	out := landGateStatsOut(t, town, nil)
	read := "Failed tests read: named 0, none_named 1, log_unreadable 1, not recorded 0; tests dropped 1"
	if !slices.Contains(landGateStatsLines(out), read) {
		t.Errorf("output lacks the read line %q:\n%s", read, out)
	}
	if strings.Contains(out, "Package") {
		t.Errorf("output has a test header with no named test:\n%s", out)
	}
}
