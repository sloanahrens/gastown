package peopleeater

import (
	"errors"
	"io/fs"
	"os"
	"reflect"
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
}

func TestReadWeeklyRefusesMissingAndBadFiles(t *testing.T) {
	t.Parallel()
	if _, err := ReadWeekly(""); !errors.Is(err, fs.ErrNotExist) {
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
