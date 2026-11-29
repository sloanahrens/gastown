package daemon

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/metrics"
)

// driftTick is the time the story point drift cases tick at.
var driftTick = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

// driftReading is a read of the measure with one reading and one weights name.
// The rank correlation is its own interval, so a case that names only a rho is
// as precise as that rho at both ends (gt-le1e09); a case whose interval is
// wider than its point uses driftReadingWithInterval.
func driftReading(rho float64, measurable bool, weights string) metrics.StoryPointsDriftRead {
	return metrics.StoryPointsDriftRead{
		Dir:     "/town/.runtime/metrics/2026-11-14",
		Weights: weights,
		Drift: metrics.StoryPointsDrift{
			N:       100,
			Current: metrics.StoryPointsDriftReading{N: 100, Rho: rho, Lo: rho, Hi: rho, Measurable: measurable},
		},
	}
}

// driftReadingWithInterval is a measurable read of the measure with one rank
// correlation, the interval it was taken with and one weights name.
func driftReadingWithInterval(rho, lo, hi float64, weights string) metrics.StoryPointsDriftRead {
	read := driftReading(rho, true, weights)
	read.Drift.Current.Lo = lo
	read.Drift.Current.Hi = hi
	return read
}

// driftRig is the fixture with the measure answering read.
// driftReadingWithAUC is driftReadingWithInterval with the AUC for beads over 20
// minutes measured, its 95% interval aucLo to aucHi.
func driftReadingWithAUC(rho, lo, hi, aucLo, aucHi float64) metrics.StoryPointsDriftRead {
	read := driftReadingWithInterval(rho, lo, hi, "v1")
	cur := &read.Drift.Current
	cur.LongMeasurable, cur.LongAUC, cur.LongLo, cur.LongHi = true, (aucLo+aucHi)/2, aucLo, aucHi
	return read
}

// driftReadingWithAUCPoint is driftReadingWithAUC with the AUC's point reading
// set to auc, so a case can give the point its own value.
func driftReadingWithAUCPoint(rho, lo, hi, auc, aucLo, aucHi float64) metrics.StoryPointsDriftRead {
	read := driftReadingWithAUC(rho, lo, hi, aucLo, aucHi)
	read.Drift.Current.LongAUC = auc
	return read
}

// TestStoryPointsDriftAttentionUsesTheFailingDecision: the collector raises the
// item by storyPointsDriftFailing, through both signals: an interval that
// reaches the bar raises nothing whatever the AUC says, a rank interval under
// the bar raises nothing while the AUC for over 20 minutes is not low, and one
// raises when both are (gt-o0brow).
func TestStoryPointsDriftAttentionUsesTheFailingDecision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		read   metrics.StoryPointsDriftRead
		raised int
	}{
		{"rank 0.16 to 0.50 with AUC 0.60 to 0.82", driftReadingWithAUC(0.34, 0.16, 0.50, 0.60, 0.82), 0},
		{"rank 0.10 to 0.40 with AUC 0.60 to 0.82", driftReadingWithAUC(0.25, 0.10, 0.40, 0.60, 0.82), 0},
		{"rank 0.10 to 0.40 with AUC 0.44 to 0.63", driftReadingWithAUC(0.25, 0.10, 0.40, 0.44, 0.63), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) { return tc.read, nil })
			if items := f.collect(t, f.src.collectStoryPointsDrift); len(items) != tc.raised {
				t.Errorf("raised %+v, want %d", items, tc.raised)
			}
		})
	}
}

func driftRig(t *testing.T, read func(time.Time) (metrics.StoryPointsDriftRead, error)) *attentionFixture {
	t.Helper()
	f := newAttentionFixture(t, driftTick)
	f.src.storyPointsDrift = read
	return f
}

// storyPointEvents is the events for one key.
func storyPointEvents(t *testing.T, f *attentionFixture, key string) []attention.Event {
	t.Helper()
	var out []attention.Event
	for _, e := range f.events(t) {
		if e.Key == key {
			out = append(out, e)
		}
	}
	return out
}

// TestStoryPointsDriftAttentionFixtureCarriesTheInterval: the fixture a drift
// case is built from carries the 95% interval beside the point reading, so a
// case that names only a rho is as precise as that rho at both ends, and a case
// that needs a wider interval gets back the three values it gave (gt-le1e09).
func TestStoryPointsDriftAttentionFixtureCarriesTheInterval(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		read        metrics.StoryPointsDriftRead
		rho, lo, hi float64
	}{
		{"the default helper is as precise as its rho", driftReading(0.42, true, "v3"), 0.42, 0.42, 0.42},
		{"the explicit helper carries the interval it was given", driftReadingWithInterval(0.31, 0.17, 0.47, "v1"), 0.31, 0.17, 0.47},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.read.Drift.Current
			if got.Rho != tc.rho || got.Lo != tc.lo || got.Hi != tc.hi {
				t.Errorf("reading = rho %v, lo %v, hi %v, want rho %v, lo %v, hi %v",
					got.Rho, got.Lo, got.Hi, tc.rho, tc.lo, tc.hi)
			}
		})
	}
}

// TestStoryPointsDriftAttentionRaisesOneItemNamingTheValueAndWeights: a reading
// of 0.42 raises one item, and the line the queue writes names the value, the
// weights the estimator runs and the extract it was read from.
func TestStoryPointsDriftAttentionRaisesOneItemNamingTheValueAndWeights(t *testing.T) {
	t.Parallel()
	f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
		return driftReading(0.42, true, "v3"), nil
	})

	items := f.collect(t, f.src.collectStoryPointsDrift)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one", items)
	}
	got := items[0]
	if got.Key != storyPointsDriftKey || got.Kind != attention.KindStoryPointsDrift {
		t.Errorf("item = %+v, want key %q and kind %q", got, storyPointsDriftKey, attention.KindStoryPointsDrift)
	}
	if got.Severity != attention.SeverityMedium {
		t.Errorf("severity = %q, want %q", got.Severity, attention.SeverityMedium)
	}
	for _, want := range []string{"0.42", "v3", "2026-11-14"} {
		if !strings.Contains(got.Summary, want) {
			t.Errorf("summary %q does not name %q", got.Summary, want)
		}
	}

	st := f.tick(t, driftTick)
	if _, ok := attention.Find(st, storyPointsDriftKey); !ok {
		t.Fatalf("the drift item did not reach the queue: %+v", st.Items)
	}
	raised := storyPointEvents(t, f, storyPointsDriftKey)
	if len(raised) != 1 || raised[0].State != attention.EventNew {
		t.Fatalf("events = %+v, want one raised line", raised)
	}
	if raised[0].Rule != attention.RuleStoryPointsDrift {
		t.Errorf("rule = %q, want %q", raised[0].Rule, attention.RuleStoryPointsDrift)
	}
	if raised[0].Handled != attention.HandledOperatorAction || raised[0].Wake {
		t.Errorf("flags = %+v, want operator_action and no wake", raised[0])
	}
}

// TestStoryPointsDriftAttentionSummaryNamesTheInterval: the item a reading under
// the bar raises names the 95% interval of the rank correlation beside the point
// reading, since the point alone reads as a firmer fall than the interval bears
// out.
func TestStoryPointsDriftAttentionSummaryNamesTheInterval(t *testing.T) {
	t.Parallel()
	f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
		return driftReadingWithInterval(0.31, 0.17, 0.47, "v1"), nil
	})

	items := f.collect(t, f.src.collectStoryPointsDrift)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one", items)
	}
	const want = "story points estimate drift: the 95% interval 0.17 to 0.47 of the rank correlation 0.31 over the last 100 landings of the 2026-11-14 extract lies wholly under 0.50; weights v1; AUC over 20-minute beads: not measurable"
	if got := items[0].Summary; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
}

// TestStoryPointsDriftAttentionSummaryNamesTheAUC: an AUC for beads over 20
// minutes follows the rank interval; a reading with no AUC keeps its summary
// (gt-yy8e7t).
func TestStoryPointsDriftAttentionSummaryNamesTheAUC(t *testing.T) {
	t.Parallel()
	const rank = "story points estimate drift: the 95% interval 0.17 to 0.47 of the rank correlation 0.31 over the last 100 landings of the 2026-11-14 extract lies wholly under 0.50"
	withAUC := driftReadingWithAUC(0.31, 0.17, 0.47, 0.44, 0.63)
	withAUC.Drift.Current.LongAUC = 0.58
	for _, tc := range []struct {
		name string
		read metrics.StoryPointsDriftRead
		want string
	}{
		{"with an AUC", withAUC, rank + "; AUC for over 20 minutes 0.58 (95% interval 0.44 to 0.63); weights v1; AUC over 20-minute beads: 0.44 to 0.63 (under 0.65)"},
		{"with no AUC", driftReadingWithInterval(0.31, 0.17, 0.47, "v1"), rank + "; weights v1; AUC over 20-minute beads: not measurable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
				return tc.read, nil
			})
			items := f.collect(t, f.src.collectStoryPointsDrift)
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one", items)
			}
			if got := items[0].Summary; got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestStoryPointsDriftAttentionSummaryNamesTheAUCClause: the summary ends with
// the AUC for beads over 20 minutes, its interval against storyPointsLongAUCBar
// with the upper end rounded down as the rank interval's is, and says so when the
// AUC was not measurable (gt-b6ojm2).
func TestStoryPointsDriftAttentionSummaryNamesTheAUCClause(t *testing.T) {
	t.Parallel()
	const rank = "story points estimate drift: the 95% interval 0.10 to 0.40 of the rank correlation 0.25 over the last 100 landings of the 2026-11-14 extract lies wholly under 0.50"
	for _, tc := range []struct {
		name string
		read metrics.StoryPointsDriftRead
		want string
	}{
		{"with a measurable AUC 0.58 to 0.6449", driftReadingWithAUC(0.25, 0.10, 0.40, 0.58, 0.6449), rank + "; AUC for over 20 minutes 0.61 (95% interval 0.58 to 0.64); weights v1; AUC over 20-minute beads: 0.58 to 0.64 (under 0.65)"},
		{"with no AUC measured", driftReadingWithInterval(0.25, 0.10, 0.40, "v1"), rank + "; weights v1; AUC over 20-minute beads: not measurable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
				return tc.read, nil
			})
			items := f.collect(t, f.src.collectStoryPointsDrift)
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one", items)
			}
			if got := items[0].Summary; got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestStoryPointsDriftAttentionSummaryRoundsHiDown: Hi prints rounded down, so
// an interval that ends at 0.4996 reads 0.49 and never 0.50 under the wording
// "wholly under 0.50".
func TestStoryPointsDriftAttentionSummaryRoundsHiDown(t *testing.T) {
	t.Parallel()
	f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
		return driftReadingWithInterval(0.42, 0.35, 0.4996, "v1"), nil
	})
	items := f.collect(t, f.src.collectStoryPointsDrift)
	if len(items) != 1 || !strings.Contains(items[0].Summary, "interval 0.35 to 0.49 ") {
		t.Errorf("items = %+v, want one naming the interval 0.35 to 0.49", items)
	}
}

// TestStoryPointsDriftAttentionIntervalDecidesTheItem: the item is raised by
// the whole interval: a straddling one raises nothing, one wholly under the bar
// raises the item, and a straddling reading clears the item a failing one raised.
func TestStoryPointsDriftAttentionIntervalDecidesTheItem(t *testing.T) {
	t.Parallel()
	under := driftReadingWithInterval(0.41, 0.35, 0.47, "v1")
	straddle := driftReadingWithInterval(0.45, 0.38, 0.55, "v1")
	tests := []struct {
		name    string
		reads   []metrics.StoryPointsDriftRead
		want    int
		cleared bool
	}{
		{"an interval wholly under the bar raises one", []metrics.StoryPointsDriftRead{under}, 1, false},
		{"a straddling interval raises nothing", []metrics.StoryPointsDriftRead{straddle}, 0, false},
		{"a straddling interval clears the held item", []metrics.StoryPointsDriftRead{under, straddle}, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			i := 0
			f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
				read := tc.reads[i]
				if i+1 < len(tc.reads) {
					i++
				}
				return read, nil
			})
			st := f.tick(t, driftTick)
			for n := 1; n < len(tc.reads); n++ {
				st = f.tickFrom(t, st, driftTick.Add(time.Duration(n)*time.Minute))
			}
			if got := countKind(st.Items, attention.KindStoryPointsDrift); got != tc.want {
				t.Errorf("items = %d, want %d", got, tc.want)
			}
			if tc.cleared {
				events := storyPointEvents(t, f, storyPointsDriftKey)
				if len(events) != 2 || events[1].State != attention.EventCleared {
					t.Errorf("events = %+v, want a raised and a cleared line", events)
				}
			}
		})
	}
}

// TestStoryPointsDriftAttentionKeepsOneItemWhileItStaysUnderTheBar: the second
// reading under the bar is the same condition, so it adds no item and no line,
// and the item keeps the age it was raised with.
func TestStoryPointsDriftAttentionKeepsOneItemWhileItStaysUnderTheBar(t *testing.T) {
	t.Parallel()
	f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
		return driftReading(0.42, true, "v1"), nil
	})

	first := f.tick(t, driftTick)
	raisedAt := itemByKey(t, first, storyPointsDriftKey).FirstSeen

	second := f.tickFrom(t, first, driftTick.Add(time.Minute))
	if n := countKind(second.Items, attention.KindStoryPointsDrift); n != 1 {
		t.Fatalf("items of the drift kind = %d, want 1", n)
	}
	if got := itemByKey(t, second, storyPointsDriftKey).FirstSeen; !got.Equal(raisedAt) {
		t.Errorf("first_seen = %v, want the raised %v", got, raisedAt)
	}
	if raised := storyPointEvents(t, f, storyPointsDriftKey); len(raised) != 1 {
		t.Errorf("events = %+v, want the one raised line and no second", raised)
	}
}

// TestStoryPointsDriftAttentionBarIsTheBoundary: the item is raised only when
// the whole interval lies under the bar, so the upper end is read at the bar
// itself: just under raises, exactly at it or over it does not, and a point
// reading under the bar with an interval over it does not.
func TestStoryPointsDriftAttentionBarIsTheBoundary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		rho, lo, hi float64
		raised      int
	}{
		{name: "Hi just under the bar", rho: 0.40, lo: 0.30, hi: 0.4999, raised: 1},
		{name: "Hi exactly at the bar", rho: 0.40, lo: 0.30, hi: 0.5, raised: 0},
		{name: "Hi over the bar", rho: 0.50, lo: 0.45, hi: 0.55, raised: 0},
		{name: "a point under the bar with Hi over it", rho: 0.42, lo: 0.30, hi: 0.55, raised: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
				return driftReadingWithInterval(tc.rho, tc.lo, tc.hi, "v1"), nil
			})
			if items := f.collect(t, f.src.collectStoryPointsDrift); len(items) != tc.raised {
				t.Errorf("reading %v (%v to %v) raised %+v, want %d", tc.rho, tc.lo, tc.hi, items, tc.raised)
			}
		})
	}
}

// TestStoryPointsDriftAttentionClearsAtTheBar: the item raised under the bar is
// dropped by the tick whose interval reaches the bar, though its point reading
// stays under it.
func TestStoryPointsDriftAttentionClearsAtTheBar(t *testing.T) {
	t.Parallel()
	read := driftReadingWithInterval(0.42, 0.35, 0.47, "v1")
	f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
		return read, nil
	})
	first := f.tick(t, driftTick)
	itemByKey(t, first, storyPointsDriftKey)

	read = driftReadingWithInterval(0.42, 0.35, 0.5, "v1")
	second := f.tickFrom(t, first, driftTick.Add(time.Minute))
	if _, ok := attention.Find(second, storyPointsDriftKey); ok {
		t.Errorf("the item is still queued after an interval that reaches the bar: %+v", second.Items)
	}
	events := storyPointEvents(t, f, storyPointsDriftKey)
	if len(events) != 2 || events[1].State != attention.EventCleared {
		t.Errorf("events = %+v, want a raised and a cleared line", events)
	}
}

// TestStoryPointsDriftAttentionRaisesNothingForAnUnmeasurableReading: a reading
// nobody could take is not drift, and it does not clear a drift that stands.
func TestStoryPointsDriftAttentionRaisesNothingForAnUnmeasurableReading(t *testing.T) {
	t.Parallel()
	f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
		return driftReading(math.NaN(), false, "v1"), nil
	})
	if items := f.collect(t, f.src.collectStoryPointsDrift); len(items) != 0 {
		t.Errorf("items = %+v, want nothing for an unmeasurable reading", items)
	}

	held := attention.Item{Key: storyPointsDriftKey, Kind: attention.KindStoryPointsDrift, Summary: "held"}
	f.src.prev = attention.State{Items: []attention.Item{held}}
	items := f.collect(t, f.src.collectStoryPointsDrift)
	if len(items) != 1 || items[0].Key != storyPointsDriftKey {
		t.Errorf("items = %+v, want the held drift item kept", items)
	}
}

// TestStoryPointsDriftAttentionRaisesTheUnreadableItemWhenTheReadFails: a read
// that cannot answer raises one item naming the file and the fault, so a town
// whose extract stopped does not look like a town without drift.
func TestStoryPointsDriftAttentionRaisesTheUnreadableItemWhenTheReadFails(t *testing.T) {
	t.Parallel()
	const why = "no landings.csv under /town/.runtime/metrics (run gt metrics extract first)"
	f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
		return metrics.StoryPointsDriftRead{}, errors.New(why)
	})

	items := f.collect(t, f.src.collectStoryPointsDrift)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want exactly one", items)
	}
	got := items[0]
	if got.Key != storyPointsDriftUnreadableKey || got.Kind != attention.KindStoryPointsDrift {
		t.Errorf("item = %+v, want key %q and kind %q", got, storyPointsDriftUnreadableKey, attention.KindStoryPointsDrift)
	}
	if got.Severity != attention.SeverityMedium {
		t.Errorf("severity = %q, want no higher than the drift item's %q", got.Severity, attention.SeverityMedium)
	}
	if !strings.Contains(got.Summary, "no landings.csv") || !strings.Contains(got.Summary, "/town/.runtime/metrics") {
		t.Errorf("summary %q does not name the file and the fault", got.Summary)
	}
}

// TestStoryPointsDriftAttentionRefusesAMeasurableReadingWithNoNumber: a reading
// the measure says is measurable but that carries no number is refused before
// the comparison, so no item ever prints a NaN as the value.
func TestStoryPointsDriftAttentionRefusesAMeasurableReadingWithNoNumber(t *testing.T) {
	t.Parallel()
	for _, rho := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
			return driftReading(rho, true, "v1"), nil
		})
		items := f.collect(t, f.src.collectStoryPointsDrift)
		if len(items) != 1 || items[0].Key != storyPointsDriftUnreadableKey {
			t.Errorf("reading %v raised %+v, want the unreadable item", rho, items)
		}
		if len(items) == 1 && !strings.Contains(items[0].Summary, fmt.Sprint(rho)) {
			t.Errorf("summary %q does not name the reading %v", items[0].Summary, rho)
		}
	}
}

// TestStoryPointsDriftAttentionRefusesAnIntervalThatIsNotAnInterval: a measurable
// reading whose interval has an end that is not a number, or a Lo above its Hi,
// raises the unreadable item naming the field and no drift item; a drift item
// already held stays beside it (gt-jo1lnr).
//
// Rows that fail when a check in driftIntervalFault is removed:
//   - the Lo NaN check: "a NaN Lo" and "a NaN Lo with a drift item held", since the
//     rank rule then reads Hi 0.47 as under the bar and raises a drift item;
//   - the Hi NaN check: "a NaN Hi" and "a NaN Hi with a drift item held", since NaN
//     is not under the bar, so nothing is raised or the held item is dropped;
//   - the Hi infinity check: "a +Inf Hi", since +Inf is not under the bar either;
//   - the ordering check: "a Lo above Hi", since the rank rule reads Hi 0.35 as
//     under the bar and raises a drift item.
//
// No row pins the infinity check on Lo.
func TestStoryPointsDriftAttentionRefusesAnIntervalThatIsNotAnInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		read metrics.StoryPointsDriftRead
		held bool
		want string
	}{
		{"a NaN Lo", driftReadingWithInterval(0.4, math.NaN(), 0.47, "v1"), false, "Lo is not a number"},
		{"a NaN Hi", driftReadingWithInterval(0.4, 0.35, math.NaN(), "v1"), false, "Hi is not a number"},
		{"a +Inf Hi", driftReadingWithInterval(0.4, 0.35, math.Inf(1), "v1"), false, "Hi is not a number"},
		{"a Lo above Hi", driftReadingWithInterval(0.4, 0.47, 0.35, "v1"), false, "Lo is above Hi"},
		{"a NaN Hi with a drift item held", driftReadingWithInterval(0.4, 0.35, math.NaN(), "v1"), true, "Hi is not a number"},
		{"a NaN Lo with a drift item held", driftReadingWithInterval(0.4, math.NaN(), 0.47, "v1"), true, "Lo is not a number"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) { return tc.read, nil })
			if tc.held {
				f.src.prev = attention.State{Items: []attention.Item{{Key: storyPointsDriftKey, Kind: attention.KindStoryPointsDrift}}}
			}
			items := f.collect(t, f.src.collectStoryPointsDrift)
			var unreadable, drift int
			for _, it := range items {
				switch it.Key {
				case storyPointsDriftUnreadableKey:
					unreadable++
					if !strings.Contains(it.Summary, tc.want) {
						t.Errorf("summary %q does not name %q", it.Summary, tc.want)
					}
				case storyPointsDriftKey:
					drift++
				}
			}
			wantDrift := 0
			if tc.held {
				wantDrift = 1
			}
			if unreadable != 1 || drift != wantDrift {
				t.Errorf("items = %+v, want the unreadable item and %d drift item(s)", items, wantDrift)
			}
		})
	}
}

// TestStoryPointsDriftAttentionRefusesAMeasurableBoundWithNoNumber: a measurable
// reading whose rank interval or measurable AUC has a bound that is not a number
// is a fault in the read: it raises the unreadable item and keeps a drift item
// held, since NaN under the AUC bar would otherwise silence a live item. An AUC
// the measure did not take (LongMeasurable false, NaN fields) is not a fault: the
// rank rule decides and raises the drift item alone (gt-7g4dgz).
func TestStoryPointsDriftAttentionRefusesAMeasurableBoundWithNoNumber(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		read metrics.StoryPointsDriftRead
		want string
	}{
		{"a NaN Hi", driftReadingWithInterval(0.25, 0.10, math.NaN(), "v1"), "Hi is not a number"},
		{"a NaN LongHi", driftReadingWithAUCPoint(0.25, 0.10, 0.40, 0.55, 0.44, math.NaN()), "the measurable reading bound NaN is not a number"},
		{"a +Inf LongHi", driftReadingWithAUCPoint(0.25, 0.10, 0.40, 0.55, 0.44, math.Inf(1)), "the measurable reading bound +Inf is not a number"},
		{"a NaN LongLo", driftReadingWithAUCPoint(0.25, 0.10, 0.40, 0.55, math.NaN(), 0.63), "the measurable reading bound NaN is not a number"},
		{"a NaN LongAUC", driftReadingWithAUCPoint(0.25, 0.10, 0.40, math.NaN(), 0.44, 0.63), "the measurable reading bound NaN is not a number"},
	} {
		for _, held := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s held=%v", tc.name, held), func(t *testing.T) {
				t.Parallel()
				f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) { return tc.read, nil })
				if held {
					f.src.prev = attention.State{Items: []attention.Item{{Key: storyPointsDriftKey, Kind: attention.KindStoryPointsDrift}}}
				}
				items := f.collect(t, f.src.collectStoryPointsDrift)
				var unreadable, drift int
				for _, it := range items {
					switch it.Key {
					case storyPointsDriftUnreadableKey:
						unreadable++
						if !strings.Contains(it.Summary, tc.want) {
							t.Errorf("summary %q does not name %q", it.Summary, tc.want)
						}
					case storyPointsDriftKey:
						drift++
					}
				}
				wantDrift := 0
				if held {
					wantDrift = 1
				}
				if unreadable != 1 || drift != wantDrift {
					t.Errorf("items = %+v, want the unreadable item and %d drift item(s)", items, wantDrift)
				}
			})
		}
	}
	// An AUC the measure did not take is NaN with LongMeasurable false: no
	// unreadable item, and the failing rank raises the drift item alone.
	read := driftReadingWithInterval(0.25, 0.10, 0.40, "v1")
	cur := &read.Drift.Current
	cur.LongAUC, cur.LongLo, cur.LongHi = math.NaN(), math.NaN(), math.NaN()
	f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) { return read, nil })
	items := f.collect(t, f.src.collectStoryPointsDrift)
	if len(items) != 1 || items[0].Key != storyPointsDriftKey {
		t.Errorf("items = %+v, want the drift item and no unreadable item", items)
	}
}

// TestStoryPointsDriftAttentionClearsTheUnreadableItemOnTheNextGoodRead: the
// unreadable item is the measure's failure, so a later readable measure takes it
// off the queue.
func TestStoryPointsDriftAttentionClearsTheUnreadableItemOnTheNextGoodRead(t *testing.T) {
	t.Parallel()
	fail := true
	f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
		if fail {
			return metrics.StoryPointsDriftRead{}, errors.New("read landings.csv: permission denied")
		}
		return driftReading(0.9, true, "v1"), nil
	})

	first := f.tick(t, driftTick)
	itemByKey(t, first, storyPointsDriftUnreadableKey)

	fail = false
	second := f.tickFrom(t, first, driftTick.Add(time.Minute))
	if _, ok := attention.Find(second, storyPointsDriftUnreadableKey); ok {
		t.Errorf("the unreadable item is still queued after a good read: %+v", second.Items)
	}
	if n := countKind(second.Items, attention.KindStoryPointsDrift); n != 0 {
		t.Errorf("items of the drift kind = %d after a healthy read, want 0", n)
	}
	events := storyPointEvents(t, f, storyPointsDriftUnreadableKey)
	if len(events) != 2 || events[1].State != attention.EventCleared {
		t.Errorf("events = %+v, want a raised and a cleared line", events)
	}
}

// TestStoryPointsDriftAttentionTickSequenceKeepsEachKeyApart: one run of five
// ticks drives the collector's two items through their whole sequence and reads
// the events each key leaves behind, so a change that lets either key clear the
// other fails here though every single-tick row passes. Tick 1 raises the drift
// item; ticks 2 and 3 raise the unreadable item on a NaN Hi while the drift item
// stays held; tick 4 clears the unreadable item on a healthy failing reading
// while the drift item stays; tick 5 clears the drift item on a passing reading.
func TestStoryPointsDriftAttentionTickSequenceKeepsEachKeyApart(t *testing.T) {
	t.Parallel()
	reads := map[time.Time]metrics.StoryPointsDriftRead{
		driftTick:                      driftReadingWithInterval(0.42, 0.35, 0.47, "v1"),
		driftTick.Add(time.Minute):     driftReadingWithInterval(0.42, 0.35, math.NaN(), "v1"),
		driftTick.Add(2 * time.Minute): driftReadingWithInterval(0.42, 0.35, math.NaN(), "v1"),
		driftTick.Add(3 * time.Minute): driftReadingWithInterval(0.42, 0.35, 0.47, "v1"),
		driftTick.Add(4 * time.Minute): driftReadingWithInterval(0.42, 0.35, 0.5, "v1"),
	}
	f := driftRig(t, func(at time.Time) (metrics.StoryPointsDriftRead, error) {
		read, ok := reads[at]
		if !ok {
			t.Fatalf("the tick at %v has no reading", at)
		}
		return read, nil
	})

	// driftKeys is the drift kind's item keys after one tick, in the order
	// Reconcile sorts them.
	driftKeys := func(st attention.State) string {
		var keys []string
		for _, it := range st.Items {
			if it.Kind == attention.KindStoryPointsDrift {
				keys = append(keys, it.Key)
			}
		}
		return strings.Join(keys, ",")
	}
	both := storyPointsDriftKey + "," + storyPointsDriftUnreadableKey
	want := []string{storyPointsDriftKey, both, both, storyPointsDriftKey, ""}

	st := f.tick(t, driftTick)
	if got := driftKeys(st); got != want[0] {
		t.Fatalf("tick 1 keys = %q, want %q", got, want[0])
	}
	for i := 1; i < len(want); i++ {
		st = f.tickFrom(t, st, driftTick.Add(time.Duration(i)*time.Minute))
		if got := driftKeys(st); got != want[i] {
			t.Fatalf("tick %d keys = %q, want %q", i+1, got, want[i])
		}
	}

	var driftEvents []attention.Event
	for _, e := range f.events(t) {
		if e.Class == attention.KindStoryPointsDrift {
			driftEvents = append(driftEvents, e)
		}
	}
	if len(driftEvents) != 4 {
		t.Fatalf("events of the drift kind = %+v, want four: one raised and one cleared for each key", driftEvents)
	}
	for _, key := range []string{storyPointsDriftKey, storyPointsDriftUnreadableKey} {
		events := storyPointEvents(t, f, key)
		if len(events) != 2 || events[0].State != attention.EventNew || events[1].State != attention.EventCleared {
			t.Errorf("%s events = %+v, want a raised then a cleared line", key, events)
		}
	}
}

// TestStoryPointsDriftAttentionIsWiredAndRegistered: the production sources
// carry the read, the read reaches the town's own extract, and the collector is
// one of the queue's.
func TestStoryPointsDriftAttentionIsWiredAndRegistered(t *testing.T) {
	t.Parallel()
	d, _, _ := patrolReloadTown(t)
	s := d.attentionSources(driftTick)
	if s.storyPointsDrift == nil {
		t.Fatal("the production sources carry no drift read")
	}
	read, err := s.storyPointsDrift(driftTick)
	if err == nil {
		t.Fatalf("the read of an empty town answered %+v, want an error naming the extract", read)
	}
	if !strings.Contains(err.Error(), filepath.Join(d.config.TownRoot, ".runtime", "metrics")) {
		t.Errorf("err = %q, want it to name the town's metrics directory", err)
	}
	if c := collectorFor(t, s, attention.KindStoryPointsDrift); c.collect == nil {
		t.Error("the drift collector is registered with no collect")
	}
}

// TestStoryPointsDriftAttentionReadErrorAndUnmeasurableReadingDiffer names the
// difference the queue shows: a read that cannot answer raises the unreadable
// item, and a reading nobody could measure raises none.
func TestStoryPointsDriftAttentionReadErrorAndUnmeasurableReadingDiffer(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		read func(time.Time) (metrics.StoryPointsDriftRead, error)
		want []string
	}{
		{
			name: "a read that errors",
			read: func(time.Time) (metrics.StoryPointsDriftRead, error) {
				return metrics.StoryPointsDriftRead{}, errors.New("no landings.csv under /town/.runtime/metrics")
			},
			want: []string{storyPointsDriftUnreadableKey},
		},
		{
			name: "a reading nobody could measure",
			read: func(time.Time) (metrics.StoryPointsDriftRead, error) {
				return driftReading(math.NaN(), false, "v1"), nil
			},
			want: nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := driftRig(t, tc.read)
			items := f.collect(t, f.src.collectStoryPointsDrift)
			if len(items) != len(tc.want) {
				t.Fatalf("items = %+v, want keys %v", items, tc.want)
			}
			for i, key := range tc.want {
				if items[i].Key != key {
					t.Errorf("item %d key = %q, want %q", i, items[i].Key, key)
				}
			}
		})
	}
}

// TestStoryPointsDriftAttentionKeepsAHeldDriftWhenTheReadFails: a read that
// cannot answer raises the unreadable item beside the drift item already held.
// The two have distinct keys, so the unreadable one does not displace the drift.
func TestStoryPointsDriftAttentionKeepsAHeldDriftWhenTheReadFails(t *testing.T) {
	t.Parallel()
	fail := false
	f := driftRig(t, func(time.Time) (metrics.StoryPointsDriftRead, error) {
		if fail {
			return metrics.StoryPointsDriftRead{}, errors.New("read landings.csv: permission denied")
		}
		return driftReading(0.42, true, "v1"), nil
	})
	first := f.tick(t, driftTick)
	itemByKey(t, first, storyPointsDriftKey)

	fail = true
	second := f.tickFrom(t, first, driftTick.Add(time.Minute))
	itemByKey(t, second, storyPointsDriftUnreadableKey)
	itemByKey(t, second, storyPointsDriftKey)
}

// TestStoryPointsDriftAttentionNilReadSeamRaisesNothing: a hand-built sources
// value with no drift read raises nothing, as the shared fixture does, because
// the production sources always carry the read. Raising the unreadable item
// here would change every tick test built on that fixture (gt-my0o23).
func TestStoryPointsDriftAttentionNilReadSeamRaisesNothing(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, driftTick)
	if items := f.collect(t, f.src.collectStoryPointsDrift); len(items) != 0 {
		t.Errorf("items = %+v, want nothing with no drift read", items)
	}
}

// TestStoryPointsDriftFailingRank: the drift decision reads the whole interval,
// so a measurable reading whose Hi is under the bar is failing, one whose Hi is
// over it is not, and an unmeasurable reading is never failing.
func TestStoryPointsDriftFailingRank(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		reading metrics.StoryPointsDriftReading
		want    bool
	}{
		{
			name:    "a measurable interval entirely under the bar",
			reading: metrics.StoryPointsDriftReading{N: 100, Rho: 0.41, Lo: 0.35, Hi: 0.47, Measurable: true},
			want:    true,
		},
		{
			name:    "a measurable interval entirely over the bar",
			reading: metrics.StoryPointsDriftReading{N: 100, Rho: 0.60, Lo: 0.54, Hi: 0.66, Measurable: true},
			want:    false,
		},
		{
			name: "an unmeasurable reading",
			reading: metrics.StoryPointsDriftReading{N: 12, Rho: math.NaN(), Lo: math.NaN(), Hi: math.NaN(),
				Measurable: false, Why: "fewer than 30 landings"},
			want: false,
		},
		{
			// Measurable is read before Hi, so a reading the measure could not
			// take is not failing whatever numbers it carries.
			name:    "an unmeasurable reading whose Hi is under the bar",
			reading: metrics.StoryPointsDriftReading{N: 12, Rho: 0.41, Lo: 0.35, Hi: 0.47, Measurable: false},
			want:    false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := storyPointsDriftFailing(tc.reading); got != tc.want {
				t.Errorf("storyPointsDriftFailing(%+v) = %v, want %v", tc.reading, got, tc.want)
			}
		})
	}
}

// TestStoryPointsDriftFailingRankStraddle: the rule holds off while the 95%
// interval straddles the bar or ends exactly at it, which is the noise the
// whole-interval rule exists to filter (gt-i2ikz2). Each row here passes under a
// wrong rule too, so together they pin the reading of Hi and the strict
// comparison; TestStoryPointsDriftFailingRank holds the failing half.
func TestStoryPointsDriftFailingRankStraddle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		reading metrics.StoryPointsDriftReading
		want    bool
	}{
		{
			// Rho is under the bar, so a rule comparing the point reading fails here.
			name:    "a measurable interval straddling the bar",
			reading: metrics.StoryPointsDriftReading{N: 100, Rho: 0.42, Lo: 0.27, Hi: 0.58, Measurable: true},
			want:    false,
		},
		{
			// Hi ends on the bar: a bound at the bar is not under it.
			name:    "a measurable interval whose Hi ends at the bar",
			reading: metrics.StoryPointsDriftReading{N: 100, Rho: 0.49, Lo: 0.30, Hi: 0.50, Measurable: true},
			want:    false,
		},
		{
			// No comparison with NaN is under, so the rule must read Hi, not Lo.
			name:    "a measurable reading whose Hi is not a number",
			reading: metrics.StoryPointsDriftReading{N: 100, Rho: 0.42, Lo: 0.30, Hi: math.NaN(), Measurable: true},
			want:    false,
		},
		{
			name:    "a measurable interval whose Lo is above the bar",
			reading: metrics.StoryPointsDriftReading{N: 100, Rho: 0.76, Lo: 0.72, Hi: 0.81, Measurable: true},
			want:    false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := storyPointsDriftFailing(tc.reading); got != tc.want {
				t.Errorf("storyPointsDriftFailing(%+v) = %v, want %v", tc.reading, got, tc.want)
			}
		})
	}
}

// TestStoryPointsDriftFailingBothSignals: the rank rule holds the failing decision
// only when the AUC for beads over 20 minutes is low too. A measured AUC whose
// interval ends over storyPointsLongAUCBar keeps the reading not failing, and one
// that ends under it does not; a reading with no such AUC is decided by the rank
// rule alone. The bar itself is pinned by gt-awp6uk, not here.
func TestStoryPointsDriftFailingBothSignals(t *testing.T) {
	t.Parallel()
	rank := func(lo, hi float64) metrics.StoryPointsDriftReading {
		return metrics.StoryPointsDriftReading{N: 100, Rho: (lo + hi) / 2, Lo: lo, Hi: hi, Measurable: true}
	}
	withAUC := func(r metrics.StoryPointsDriftReading, lo, hi float64) metrics.StoryPointsDriftReading {
		r.LongMeasurable, r.LongLo, r.LongHi = true, lo, hi
		return r
	}
	tests := []struct {
		name    string
		reading metrics.StoryPointsDriftReading
		want    bool
	}{
		{
			name:    "a rank interval ending on the bar with an AUC interval 0.60 to 0.82 is not failing",
			reading: withAUC(rank(0.16, 0.50), 0.60, 0.82),
			want:    false,
		},
		{
			// The rank rule holds here, so only the AUC condition keeps it from failing.
			name:    "a rank interval under the bar with an AUC interval 0.60 to 0.82 is not failing",
			reading: withAUC(rank(0.10, 0.40), 0.60, 0.82),
			want:    false,
		},
		{
			name:    "a rank interval under the bar with an AUC interval 0.44 to 0.63 is failing",
			reading: withAUC(rank(0.10, 0.40), 0.44, 0.63),
			want:    true,
		},
		{
			// The missing AUC does not silence the rank rule.
			name:    "a rank interval under the bar with no AUC measured is failing",
			reading: rank(0.10, 0.40),
			want:    true,
		},
		{
			// The AUC cannot rescue a reading whose rank interval is over the bar.
			name:    "a rank interval over the bar with an AUC interval 0.44 to 0.63 is not failing",
			reading: withAUC(rank(0.54, 0.66), 0.44, 0.63),
			want:    false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := storyPointsDriftFailing(tc.reading); got != tc.want {
				t.Errorf("storyPointsDriftFailing(%+v) = %v, want %v", tc.reading, got, tc.want)
			}
		})
	}
}

// TestStoryPointsDriftFailingBoundary: both bars are strict. The rank rule fails
// on an upper bound under storyPointsDriftBar and not on one at it, and the AUC
// rule fails on an upper bound under storyPointsLongAUCBar and not on one at it.
func TestStoryPointsDriftFailingBoundary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		reading metrics.StoryPointsDriftReading
		want    bool
	}{
		{"a rank upper bound 0.49 with no AUC is failing", metrics.StoryPointsDriftReading{N: 100, Rho: 0.42, Lo: 0.30, Hi: 0.49, Measurable: true}, true},
		{"a rank upper bound at the 0.5 bar with no AUC is not failing", metrics.StoryPointsDriftReading{N: 100, Rho: 0.42, Lo: 0.30, Hi: 0.5, Measurable: true}, false},
		{"an AUC upper bound 0.64 under the 0.65 bar is failing", metrics.StoryPointsDriftReading{N: 100, Rho: 0.35, Lo: 0.30, Hi: 0.40, Measurable: true, LongMeasurable: true, LongAUC: 0.55, LongLo: 0.45, LongHi: 0.64}, true},
		{"an AUC upper bound 0.64999 under the 0.65 bar is failing", metrics.StoryPointsDriftReading{N: 100, Rho: 0.35, Lo: 0.30, Hi: 0.40, Measurable: true, LongMeasurable: true, LongAUC: 0.55, LongLo: 0.45, LongHi: 0.64999}, true},
		{"an AUC upper bound at the 0.65 bar is not failing", metrics.StoryPointsDriftReading{N: 100, Rho: 0.35, Lo: 0.30, Hi: 0.40, Measurable: true, LongMeasurable: true, LongAUC: 0.55, LongLo: 0.45, LongHi: 0.65}, false},
		{"an AUC upper bound 0.82 over the 0.65 bar is not failing", metrics.StoryPointsDriftReading{N: 100, Rho: 0.35, Lo: 0.30, Hi: 0.40, Measurable: true, LongMeasurable: true, LongAUC: 0.71, LongLo: 0.60, LongHi: 0.82}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := storyPointsDriftFailing(tc.reading); got != tc.want {
				t.Errorf("storyPointsDriftFailing(%+v) = %v, want %v", tc.reading, got, tc.want)
			}
		})
	}
}

// countKind is the items of one kind.
func countKind(items []attention.Item, kind attention.Kind) int {
	n := 0
	for _, it := range items {
		if it.Kind == kind {
			n++
		}
	}
	return n
}

// weeklyFailedAt is the time the weekly run in the weekly failure cases spent its
// week, and weeklyFailedLine the error's first line it recorded.
var (
	weeklyFailedAt   = time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	weeklyFailedLine = "read adoptions.jsonl: unexpected end of JSON input"
)

// weeklyFailedRig is the fixture with the weekly record answering read.
func weeklyFailedRig(t *testing.T, read func() (*storyPointsWeeklyFailure, error)) *attentionFixture {
	t.Helper()
	f := newAttentionFixture(t, driftTick)
	f.src.storyPointsWeeklyFailed = read
	return f
}

// writeWeeklyFailedFile writes content as the record at path, its directory first.
func writeWeeklyFailedFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestStoryPointsWeeklyFailureRaisesOneItemNamingTheTimeAndLine: a record raises one
// medium item of the drift kind whose summary names the time and the line. The
// tick runs the whole queue, so an unregistered collector raises nothing here.
func TestStoryPointsWeeklyFailureRaisesOneItemNamingTheTimeAndLine(t *testing.T) {
	t.Parallel()
	f := weeklyFailedRig(t, func() (*storyPointsWeeklyFailure, error) {
		return &storyPointsWeeklyFailure{At: weeklyFailedAt, Line: weeklyFailedLine}, nil
	})
	it := itemByKey(t, f.tick(t, driftTick), storyPointsWeeklyFailedKey)
	if it.Kind != attention.KindStoryPointsDrift || it.Severity != attention.SeverityMedium {
		t.Errorf("kind %v severity %v, want the drift kind at medium", it.Kind, it.Severity)
	}
	for _, want := range []string{"2026-11-15T09:00:00Z", "adoptions.jsonl"} {
		if !strings.Contains(it.Summary, want) {
			t.Errorf("summary = %q, want it to name %q", it.Summary, want)
		}
	}
}

// TestStoryPointsWeeklyFailureClearsWhenTheRecordIsGone: the next tick with the
// record gone drops the item under the same key, and the events log it raised then
// cleared.
func TestStoryPointsWeeklyFailureClearsWhenTheRecordIsGone(t *testing.T) {
	t.Parallel()
	var rec *storyPointsWeeklyFailure
	f := weeklyFailedRig(t, func() (*storyPointsWeeklyFailure, error) { return rec, nil })
	rec = &storyPointsWeeklyFailure{At: weeklyFailedAt, Line: weeklyFailedLine}
	first := f.tick(t, driftTick)
	itemByKey(t, first, storyPointsWeeklyFailedKey)

	rec = nil
	second := f.tickFrom(t, first, driftTick.Add(time.Minute))
	if it, ok := attention.Find(second, storyPointsWeeklyFailedKey); ok {
		t.Fatalf("item %+v still held after the record is gone", it)
	}
	events := storyPointEvents(t, f, storyPointsWeeklyFailedKey)
	if len(events) != 2 || events[0].State != attention.EventNew || events[1].State != attention.EventCleared {
		t.Errorf("events = %+v, want a raised then a cleared line", events)
	}
}

// TestStoryPointsWeeklyFailureRaisesTheUnreadableSummaryWhenTheReadFails: a record
// that cannot be read raises the same key with a summary saying so.
func TestStoryPointsWeeklyFailureRaisesTheUnreadableSummaryWhenTheReadFails(t *testing.T) {
	t.Parallel()
	f := weeklyFailedRig(t, func() (*storyPointsWeeklyFailure, error) {
		return nil, errors.New("read weekly.failed: permission denied")
	})
	it := itemByKey(t, f.tick(t, driftTick), storyPointsWeeklyFailedKey)
	if !strings.Contains(it.Summary, "cannot be read") {
		t.Errorf("summary = %q, want it to say the record cannot be read", it.Summary)
	}
}

// TestStoryPointsWeeklyFailureRaisesNothingWithNoReadSeam: a hand-built sources
// value with no weekly read raises nothing, as the shared fixture does.
func TestStoryPointsWeeklyFailureRaisesNothingWithNoReadSeam(t *testing.T) {
	t.Parallel()
	f := weeklyFailedRig(t, nil)
	if items := f.collect(t, f.src.collectStoryPointsWeeklyFailed); len(items) != 0 {
		t.Errorf("items = %+v, want none", items)
	}
}

// TestStoryPointsWeeklyFailureLeavesTheDriftItemsAlone: a failing drift and an
// unreadable record share the drift kind and each keeps its own key.
func TestStoryPointsWeeklyFailureLeavesTheDriftItemsAlone(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, driftTick)
	f.src.storyPointsDrift = func(time.Time) (metrics.StoryPointsDriftRead, error) {
		return driftReading(0.42, true, "v1"), nil
	}
	f.src.storyPointsWeeklyFailed = func() (*storyPointsWeeklyFailure, error) {
		return nil, errors.New("read weekly.failed: is a directory")
	}
	st := f.tick(t, driftTick)
	itemByKey(t, st, storyPointsDriftKey)
	itemByKey(t, st, storyPointsWeeklyFailedKey)
	if n := countKind(st.Items, attention.KindStoryPointsDrift); n != 2 {
		t.Errorf("items of the drift kind = %d, want 2: %+v", n, st.Items)
	}
}

// TestStoryPointsWeeklyFailureIsWiredToTheTownRecord: the production sources read
// the record under the town's storypoints state.
func TestStoryPointsWeeklyFailureIsWiredToTheTownRecord(t *testing.T) {
	t.Parallel()
	d, _, _ := patrolReloadTown(t)
	writeWeeklyFailedFile(t, filepath.Join(d.config.TownRoot, ".runtime", "storypoints", "weekly.failed"),
		"2026-11-15T09:00:00Z\n"+weeklyFailedLine+"\n")
	s := d.attentionSources(driftTick)
	if s.storyPointsWeeklyFailed == nil {
		t.Fatal("the production sources carry no weekly record read")
	}
	items, err := s.collectStoryPointsWeeklyFailed(context.Background())
	if err != nil || len(items) != 1 || !strings.Contains(items[0].Summary, "adoptions.jsonl") {
		t.Errorf("items = %+v, err = %v, want one item naming adoptions.jsonl", items, err)
	}
}

// TestStoryPointsWeeklyFailureReadRows: the record is the time on the first line
// and the error's first line after it. A missing file is no failure; a first line
// that is no time, and a path that is a directory, are refused.
func TestStoryPointsWeeklyFailureReadRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		content string
		missing bool
		dir     bool
		wantErr bool
	}{
		{name: "the first two lines are read", content: "2026-11-15T09:00:00Z\n" + weeklyFailedLine + "\nmore\n"},
		{name: "a missing file is no failure", missing: true},
		{name: "a first line that is no time is refused", content: "not a time\nboom\n", wantErr: true},
		{name: "a directory is refused", dir: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "weekly.failed")
			switch {
			case tc.dir:
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatal(err)
				}
			case !tc.missing:
				writeWeeklyFailedFile(t, path, tc.content)
			}
			got, err := readStoryPointsWeeklyFailure(path)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want an error %v", err, tc.wantErr)
			}
			if tc.missing || tc.wantErr {
				if got != nil {
					t.Errorf("record = %+v, want none", got)
				}
				return
			}
			if got == nil || !got.At.Equal(weeklyFailedAt) || got.Line != weeklyFailedLine {
				t.Errorf("record = %+v, want the time and the first error line", got)
			}
		})
	}
}
