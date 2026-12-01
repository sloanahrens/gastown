package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/dashboard"
)

// doltWriteDeltas turns the gateway's cumulative writes-per-actor counters into
// the writes between two reads (row (3) of the operator's 2026-11-18 list, gt-e14l54).
// The panel reads on several goroutines, so a read holds the lock.
type doltWriteDeltas struct {
	mu   sync.Mutex
	seen bool
	prev map[string]uint64
}

// rebase takes writes as the counters' baseline without counting anything: the
// read after a gap too long to place its writes in time (gt-tiwtir).
func (w *doltWriteDeltas) rebase(writes map[string]uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen, w.prev = true, writes
}

// add counts what each actor wrote since the previous read into buckets under
// its name at at. The first read adds nothing, since the counters began before
// the dashboard did; a counter that went down (the gateway restarted) adds the
// new count; an actor first seen on a later read adds its count.
func (w *doltWriteDeltas) add(buckets *dashboard.Buckets, at time.Time, writes map[string]uint64) {
	// Buckets drops a count dated more than a minute after its latest time, and
	// only a Series call moves that time to the read: a read five minutes after the
	// last would lose its deltas, so the read time is shown to the buckets first.
	buckets.Series(at, "")
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen {
		for actor, now := range writes {
			delta := now
			if before := w.prev[actor]; now >= before {
				delta = now - before
			}
			buckets.Add(at, actor, int(delta))
		}
	}
	w.seen, w.prev = true, writes
}

// doltWritesLimit is how many actors the section lists, and doltWritesBucket the
// width of a dashboard.Buckets bucket. The overflow key "(other)" (the actors past
// the 64th) is not an actor: it takes none of the six places and follows them on its
// own line when it wrote anything.
const (
	doltWritesLimit  = 6
	doltWritesBucket = 10 * time.Minute
)

// doltWritesTitle and doltWritesNoActorsNote are the section's title and the note it
// carries when the stats answer has no per-actor counts.
const (
	doltWritesTitle        = "bd writes by caller and verb"
	doltWritesNoActorsNote = "the gateway's stats carry no per-actor counts, so the actor rows are left out"
)

// doltWritesStats reads the gateway's writes per actor, cumulative since its start.
// A nil map means the answer carried no actors; an empty one, actors that wrote
// nothing.
type doltWritesStats func(ctx context.Context) (map[string]uint64, error)

// doltWritesSection is the panel's "writes" section: the busiest actors by writes
// per minute (row (3) of the operator's 2026-11-18 list, gt-tiwtir). The stats
// reader and the clock are injected.
type doltWritesSection struct {
	stats   doltWritesStats
	now     func() time.Time
	deltas  doltWriteDeltas
	buckets dashboard.Buckets

	mu    sync.Mutex
	first time.Time // where the observed span starts: the first read, or the read after a gap
	last  time.Time // the previous read, zero before the first
}

func newDoltWritesSection(stats doltWritesStats, now func() time.Time) *doltWritesSection {
	return &doltWritesSection{stats: stats, now: now}
}

func init() {
	registerDoltSection("writes", newDoltWritesReader(os.Getenv))
}

// newDoltWritesReader is the section's registered read: the pusher the dashboard
// already reads the gateway with, built from BD_GATEWAY_URL and
// BD_GATEWAY_TOKEN_FILE, and its stats adapted to per-actor writes.
func newDoltWritesReader(getenv func(string) string) doltSectionRead {
	pusher := bdGatewayPusherFromEnv(getenv)
	return newDoltWritesSection(doltWritesFromStats(pusher.Stats), time.Now).read
}

// doltWritesFromStats adapts the gateway's stats read to the section's per-actor
// writes: each actor's cumulative writes, keyed by actor. An answer with no
// actors (nil) is an error rather than an empty table, so the section draws
// unreadable and says why; an empty map is a gateway whose actors wrote nothing.
// A failed call is returned as it came, so the reader's error is the pusher's
// own (gt-r94yc3).
func doltWritesFromStats(stats func(ctx context.Context) (bdgateway.GatewayStats, error)) doltWritesStats {
	return func(ctx context.Context) (map[string]uint64, error) {
		answer, err := stats(ctx)
		if err != nil {
			return nil, err
		}
		if answer.Actors == nil {
			return nil, errors.New("the gateway's stats report no actors")
		}
		writes := make(map[string]uint64, len(answer.Actors))
		for actor, counts := range answer.Actors {
			writes[actor] = counts.Writes
		}
		return writes, nil
	}
}

// read adds what the actors wrote since the last read and lists the six busiest
// by writes per minute over the current ten-minute bucket and the one before it,
// divided by the minutes observed inside that span: the span starts at the earlier
// bucket's start or the first read, whichever is later, so a dashboard that has
// run five minutes does not report a twenty-minute average. An actor that wrote
// nothing in the span is not listed. A read more than one bucket after the previous
// one counts nothing and restarts the span, since the timing of its writes is
// unknown: a sparse dashboard under-reports rather than misattributes.
func (s *doltWritesSection) read(ctx context.Context, _ time.Time) (dashboard.DoltSection, error) {
	writes, err := s.stats(ctx)
	if err != nil {
		return dashboard.DoltSection{}, err
	}
	if writes == nil {
		// The answer carried no per-actor counts (a gateway from before they
		// existed): there are no actor rows to draw, and the note says why rather
		// than showing an empty table as a quiet gateway (gt-usakr9).
		return dashboard.DoltSection{Title: doltWritesTitle, Note: doltWritesNoActorsNote}, nil
	}
	now := s.now()
	s.mu.Lock()
	gap := !s.last.IsZero() && now.Sub(s.last) > doltWritesBucket
	if s.first.IsZero() || gap {
		s.first = now
	}
	first := s.first
	s.last = now
	s.mu.Unlock()
	if gap {
		// More than a bucket since the last read: the writes since then cannot be
		// placed in time, so they count nothing and the span restarts here.
		s.deltas.rebase(writes)
	} else {
		s.deltas.add(&s.buckets, now, writes)
	}

	spanStart := now.Truncate(doltWritesBucket).Add(-doltWritesBucket)
	if first.After(spanStart) {
		spanStart = first
	}
	minutes := now.Sub(spanStart).Minutes()
	type row struct {
		actor string
		rate  float64
	}
	var rows []row
	var other *row
	for _, actor := range s.buckets.Keys() {
		series := s.buckets.Series(now, actor)
		if total := series[len(series)-1] + series[len(series)-2]; total > 0 && minutes > 0 {
			if r := (row{actor, float64(total) / minutes}); actor == "(other)" {
				other = &r
			} else {
				rows = append(rows, r)
			}
		}
	}
	slices.SortFunc(rows, func(a, b row) int {
		return cmp.Or(cmp.Compare(b.rate, a.rate), strings.Compare(a.actor, b.actor))
	})
	if len(rows) > doltWritesLimit {
		rows = rows[:doltWritesLimit]
	}
	if other != nil {
		rows = append(rows, *other)
	}
	hour, peak := doltWritesHourAndPeak(&s.buckets, now)
	out := dashboard.DoltSection{Title: doltWritesTitle, Head: []string{"actor", "writes/min"},
		Note: fmt.Sprintf("last hour: %d writes; peak 10-minute bucket of the last 24 hours: %d", hour, peak)}
	for _, r := range rows {
		out.Rows = append(out.Rows, []string{r.actor, strconv.FormatFloat(r.rate, 'f', 1, 64)})
	}
	return out, nil
}

// doltWritesHourAndPeak totals the writes of every key (the overflow "(other)"
// included) per bucket: the hour is the six newest buckets and the peak the
// largest bucket of the 24 hours (gt-tq82en).
func doltWritesHourAndPeak(b *dashboard.Buckets, now time.Time) (hour, peak int) {
	var totals []int
	for _, key := range b.Keys() {
		series := b.Series(now, key)
		if totals == nil {
			totals = make([]int, len(series))
		}
		for i, n := range series {
			totals[i] += n
		}
	}
	for i, n := range totals {
		if i >= len(totals)-6 {
			hour += n
		}
		peak = max(peak, n)
	}
	return hour, peak
}
