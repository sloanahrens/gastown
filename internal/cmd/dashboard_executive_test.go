package cmd

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/peopleeater"
)

// TestExecutiveFetchReadsTheRecordedReport: a town with no token file and no patrol config draws the recorded report with its fetched_at.
func TestExecutiveFetchReadsTheRecordedReport(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	at := time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)
	rec := peopleeater.WeeklyRecord{At: at, Weekly: peopleeater.Weekly{Month: "2026-12", CommittedMicros: 1, CapMicros: 100}}
	if err := peopleeater.WriteWeekly(root, rec); err != nil {
		t.Fatalf("write the weekly record: %v", err)
	}
	view := dashboard.NewExecutiveReader(executiveFetch(root)).Read(context.Background())
	if view.Note != "" || view.Month != "2026-12" || view.CapMicros != 100 || !view.FetchedAt.Equal(at) {
		t.Errorf("view = %+v; want the 2026-12 report with fetched_at %v and no note", view, at)
	}
}

// TestExecutiveFetchSaysNoReportYet: a town with no recorded report shows the no-report note, not an empty panel.
func TestExecutiveFetchSaysNoReportYet(t *testing.T) {
	t.Parallel()
	view := dashboard.NewExecutiveReader(executiveFetch(t.TempDir())).Read(context.Background())
	const want = "reading failed: no weekly report recorded yet"
	if view.Note != want || view.Month != "" || !view.FetchedAt.IsZero() {
		t.Errorf("view = %+v; want only the note %q", view, want)
	}
}

// TestExecutiveFetchSaysABadFile: a recorded file that is not JSON, or cannot be read, shows a reading failed note.
func TestExecutiveFetchSaysABadFile(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		damage func(path string) error
	}{
		{"not JSON", func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) }},
		{"unreadable", func(path string) error { return os.Mkdir(path, 0o700) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			path := peopleeater.WeeklyPath(root)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatalf("make the weekly directory: %v", err)
			}
			if err := tt.damage(path); err != nil {
				t.Fatalf("damage the weekly file: %v", err)
			}
			view := dashboard.NewExecutiveReader(executiveFetch(root)).Read(context.Background())
			if !strings.HasPrefix(view.Note, "reading failed: ") || strings.Contains(view.Note, "no weekly report") || view.Month != "" {
				t.Errorf("view = %+v; want a reading failed note and no report", view)
			}
		})
	}
}

// TestWithExecutive: withExecutive sets Executive to a read through the reader and changes no other field of the config.
func TestWithExecutive(t *testing.T) {
	t.Parallel()
	// fetch answers with a 2026-12 report and counts the reads it serves.
	fetch := func(calls *int) func(context.Context) (peopleeater.WeeklyRecord, error) {
		return func(context.Context) (peopleeater.WeeklyRecord, error) {
			*calls++
			return peopleeater.WeeklyRecord{Weekly: peopleeater.Weekly{Month: "2026-12", CapMicros: 100}}, nil
		}
	}

	t.Run("Executive returns the reader's view", func(t *testing.T) {
		t.Parallel()
		var calls int
		cfg := withExecutive(dashboard.Config{}, dashboard.NewExecutiveReader(fetch(&calls)))
		if cfg.Executive == nil {
			t.Fatal("Executive is nil; the hub would not poll the executive reader")
		}
		view := cfg.Executive(context.Background())
		if view == nil || view.Month != "2026-12" || view.CapMicros != 100 || calls != 1 {
			t.Errorf("Executive(ctx) = %+v after %d reads; want the 2026-12 view from one read", view, calls)
		}
	})

	t.Run("other fields are unchanged", func(t *testing.T) {
		t.Parallel()
		want := dashboard.Config{SpendReason: "not in cluster", BirdsDir: "/run/birds"}
		got := withExecutive(want, dashboard.NewExecutiveReader(fetch(new(int))))
		got.Executive = nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("config = %+v; want %+v with only Executive set", got, want)
		}
	})
}
