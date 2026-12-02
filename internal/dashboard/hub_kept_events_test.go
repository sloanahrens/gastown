package dashboard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A hub starts with the alerts the events file kept, served newest first and one
// per id, with no alert event; a nil or failed reader starts empty, logging once.
func TestHubLoadsKeptEvents(t *testing.T) {
	t.Parallel()
	at := func(minute int) time.Time { return time.Date(2026, 12, 2, 9, minute, 0, 0, time.UTC) }
	cases := []struct {
		name   string
		kept   func() ([]Alert, error)
		want   string
		logged int
	}{
		{"kept events load newest first, one per id", func() ([]Alert, error) {
			return []Alert{{ID: "b", At: at(2), Key: "b"}, {ID: "a", At: at(1), Key: "a-old"}, {ID: "a", At: at(3), Key: "a-new"}}, nil
		}, "a-new,b", 0},
		{"a nil reader starts empty", nil, "", 0},
		{"a failed read is logged once and starts empty", func() ([]Alert, error) { return nil, errors.New("unreadable events file") }, "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := NewHub(Config{KeptEvents: tc.kept, Now: func() time.Time { return at(5) }})
			logged := 0
			h.logf = func(string, ...any) { logged++ }
			page, _ := h.Subscribe()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			h.Run(ctx)
			if got := strings.Join(servedKeys(t, h), ","); got != tc.want {
				t.Errorf("State.Alerts keys = %q, want %q", got, tc.want)
			}
			if frames := drainFrames(page); strings.Contains(frames, "event: alert") {
				t.Errorf("a kept event reached the page as an alert: %q", frames)
			}
			if logged != tc.logged {
				t.Errorf("logged the kept-events read %d times, want %d", logged, tc.logged)
			}
		})
	}
}
