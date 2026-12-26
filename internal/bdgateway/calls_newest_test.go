package bdgateway

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestReadNewestCalls(t *testing.T) {
	t.Parallel()
	at := func(s int) time.Time { return callLogBase.Add(time.Duration(s) * time.Second) }
	dir := t.TempDir()
	writeCallLog(t, dir, callLine(t, at(1), "root-1"), callLine(t, at(5), "root-5"))
	writePodLog(t, dir, "pod-a", callLine(t, at(4), "a-4"), callLine(t, at(2), "a-2"))
	writePodLog(t, dir, "pod-b", callLine(t, at(0), "b-0"), callLine(t, at(3), "b-3"), callLine(t, at(6), "b-6"))
	got, err := ReadNewestCalls(dir, at(1), 3)
	if err != nil {
		t.Fatalf("ReadNewestCalls: %v", err)
	}
	if want := []string{"a-4", "root-5", "b-6"}; !slices.Equal(callers(got), want) {
		t.Errorf("callers = %v, want %v", callers(got), want)
	}
}

func TestReadNewestCallsRefusals(t *testing.T) {
	t.Parallel()
	unreadable := t.TempDir()
	if err := os.Mkdir(filepath.Join(unreadable, DefaultCallLogName), 0o755); err != nil {
		t.Fatalf("make unreadable log: %v", err)
	}
	for _, tc := range []struct {
		name, dir string
		limit     int
	}{{"empty dir", "", 10}, {"limit zero", t.TempDir(), 0}, {"unreadable log", unreadable, 10}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ReadNewestCalls(tc.dir, time.Time{}, tc.limit)
			if err == nil {
				t.Errorf("ReadNewestCalls = %v, want a refusal", callers(got))
			}
			if len(got) != 0 {
				t.Errorf("entries = %v, want none", callers(got))
			}
		})
	}
}
