package battery

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/steveyegge/gastown/internal/lock"
)

type row struct {
	N int    `json:"n"`
	S string `json:"s,omitempty"`
}

// settle yields the processor so a goroutine that is not blocked can finish.
// The test policy bans timers in unit tests; a goroutine blocked on a lock
// stays blocked however long this yields.
func settle() {
	for range 1000 {
		runtime.Gosched()
	}
}

func TestBatteryLogAppendModesAndReadRecent(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "sub", "log.jsonl")
	for i := 1; i <= 5; i++ {
		if err := Append(path, row{N: i}); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("log mode = %v, %v, want 0600", fi.Mode(), err)
	}
	if fi, err := os.Stat(filepath.Dir(path)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("log dir mode = %v, %v, want 0700", fi.Mode(), err)
	}

	var got []row
	if err := ReadRecent(path, 3, &got); err != nil {
		t.Fatalf("ReadRecent: %v", err)
	}
	if len(got) != 3 || got[0].N != 3 || got[2].N != 5 {
		t.Errorf("last 3 = %+v, want 3,4,5 oldest first", got)
	}
	if err := ReadRecent(path, 50, &got); err != nil || len(got) != 5 {
		t.Errorf("last 50 = %d lines, %v, want all 5", len(got), err)
	}
}

func TestBatteryLogReadRecentMissingSkipsBadLinesAndRejectsBadTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	got := []row{{N: 9}}
	if err := ReadRecent(filepath.Join(dir, "none.jsonl"), 5, &got); err != nil || len(got) != 0 {
		t.Errorf("missing log = %+v, %v, want empty and no error", got, err)
	}

	path := filepath.Join(dir, "log.jsonl")
	body := `{"n":1}` + "\n" + `not json` + "\n\n" + `{"n":2}` + "\n" + `{"n":3` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// The bad lines are skipped before the last n are taken.
	if err := ReadRecent(path, 2, &got); err != nil || len(got) != 2 || got[0].N != 1 || got[1].N != 2 {
		t.Errorf("last 2 = %+v, %v, want the two parseable lines", got, err)
	}

	var notSlice row
	for _, bad := range []any{&notSlice, got, nil} {
		if err := ReadRecent(path, 2, bad); err == nil {
			t.Errorf("ReadRecent into %T succeeded, want an error", bad)
		}
	}
}

func TestBatteryLogAppendWaitsForTheLogLock(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "log.jsonl")
	const before = `{"n":0}` + "\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	release, ok, err := lock.FlockTryAcquire(path)
	if err != nil || !ok {
		t.Fatalf("taking the log lock = %v, %v, want held", ok, err)
	}

	done := make(chan error, 1)
	go func() { done <- Append(path, row{N: 1}) }()
	// A correct Append blocks on the held lock and returns only after release.
	// Without the lock it finishes during settle.
	settle()
	select {
	case err := <-done:
		t.Fatalf("Append returned while another holder had the log lock: %v", err)
	default:
	}
	if got, _ := os.ReadFile(path); string(got) != before {
		t.Fatalf("the log changed while another holder had the lock: %q", got)
	}

	release()
	if err := <-done; err != nil {
		t.Fatalf("Append after the lock was released: %v", err)
	}
	var got []row
	if err := ReadRecent(path, 5, &got); err != nil || len(got) != 2 || got[0].N != 0 || got[1].N != 1 {
		t.Errorf("log = %+v, %v, want the seeded line then the appended one", got, err)
	}
}

func TestBatteryLogAppendWaitsForAnInFlightLine(t *testing.T) {
	t.Parallel()
	// A writer that has put part of its line on disk holds the log lock until
	// the rest is written. An Append that did not wait would read that part as
	// a crash's partial line, and its newline would split the writer's line.
	path := filepath.Join(t.TempDir(), "log.jsonl")
	if err := os.WriteFile(path, []byte(`{"n":5`), 0o600); err != nil {
		t.Fatal(err)
	}
	release, ok, err := lock.FlockTryAcquire(path)
	if err != nil || !ok {
		t.Fatalf("taking the log lock = %v, %v, want held", ok, err)
	}

	done := make(chan error, 1)
	go func() { done <- Append(path, row{N: 1}) }()
	settle()
	select {
	case err := <-done:
		t.Fatalf("Append returned while a writer's line was in flight: %v", err)
	default:
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`,"s":"x"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-done; err != nil {
		t.Fatalf("Append after the lock was released: %v", err)
	}

	var got []row
	if err := ReadRecent(path, 5, &got); err != nil || len(got) != 2 || got[0].N != 5 || got[0].S != "x" || got[1].N != 1 {
		t.Errorf("log = %+v, %v, want the in-flight line whole, then the appended one", got, err)
	}
}
