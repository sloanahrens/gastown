package cmd

import (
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
