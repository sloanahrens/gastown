package dashboard

import (
	"context"
	"errors"
	"fmt"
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

// A raised alert that repeats a kept condition under another id is a line the
// page already holds, so it is not added and sends no alert event: one condition
// shows once. A key outside the cooldown, and another key, are added as before.
func TestHubDropsARaisedCopyOfAKeptEvent(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	const keptKey = "reject:gt-a:gate"
	cases := []struct {
		name  string
		bead  string
		now   time.Time
		rows  int  // State.Alerts rows with the raised key
		event bool // the page got an alert event
	}{
		{"a raised copy after the kept event inside the cooldown is dropped", "gt-a", base.Add(5 * time.Minute), 1, false},
		{"a raised copy before the kept event inside the cooldown is dropped", "gt-a", base.Add(-5 * time.Minute), 1, false},
		{"the same key outside the cooldown is added", "gt-a", base.Add(-20 * time.Minute), 2, true},
		{"the same key long after the kept event is added", "gt-a", base.Add(20 * time.Minute), 2, true},
		{"another key inside the cooldown is added", "gt-b", base.Add(time.Minute), 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var entries []Entry
			h := NewHub(Config{
				Now:        func() time.Time { return tc.now },
				KeptEvents: func() ([]Alert, error) { return []Alert{{ID: "kept", At: base, Key: keptKey}}, nil },
				Feed:       func() []Entry { out := entries; entries = nil; return out },
			})
			page, _ := h.Subscribe()
			defer h.Unsubscribe(page)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			h.Run(ctx) // loads the kept event, leaving no worker running
			entries = []Entry{{Kind: "landings", Text: fmt.Sprintf("[land] %s: rejected (gate): failed", tc.bead)}}
			h.pollFeed()

			st, err := fetchAPIState(h, context.Background())
			if err != nil {
				t.Fatalf("reading /api/state: %v", err)
			}
			raisedKey := "reject:" + tc.bead + ":gate"
			n := 0
			for _, a := range st.Alerts {
				if a.Key == raisedKey {
					n++
				}
			}
			if n != tc.rows {
				t.Errorf("State.Alerts holds %d rows for %q, want %d", n, raisedKey, tc.rows)
			}
			if got := strings.Contains(drainFrames(page), "event: alert"); got != tc.event {
				t.Errorf("the page got an alert event = %v, want %v", got, tc.event)
			}
		})
	}
}
