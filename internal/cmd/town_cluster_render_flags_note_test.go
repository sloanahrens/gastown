package cmd

import (
	"errors"
	"io/fs"
	"testing"
	"time"
)

// noteFileInfo is a stat result for a recorded-flags file with a fixed
// modification time, so the note's formatting is tested without a file.
type noteFileInfo struct {
	modTime time.Time
}

func (noteFileInfo) Name() string         { return renderFlagsRelPath }
func (noteFileInfo) Size() int64          { return 0 }
func (noteFileInfo) Mode() fs.FileMode    { return 0o644 }
func (noteFileInfo) IsDir() bool          { return false }
func (noteFileInfo) Sys() any             { return nil }
func (i noteFileInfo) ModTime() time.Time { return i.modTime }

func TestRecordedFlagsNote(t *testing.T) {
	t.Parallel()

	const path = "/t/gastown/deploy/values/render-flags.json"

	// Two hours ahead of UTC, so a note that formats the local time rather
	// than converting it names the wrong hour and offset.
	zone := time.FixedZone("", 2*60*60)
	statErr := errors.New("stat " + path + ": permission denied")

	cases := []struct {
		name string
		stat func(string) (fs.FileInfo, error)
		want string
	}{
		{
			name: "modification time is the file's, in UTC",
			stat: func(string) (fs.FileInfo, error) {
				return noteFileInfo{modTime: time.Date(2026, 12, 4, 21, 40, 12, 0, zone)}, nil
			},
			want: "recorded render flags: " + path + ", modified 2026-12-04T19:40:12Z",
		},
		{
			name: "unreadable modification time",
			stat: func(string) (fs.FileInfo, error) { return nil, statErr },
			want: "recorded render flags: " + path + ", modified time unreadable: " + statErr.Error(),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := recordedFlagsNote(path, tc.stat)
			if got != tc.want {
				t.Fatalf("recordedFlagsNote(%q) = %q, want %q", path, got, tc.want)
			}
		})
	}
}
