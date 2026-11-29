package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The hour's window follows the age of the last all-time export: all time when
// there has never been one or the last is over a week old, the last 30 days
// otherwise. The future row covers a marker written by a host whose clock runs
// ahead of this one.
func TestJevDatasetFrom(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		lastAllTime time.Time
		want        time.Time
	}{
		{
			name:        "never done reads all time",
			lastAllTime: time.Time{},
			want:        time.Time{},
		},
		{
			name:        "a week and a second old reads all time",
			lastAllTime: now.Add(-7*24*time.Hour - time.Second),
			want:        time.Time{},
		},
		{
			name:        "exactly a week old is not older than a week",
			lastAllTime: now.Add(-7 * 24 * time.Hour),
			want:        now.Add(-30 * 24 * time.Hour),
		},
		{
			name:        "six days old reads the last 30 days",
			lastAllTime: now.Add(-6 * 24 * time.Hour),
			want:        now.Add(-30 * 24 * time.Hour),
		},
		{
			name:        "a future time reads the last 30 days",
			lastAllTime: now.Add(24 * time.Hour),
			want:        now.Add(-30 * 24 * time.Hour),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := jevDatasetFrom(now, tt.lastAllTime)
			if !got.Equal(tt.want) {
				t.Errorf("jevDatasetFrom(now, lastAllTime=%v) = %v, want %v", tt.lastAllTime, got, tt.want)
			}
		})
	}
}

// The last all-time export's time lives in <dir>/all-time-at as one RFC 3339
// line. A marker that was never written is the zero time with no error; a
// marker that cannot be read or parsed is the zero time and an error naming its
// path, so the hour treats it as never done instead of trusting a bad time.
func TestReadJevAllTimeMarker(t *testing.T) {
	t.Parallel()
	line := "2026-11-22T03:04:05Z"
	want := time.Date(2026, 11, 22, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name    string
		prepare func(t *testing.T, dir string)
		want    time.Time
		wantErr bool
	}{
		{
			name: "an RFC 3339 line reads back as that time",
			prepare: func(t *testing.T, dir string) {
				t.Helper()
				writeJevAllTimeMarkerFile(t, dir, line+"\n")
			},
			want: want,
		},
		{
			name:    "a missing marker is the zero time with no error",
			prepare: func(t *testing.T, dir string) {},
		},
		{
			name: "a corrupt marker is the zero time and an error naming its path",
			prepare: func(t *testing.T, dir string) {
				t.Helper()
				writeJevAllTimeMarkerFile(t, dir, "not a time\n")
			},
			wantErr: true,
		},
		{
			name: "a marker that is a directory is the zero time and an error naming its path",
			prepare: func(t *testing.T, dir string) {
				t.Helper()
				if err := os.Mkdir(filepath.Join(dir, jevAllTimeMarkerName), 0o700); err != nil {
					t.Fatalf("make the marker a directory: %v", err)
				}
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tt.prepare(t, dir)
			path := filepath.Join(dir, jevAllTimeMarkerName)
			got, err := readJevAllTimeMarker(dir)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("readJevAllTimeMarker(%s) error = nil, want an error naming %s", dir, path)
				}
				if !strings.Contains(err.Error(), path) {
					t.Errorf("error %q does not name the marker path %s", err, path)
				}
				if !got.IsZero() {
					t.Errorf("readJevAllTimeMarker(%s) = %v with an error, want the zero time", dir, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("readJevAllTimeMarker(%s): %v", dir, err)
			}
			if !got.Equal(tt.want) {
				t.Errorf("readJevAllTimeMarker(%s) = %v, want %v", dir, got, tt.want)
			}
		})
	}
}

// writeJevAllTimeMarkerFile puts content at the marker path in dir, the layout
// readJevAllTimeMarker reads.
func writeJevAllTimeMarkerFile(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, jevAllTimeMarkerName), []byte(content), 0o600); err != nil {
		t.Fatalf("write the all-time marker: %v", err)
	}
}
