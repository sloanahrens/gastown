package tiersweep

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestBudgetDue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		last time.Time
		want bool
	}{
		{"zero", time.Time{}, true},
		{"24 hours old", now.Add(-24 * time.Hour), true},
		{"future", now.Add(time.Hour), true},
		{"23 hours old", now.Add(-23 * time.Hour), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := BudgetDue(c.last, now); got != c.want {
				t.Errorf("BudgetDue(%v, %v) = %v, want %v", c.last, now, got, c.want)
			}
		})
	}
}

func TestBudgetRecordDue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		rec  BudgetRecord
		sha  string
		want bool
	}{
		{"unreadable new sha 5h59m", BudgetRecord{At: now.Add(-5*time.Hour - 59*time.Minute), SHA: "old", Unreadable: "x"}, "new", false},
		{"unreadable new sha 6h", BudgetRecord{At: now.Add(-6 * time.Hour), SHA: "old", Unreadable: "x"}, "new", true},
		{"unreadable same sha 7h", BudgetRecord{At: now.Add(-7 * time.Hour), SHA: "old", Unreadable: "x"}, "old", false},
		{"readable new sha 7h", BudgetRecord{At: now.Add(-7 * time.Hour), SHA: "old"}, "new", false},
		{"unreadable new sha 24h", BudgetRecord{At: now.Add(-24 * time.Hour), SHA: "old", Unreadable: "x"}, "new", true},
		{"readable same sha 24h", BudgetRecord{At: now.Add(-24 * time.Hour), SHA: "old"}, "old", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := c.rec.Due(c.sha, now); got != c.want {
				t.Errorf("Due(%q, %v) = %v, want %v for %+v", c.sha, now, got, c.want, c.rec)
			}
		})
	}
}

func TestBudgetRecord(t *testing.T) {
	t.Parallel()
	t.Run("written record reads back equal", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "dir", "budget.json")
		want := BudgetRecord{At: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC), SHA: "abc123", Over: []BudgetOver{{Package: "./internal/a", Kind: "cpu", Firm: true, Confirmed: true, Seconds: 12.5}}, Unreadable: "TIER: ./a took ? of wall time"}
		if err := WriteBudgetRecord(path, want); err != nil {
			t.Fatalf("WriteBudgetRecord: %v", err)
		}
		got, err := ReadBudgetRecord(path)
		if err != nil || !got.At.Equal(want.At) || got.SHA != want.SHA || !slices.Equal(got.Over, want.Over) || got.Unreadable != want.Unreadable {
			t.Errorf("ReadBudgetRecord = %+v, %v; want %+v", got, err, want)
		}
	})
	t.Run("missing file reads empty", func(t *testing.T) {
		t.Parallel()
		got, err := ReadBudgetRecord(filepath.Join(t.TempDir(), "absent.json"))
		if err != nil || !got.At.IsZero() || got.SHA != "" || len(got.Over) != 0 || got.Unreadable != "" {
			t.Errorf("ReadBudgetRecord of a missing file = %+v, %v; want the empty record and no error", got, err)
		}
	})
	t.Run("not a JSON object is an error", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{"not json", "null"} {
			path := filepath.Join(t.TempDir(), "budget.json")
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadBudgetRecord(path); err == nil {
				t.Errorf("ReadBudgetRecord(%q) returned no error", body)
			}
		}
	})
	t.Run("a path under a regular file is refused", func(t *testing.T) {
		t.Parallel()
		blocker := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(blocker, "budget.json")
		if _, err := ReadBudgetRecord(path); err == nil {
			t.Error("ReadBudgetRecord under a regular file returned no error")
		}
		if err := WriteBudgetRecord(path, BudgetRecord{}); err == nil {
			t.Error("WriteBudgetRecord under a regular file returned no error")
		}
	})
	t.Run("a read-only directory is refused", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "locked")
		if err := os.Mkdir(dir, 0o400); err != nil {
			t.Fatal(err)
		}
		if err := WriteBudgetRecord(filepath.Join(dir, "budget.json"), BudgetRecord{}); err == nil {
			t.Error("WriteBudgetRecord in a read-only directory returned no error")
		}
	})
	t.Run("an unencodable record is an error", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "budget.json")
		rec := BudgetRecord{Over: []BudgetOver{{Package: "./a", Seconds: math.NaN()}}}
		if err := WriteBudgetRecord(path, rec); err == nil {
			t.Error("WriteBudgetRecord of a NaN-seconds record returned no error")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("a failed WriteBudgetRecord left %s: %v", path, err)
		}
	})
	t.Run("a record that cannot replace a directory is an error", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "budget.json")
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := WriteBudgetRecord(path, BudgetRecord{}); err == nil {
			t.Error("WriteBudgetRecord over a directory returned no error")
		}
	})
}
