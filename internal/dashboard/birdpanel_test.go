package dashboard

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A birds read with an answer sets the state's rows and marks the read: the
// rows when the reader has them, and no rows when the birds really went away.
// A read with no answer at all keeps the rows it last read and flags itself
// (gt-q6h8e).
func TestBirdPanelPollFollowsTheRead(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	rows := []BirdReport{
		{Bird: "dunlin", State: BirdReportFresh, Written: now.Add(-time.Hour), Summary: "the day in one line"},
		{Bird: "heron", State: BirdReportStale, Stale: true, Written: now.Add(-40 * time.Hour)},
	}
	read := rows
	h := NewHub(Config{
		Now:        func() time.Time { return now },
		BirdsEvery: time.Minute,
		Birds:      func() []BirdReport { return read },
	})

	h.pollBirds()
	st := h.State()
	if len(st.Birds) != 2 || st.Birds[0].Bird != "dunlin" || st.Birds[1].Bird != "heron" {
		t.Fatalf("the read's rows are not the state's: %+v", st.Birds)
	}
	if r := st.Reads[SourceBirds]; r.Error || r.At.IsZero() || r.Every <= 0 {
		t.Fatalf("a read that answered is flagged as failed: %+v", r)
	}

	// Every bird's report is gone: the reader answered with no rows, which is a
	// read that worked and found nobody rather than one that failed. The rows
	// the state held must not keep drawing birds that are not there.
	read = []BirdReport{}
	h.pollBirds()
	st = h.State()
	if len(st.Birds) != 0 {
		t.Errorf("a read with no rows kept the rows it held: %+v", st.Birds)
	}
	if r := st.Reads[SourceBirds]; r.Error {
		t.Errorf("a read with no rows is flagged as failed: %+v", r)
	}

	// A reader with no answer at all is a failed read: the rows stand, and the
	// read is flagged with its last good age so the pane ages them (gt-q6h8e).
	read = rows
	h.pollBirds()
	read = nil
	h.pollBirds()
	st = h.State()
	if len(st.Birds) != 2 || st.Birds[0].Bird != "dunlin" || st.Birds[1].Bird != "heron" {
		t.Fatalf("a read with no answer dropped the last rows: %+v", st.Birds)
	}
	if r := st.Reads[SourceBirds]; !r.Error || r.At.IsZero() {
		t.Errorf("a read with no answer is not flagged with its last good age: %+v", r)
	}
}

// A hub with no birds reader starts no poller: the run returns without a read,
// and the poll is a no-op rather than a read of nothing.
func TestBirdPanelWithNoReaderReadsNothing(t *testing.T) {
	t.Parallel()

	h := NewHub(Config{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.Run(ctx)
	h.pollBirds()
	st := h.State()
	if st.Birds != nil {
		t.Errorf("a hub with no birds reader drew rows: %+v", st.Birds)
	}
	if _, ok := st.Reads[SourceBirds]; ok {
		t.Errorf("a hub with no birds reader recorded a read: %+v", st.Reads[SourceBirds])
	}
}

// The rows travel to the page in the state's own JSON, under the fields the
// block reads, so a page opened against a running hub draws the rows it was
// sent rather than a picture only a test can see.
func TestBirdPanelStateEncodesTheRows(t *testing.T) {
	t.Parallel()

	written := time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC)
	st := State{Birds: []BirdReport{{
		Bird:          "dunlin",
		State:         BirdReportStale,
		Written:       written,
		Stale:         true,
		Summary:       "the day in one line",
		NeedsOperator: true,
		HasPage:       true,
		HasPrev:       true,
		PrevWritten:   written.Add(-24 * time.Hour),
	}}}
	payload, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	for _, want := range []string{
		`"birds":[`,
		`"bird":"dunlin"`,
		`"state":"stale"`,
		`"written":"2026-11-01T09:30:00Z"`,
		`"stale":true`,
		`"summary":"the day in one line"`,
		`"needs_operator":true`,
		`"has_page":true`,
		`"has_prev":true`,
		`"prev_written":"2026-10-31T09:30:00Z"`,
	} {
		if !strings.Contains(string(payload), want) {
			t.Errorf("the state payload has no %s: %s", want, payload)
		}
	}
}
