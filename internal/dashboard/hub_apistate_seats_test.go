package dashboard

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seatsHub seeds a hub with the held polecats rows and last seat read.
func seatsHub(summary func() Summary, held []Polecat, at, healthAt, now time.Time) *Hub {
	h := NewHub(Config{
		Summary: summary,
		Health:  func() Health { return Health{Line: "green", Verdict: "green", ReadAt: now} },
		Now:     func() time.Time { return now },
	})
	h.mu.Lock()
	h.polecats = held
	h.state.SummaryAt = at
	h.seatsAt = at
	if !healthAt.IsZero() {
		h.state.Health = Health{Line: "green", Verdict: "green", ReadAt: healthAt}
	}
	h.mu.Unlock()
	return h
}

// answerAPIState serves path through the hub's handler and decodes the answer.
func answerAPIState(t *testing.T, h *Hub, path string) State {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	h.Handler().ServeHTTP(rec, req)
	var st State
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
	return st
}

func TestAPIStateWithNoPageAndAnOldTableAnswersTheNextSeatRead(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := t0.Add(2 * time.Minute)
	held := []Polecat{{Rig: "gastown", Name: "gone", Bead: "gt-gone"}, {Rig: "gastown", Name: "reused", Bead: "gt-old"}}
	next := []Polecat{{Rig: "gastown", Name: "reused", Bead: "gt-new"}}
	h := seatsHub(func() Summary { return Summary{Polecats: next} }, held, t0, now, now)
	bound := boundTimer(h, false)
	ctx, stop := context.WithCancel(context.Background())
	wake := h.wakeChan() // taken before the request: Run takes its own in a goroutine and can lose the wake
	done := make(chan struct{})
	go func() { defer close(done); h.workFrom(ctx, nil, wake, time.Minute, h.pollSummary) }()
	t.Cleanup(func() { stop(); wantSignal(t, done, "the seat worker did not stop") })

	st := askAPIState(t, h, context.Background(), "the /api/state request did not answer")

	assert.Equal(t, next, st.Polecats, "the answer carries the seat read the request woke")
	assert.False(t, st.SeatsOld, "the seat read landed, so the table is not old")
	assert.Equal(t, []time.Duration{apiSeatsBound}, bound.asked, "an old table waits under apiSeatsBound")
}

func TestAPIStateWithNoHealthReaderAndAnOldTableWaitsForTheSeatRead(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := t0.Add(2 * time.Minute)
	next := []Polecat{{Rig: "gastown", Name: "reused", Bead: "gt-new"}}
	h := NewHub(Config{
		Summary: func() Summary { return Summary{Polecats: next} },
		Now:     func() time.Time { return now },
	})
	bound := &fakeBound{}
	h.after = func(d time.Duration) (<-chan time.Time, func()) {
		bound.asked = append(bound.asked, d)
		h.pollSummary()
		fire := make(chan time.Time, 1)
		fire <- time.Time{}
		return fire, func() { bound.stopped++ }
	}

	st := answerAPIState(t, h, "/api/state")

	assert.Equal(t, next, st.Polecats, "with no health reader the answer still carries the seat read")
	assert.False(t, st.SeatsOld, "the seat read landed, so the table is not old")
	assert.Equal(t, []time.Duration{apiSeatsBound}, bound.asked, "the old table waits for the seat read under apiSeatsBound")
}

func TestAPIStateSecondRequestWithinSummaryEveryWaitsForNoSeatRead(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := t0.Add(2 * time.Minute)
	held := []Polecat{{Rig: "gastown", Name: "held", Bead: "gt-held"}}
	cases := []struct {
		name       string
		seatsError bool
		healthAt   time.Time
	}{
		{"a failed seat read", true, time.Time{}},
		{"a bound that fires", false, now},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := seatsHub(func() Summary { return Summary{SeatsError: c.seatsError} }, held, t0, c.healthAt, now)
			bound := &fakeBound{}
			h.after = func(d time.Duration) (<-chan time.Time, func()) {
				bound.asked = append(bound.asked, d)
				if c.healthAt.IsZero() {
					h.pollHealth()
				}
				if c.seatsError {
					h.pollSummary()
				}
				fire := make(chan time.Time, 1)
				fire <- time.Time{}
				return fire, func() { bound.stopped++ }
			}
			first := answerAPIState(t, h, "/api/state")
			assert.True(t, first.SeatsOld, "the first request answers an old table")
			bound.asked = nil

			second := answerAPIState(t, h, "/api/state")

			assert.Equal(t, held, second.Polecats, c.name+": the second answer carries the held rows")
			assert.True(t, second.SeatsOld, c.name+": the table is still old")
			assert.NotContains(t, bound.asked, apiSeatsBound, c.name+": a second request within SummaryEvery does not wait for a seat read")
		})
	}
}

func TestAPIStateOldTableRows(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := t0.Add(2 * time.Minute)
	held := []Polecat{{Rig: "gastown", Name: "held", Bead: "gt-held"}}
	cases := []struct {
		name       string
		path       string
		at         time.Time
		healthAt   time.Time
		seatsError bool
		wantReads  int
		wantBound  time.Duration
		wantOld    bool
		wantLines  int
	}{
		{"a recent table waits for no seat read", "/api/state", now.Add(-time.Second), now, false, 0, apiStateBound, false, 0},
		{"a failed seat read answers the held rows", "/api/state", t0, time.Time{}, true, 1, apiSeatsBound, true, 1},
		{"the bound firing answers the held rows", "/api/state", t0, now, false, 0, apiSeatsBound, true, 1},
		{"wait=health with an old table answers after the health read", "/api/state?wait=health", t0, time.Time{}, false, 0, apiStateBound, true, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			h := seatsHub(func() Summary { reads++; return Summary{SeatsError: c.seatsError} }, held, c.at, c.healthAt, now)
			logs := &logCapture{}
			h.logf = logs.logf
			bound := &fakeBound{}
			h.after = func(d time.Duration) (<-chan time.Time, func()) {
				bound.asked = append(bound.asked, d)
				if c.healthAt.IsZero() {
					h.pollHealth()
				}
				if c.seatsError {
					h.pollSummary()
				}
				fire := make(chan time.Time, 1)
				fire <- time.Time{}
				return fire, func() { bound.stopped++ }
			}
			req := httptest.NewRequest("GET", c.path, nil)
			req.Host = "127.0.0.1:8787"
			rec := httptest.NewRecorder()
			h.Handler().ServeHTTP(rec, req)
			var st State
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
			assert.Equal(t, held, st.Polecats, c.name+": the answer rows")
			assert.Equal(t, now, st.Health.ReadAt, c.name+": the health read")
			assert.Equal(t, c.wantReads, reads, c.name+": the seat reads")
			assert.Equal(t, []time.Duration{c.wantBound}, bound.asked, c.name+": the wait bound")
			assert.Equal(t, c.wantOld, st.SeatsOld, c.name+": seats_old")
			assert.Len(t, logs.all(), c.wantLines, c.name+": the log lines")
		})
	}
}
