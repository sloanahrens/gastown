package dashboard

import (
	"testing"
	"time"
)

// An answered birds read sets the rows and marks the read; an empty answer
// empties them unflagged; a failed read keeps the last rows and flags the read.
func TestBirdPanelPollFollowsTheRead(t *testing.T) {
	t.Parallel()

	answer := []BirdReport{{Bird: "wren", State: "fresh"}}
	h := NewHub(Config{
		Now:   func() time.Time { return time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC) },
		Birds: func() []BirdReport { return answer },
	})
	h.pollBirds()
	if r, ok := h.State().Reads[SourceBirds]; !ok || r.Error || len(h.State().Birds) != 1 {
		t.Fatalf("an answered read: birds %+v, read %+v", h.State().Birds, r)
	}
	answer = nil
	h.pollBirds()
	if r := h.State().Reads[SourceBirds]; !r.Error || len(h.State().Birds) != 1 {
		t.Fatalf("a failed read: birds %+v, read %+v, want the last rows flagged", h.State().Birds, r)
	}
	answer = []BirdReport{}
	h.pollBirds()
	if r := h.State().Reads[SourceBirds]; r.Error || len(h.State().Birds) != 0 {
		t.Fatalf("an empty answer: birds %+v, read %+v, want no rows and no flag", h.State().Birds, r)
	}
}

// A hub with no birds reader has no rows and records no read.
func TestBirdPanelWithNoReaderReadsNothing(t *testing.T) {
	t.Parallel()

	h := NewHub(Config{})
	h.pollBirds()
	if st := h.State(); st.Birds != nil {
		t.Errorf("a hub with no birds reader carries %+v", st.Birds)
	} else if r, ok := st.Reads[SourceBirds]; ok {
		t.Errorf("a hub with no birds reader recorded a read: %+v", r)
	}
}

// Run starts the birds poller when a reader is wired; the test waits on the read
// itself, so it goes red if the wiring line in Run is removed.
func TestBirdPanelRunStartsPoller(t *testing.T) {
	t.Parallel()

	read := make(chan struct{}, 1)
	h := NewHub(Config{
		Birds: func() []BirdReport {
			select {
			case read <- struct{}{}:
			default:
			}
			return []BirdReport{{Bird: "wren", State: "fresh"}}
		},
		BirdsEvery: time.Millisecond,
	})
	runHub(t, h)
	page, _ := h.Subscribe()
	defer h.Unsubscribe(page)

	wantSignal(t, read, "Run never started the birds poller: the wired reader was not read")
}
