package peopleeater

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWriteWeeklyRoundTrips(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	want := WeeklyRecord{At: time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC),
		Weekly: Weekly{Month: "2026-12", CapMicros: 50000000, Cards: WeeklyCards{Approved: 3}}}
	if err := WriteWeekly(root, want); err != nil {
		t.Fatalf("WriteWeekly: %v", err)
	}
	got, err := ReadWeekly(root)
	if err != nil {
		t.Fatalf("ReadWeekly: %v", err)
	}
	if !got.At.Equal(want.At) || !reflect.DeepEqual(got.Weekly, want.Weekly) {
		t.Fatalf("ReadWeekly = %+v, want %+v", got, want)
	}
	info, err := os.Stat(WeeklyPath(root))
	if err != nil {
		t.Fatalf("stat weekly file: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("weekly file mode = %o, want 600", mode)
	}
	dir, err := os.Stat(filepath.Dir(WeeklyPath(root)))
	if err != nil || dir.Mode().Perm() != 0o700 {
		t.Fatalf("weekly directory = %v, %v, want mode 700", dir, err)
	}
}

func TestWriteWeeklyReportsAnUnwritableDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".runtime"), 0o700); err != nil {
		t.Fatalf("make .runtime: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".runtime", "people-eater"), nil, 0o600); err != nil {
		t.Fatalf("write regular file at the directory path: %v", err)
	}
	if err := WriteWeekly(root, WeeklyRecord{}); err == nil {
		t.Fatalf("WriteWeekly with a file at the directory path = nil, want an error")
	}
}

func TestWriteWeeklyReportsAFailedWrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(WeeklyPath(root), 0o700); err != nil {
		t.Fatalf("make a directory at WeeklyPath: %v", err)
	}
	if err := WriteWeekly(root, WeeklyRecord{}); err == nil {
		t.Fatalf("WriteWeekly with a directory at WeeklyPath = nil, want an error")
	}
}

func TestReadWeeklyRefusesMissingAndBadFiles(t *testing.T) {
	t.Parallel()
	if _, err := ReadWeekly(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadWeekly on a missing file: %v, want fs.ErrNotExist", err)
	}
	bad := t.TempDir()
	if err := WriteWeekly(bad, WeeklyRecord{}); err != nil {
		t.Fatalf("WriteWeekly: %v", err)
	}
	if err := os.WriteFile(WeeklyPath(bad), []byte("{"), 0o600); err != nil {
		t.Fatalf("write bad weekly file: %v", err)
	}
	if _, err := ReadWeekly(bad); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadWeekly on a file that is not JSON: %v, want a parse error", err)
	}
}

func TestRecordWeeklyWritesTheReport(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)
	client := weeklyAPI(t, http.StatusOK, `{"month":"2026-12","cap_micros":50000000,"cards":{"approved":3}}`)
	if err := RecordWeekly(context.Background(), client, testBase, testToken, root, now); err != nil {
		t.Fatalf("RecordWeekly: %v", err)
	}
	got, err := ReadWeekly(root)
	if err != nil {
		t.Fatalf("ReadWeekly: %v", err)
	}
	if !got.At.Equal(now) || got.Weekly.Month != "2026-12" || got.Weekly.CapMicros != 50000000 || got.Weekly.Cards.Approved != 3 {
		t.Fatalf("ReadWeekly = %+v, want At %v and the fetched report", got, now)
	}
}

func TestRecordWeeklyKeepsTheFileWhenTheFetchFails(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	earlier := WeeklyRecord{At: time.Date(2026, 12, 24, 20, 0, 0, 0, time.UTC),
		Weekly: Weekly{Month: "2026-11", CapMicros: 1}}
	if err := WriteWeekly(root, earlier); err != nil {
		t.Fatalf("WriteWeekly: %v", err)
	}
	client := weeklyAPI(t, http.StatusInternalServerError, "denied-body")
	err := RecordWeekly(context.Background(), client, testBase, testToken, root, time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC))
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("RecordWeekly error = %v, want an error without the token", err)
	}
	got, err := ReadWeekly(root)
	if err != nil {
		t.Fatalf("ReadWeekly: %v", err)
	}
	if !got.At.Equal(earlier.At) || !reflect.DeepEqual(got.Weekly, earlier.Weekly) {
		t.Fatalf("ReadWeekly = %+v, want the earlier record %+v unchanged", got, earlier)
	}
}

func TestRecordWeeklyReportsAnUnwritableFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".runtime"), 0o700); err != nil {
		t.Fatalf("make .runtime: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".runtime", "people-eater"), nil, 0o600); err != nil {
		t.Fatalf("write regular file at the directory path: %v", err)
	}
	client := weeklyAPI(t, http.StatusOK, `{"month":"2026-12","cap_micros":50000000}`)
	if err := RecordWeekly(context.Background(), client, testBase, testToken, root, time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)); err == nil {
		t.Fatalf("RecordWeekly with a file at the directory path = nil, want an error")
	}
}
