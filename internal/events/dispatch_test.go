package events

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/role"
)

// dispatchEv builds one log line for the dispatch clock's tests: a sling when
// the type is a sling, a done event otherwise. The sling's actor is a seat, so
// the line is a seat-to-seat handoff and keeps the bead's run; a test that
// needs a sling by anyone else builds it with dispatchSlingEv.
func dispatchEv(typ, at, bead string) Event {
	e := Event{Timestamp: at, Type: typ, Actor: "gastown/polecats/nux", Payload: map[string]interface{}{"bead": bead}}
	if typ == TypeSling {
		e.Payload["target"] = "gastown/polecats/" + bead
	}
	return e
}

// dispatchSlingEv builds a sling line written by actor to the seat it names, so
// a test can choose the actor that decides whether the sling is a seat-to-seat
// handoff or starts a new run.
func dispatchSlingEv(at, bead, actor, seat string) Event {
	return Event{
		Timestamp: at,
		Type:      TypeSling,
		Actor:     actor,
		Payload:   SlingPayload(bead, seat),
	}
}

// specSlingRun is the gt-3ga5l sequence: three spec-dispatch slings of one
// bead to one seat whose run never wrote an end, then the sling that put the
// bead on a second seat once the first had let it go back to the pool.
var specSlingRun = []Event{
	dispatchSlingEv("2026-10-30T12:10:59Z", "gt-a", SpecDispatchActor, "gastown/nux"),
	dispatchSlingEv("2026-10-30T12:17:39Z", "gt-a", SpecDispatchActor, "gastown/nux"),
	dispatchSlingEv("2026-10-30T12:23:46Z", "gt-a", SpecDispatchActor, "gastown/nux"),
	dispatchSlingEv("2026-10-30T14:27:05Z", "gt-a", SpecDispatchActor, "gastown/capable"),
}

const (
	t9  = "2026-10-27T09:00:00Z"
	t10 = "2026-10-27T10:00:00Z"
	t11 = "2026-10-27T11:00:00Z"
	t12 = "2026-10-27T12:00:00Z"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return ts
}

// A seat-to-seat handoff is the same run: a bead slung again by a seat — to the
// same seat or another one — keeps the dispatch it first went out on, and a
// done event ends the run so the dispatch after it starts over (gt-m14shr).
func TestDispatchStartCountsTheBeadsFirstDispatch(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		evs  []Event
		want string // "" for not found
	}{
		{
			name: "one dispatch",
			evs:  []Event{dispatchEv(TypeSling, t9, "gt-a")},
			want: t9,
		},
		{
			name: "re-slung by a seat keeps the first dispatch",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-a"),
				dispatchEv(TypeSling, t11, "gt-a"),
			},
			want: t9,
		},
		{
			name: "a done event ends the run, and the dispatch after it starts over",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-a"),
				dispatchEv(TypeDone, t10, "gt-a"),
				dispatchEv(TypeSling, t11, "gt-a"),
			},
			want: t11,
		},
		{
			name: "a dispatch older than the last done event belongs to an earlier run",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-a"),
				dispatchEv(TypeDone, t10, "gt-a"),
				dispatchEv(TypeDone, t12, "gt-a"),
			},
			want: "",
		},
		{
			// The overrun guard's stop ends the run as gt done does: the seat's
			// clock is done, and the dispatch after the stop is policed afresh
			// rather than read as an old run that keeps its first sling.
			name: "an overrun stop ends the run too",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-a"),
				dispatchEv(TypeOverrunStop, t10, "gt-a"),
				dispatchEv(TypeSling, t11, "gt-a"),
			},
			want: t11,
		},
		{
			// The boundary is inclusive: a sling written in the same second as
			// the run's end is the new run's dispatch, not the old run's.
			name: "a dispatch at the run end's own timestamp starts the new run",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-a"),
				dispatchEv(TypeDone, t10, "gt-a"),
				dispatchEv(TypeSling, t10, "gt-a"),
			},
			want: t10,
		},
		{
			// A bead closed by hand ends its run as a done event does, so a
			// bead reopened and dispatched later is judged from the new sling.
			name: "a hand-closed bead ends its run",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-a"),
				dispatchEv(TypeBeadClosed, t10, "gt-a"),
				dispatchEv(TypeSling, t11, "gt-a"),
			},
			want: t11,
		},
		{
			// The run end a record carries dates it, not when the record was
			// written: a stop whose hand-back is retried keeps writing its end,
			// and a later write must not creep past a dispatch that started a
			// new run in between.
			name: "a run end's recorded time dates it, not the record's write time",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-a"),
				{Timestamp: t12, Type: TypeOverrunStop, Payload: map[string]interface{}{"bead": "gt-a", "at": t10}},
				dispatchEv(TypeSling, t11, "gt-a"),
			},
			want: t11,
		},
		{
			name: "another bead's events do not date this one",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-b"),
				dispatchEv(TypeDone, t10, "gt-b"),
				dispatchEv(TypeSling, t11, "gt-a"),
			},
			want: t11,
		},
		{
			name: "an unparseable dispatch is skipped",
			evs: []Event{
				dispatchEv(TypeSling, "not a time", "gt-a"),
				dispatchEv(TypeSling, t9, "gt-a"),
			},
			want: t9,
		},
		{
			name: "no dispatch at all",
			evs:  []Event{dispatchEv(TypeDone, t9, "gt-a")},
			want: "",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := DispatchStart(tt.evs, "gt-a")
			if tt.want == "" {
				if ok {
					t.Fatalf("DispatchStart = %v, want no clock", got)
				}
				return
			}
			if !ok || !got.Equal(mustTime(t, tt.want)) {
				t.Errorf("DispatchStart = %v (%t), want %v", got, ok, tt.want)
			}
		})
	}
}

// DispatchStarts is the whole-town reading the dashboard takes: one value per
// bead, each what DispatchStart answers for it.
func TestDispatchStartsMatchesDispatchStartForEveryBead(t *testing.T) {
	t.Parallel()
	evs := []Event{
		dispatchEv(TypeSling, t9, "gt-a"),
		dispatchEv(TypeSling, t10, "gt-b"),
		dispatchEv(TypeDone, t10, "gt-a"),
		dispatchEv(TypeSling, t11, "gt-a"),
		dispatchEv(TypeOverrunStop, t11, "gt-b"),
		dispatchEv(TypeSling, t12, "gt-b"),
	}
	got := DispatchStarts(evs)
	for bead, want := range map[string]string{"gt-a": t11, "gt-b": t12} {
		single, ok := DispatchStart(evs, bead)
		if !ok || !single.Equal(mustTime(t, want)) {
			t.Errorf("DispatchStart(%s) = %v (%t), want %v", bead, single, ok, want)
		}
		if all, ok := got[bead]; !ok || !all.Equal(single) {
			t.Errorf("DispatchStarts[%s] = %v (%t), want %v", bead, all, ok, single)
		}
	}
	if len(got) != 2 {
		t.Errorf("DispatchStarts dated %d beads, want 2: %v", len(got), got)
	}
}

// The clock a reader keeps current from the lines appended since its last read
// must answer what a whole-log read answers: the dashboard's Age column and the
// overrun guard read the same map (gt-tzbtf). Every chunk boundary is tried,
// including ones that split a bead's events.
func TestDispatchClockMatchesAWholeLogReadInAnyChunking(t *testing.T) {
	t.Parallel()
	evs := []Event{
		dispatchEv(TypeSling, t9, "gt-a"),
		dispatchEv(TypeSling, t10, "gt-b"),
		dispatchEv(TypeDone, t10, "gt-a"),
		dispatchEv(TypeSling, t11, "gt-a"),
		dispatchEv(TypeOverrunStop, t11, "gt-b"),
		dispatchEv(TypeSling, t12, "gt-b"),
		dispatchEv(TypeSling, t11, "gt-c"),
		dispatchEv(TypeBeadClosed, t12, "gt-c"),
		dispatchEv(TypeSling, t12, "gt-c"),
	}
	want := DispatchStarts(evs)
	for cut := 0; cut <= len(evs); cut++ {
		c := NewDispatchClock()
		c.Add(evs[:cut])
		c.Add(evs[cut:])
		got := c.Starts()
		if len(got) != len(want) {
			t.Fatalf("cut %d: clock dated %d beads, want %d: %v", cut, len(got), len(want), got)
		}
		for bead, at := range want {
			if g, ok := got[bead]; !ok || !g.Equal(at) {
				t.Errorf("cut %d: %s = %v (%t), want %v", cut, bead, g, ok, at)
			}
		}
	}
}

// Starts hands back a copy: a caller that keeps the map across polls must not
// see a later Add change it under the dashboard.
func TestDispatchClockStartsIsACopy(t *testing.T) {
	t.Parallel()
	c := NewDispatchClock()
	c.Add([]Event{dispatchEv(TypeSling, t9, "gt-a")})
	got := c.Starts()
	delete(got, "gt-a")
	if _, ok := c.Start("gt-a"); !ok {
		t.Fatal("deleting a bead from the returned map emptied the clock")
	}
}

// A sling dated before a run's end belongs to the run that ended, even when the
// log lists it after the end (a line written late): it must not start the next
// run's clock. A sling dated exactly at the end is the new run's dispatch
// (gt-tzbtf).
func TestDispatchStartIgnoresASlingDatedBeforeTheRunEnd(t *testing.T) {
	t.Parallel()
	late := []Event{
		dispatchEv(TypeDone, t11, "gt-a"),
		dispatchEv(TypeSling, t10, "gt-a"),
	}
	if got, ok := DispatchStart(late, "gt-a"); ok {
		t.Errorf("start = %v, want none: the only sling is dated before the run's end", got)
	}
	atEnd := []Event{
		dispatchEv(TypeDone, t11, "gt-a"),
		dispatchEv(TypeSling, t11, "gt-a"),
	}
	got, ok := DispatchStart(atEnd, "gt-a")
	if !ok || !got.Equal(mustTime(t, t11)) {
		t.Errorf("start = %v, %v, want %s: a sling dated at the end is the new run's dispatch", got, ok, t11)
	}
}

// StartBefore is the clock a landing reads: the dispatch of the run the bead's
// latest run end at or before the landing closed, because the seat's own done
// event has already ended the run the landing came from (gt-04hbp5). A run the
// log holds no sling for has no clock, whatever its end: the rework's sling is
// not read back as the landing's, and the end is not read as a dispatch.
func TestDispatchClockStartBefore(t *testing.T) {
	t.Parallel()
	handSling := func(at string) Event { return dispatchSlingEv(at, "gt-a", "overseer", "gastown/nux") }
	for _, tt := range []struct {
		name   string
		evs    []Event
		bead   string
		before string
		want   string
		ok     bool
	}{
		{
			name:   "the run the done event closed",
			evs:    []Event{handSling(t9), dispatchEv(TypeDone, t10, "gt-a")},
			bead:   "gt-a",
			before: t11,
			want:   t9,
			ok:     true,
		},
		{
			name:   "the run still open",
			evs:    []Event{handSling(t9)},
			bead:   "gt-a",
			before: t11,
			want:   t9,
			ok:     true,
		},
		{
			name: "the latest run that ended before the landing",
			evs: []Event{
				handSling(t9), dispatchEv(TypeDone, t10, "gt-a"),
				handSling(t11), dispatchEv(TypeDone, t12, "gt-a"),
				handSling(t12),
			},
			bead:   "gt-a",
			before: t12,
			want:   t11,
			ok:     true,
		},
		{
			name:   "the run open after an end whose run the log holds no sling for",
			evs:    []Event{dispatchEv(TypeDone, t10, "gt-a"), handSling(t11)},
			bead:   "gt-a",
			before: t12,
			want:   t11,
			ok:     true,
		},
		{
			name:   "a sling after before is not the run working then",
			evs:    []Event{dispatchEv(TypeDone, t10, "gt-a"), handSling(t11)},
			bead:   "gt-a",
			before: t10,
			ok:     false,
		},
		{
			name: "a later hand sling ends the run whose clock was kept",
			evs: []Event{
				handSling(t9), dispatchEv(TypeDone, t10, "gt-a"), handSling(t11),
			},
			bead:   "gt-a",
			before: "2026-10-27T11:30:00Z",
			want:   t11,
			ok:     true,
		},
		{
			name:   "a sling after the landing is not read",
			evs:    []Event{handSling(t9), dispatchEv(TypeDone, t12, "gt-a")},
			bead:   "gt-a",
			before: t11,
			ok:     false,
		},
		{
			name:   "a bead the log never held",
			evs:    []Event{handSling(t9)},
			bead:   "gt-none",
			before: t11,
			ok:     false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := NewDispatchClock()
			clock.Add(tt.evs)
			got, ok := clock.StartBefore(tt.bead, mustTime(t, tt.before))
			if ok != tt.ok {
				t.Fatalf("found = %t (start %v), want %t", ok, got, tt.ok)
			}
			if tt.ok && !got.Equal(mustTime(t, tt.want)) {
				t.Errorf("start = %v, want %s", got, tt.want)
			}
		})
	}
}

// A run ended outside the log — a submission for landing, whose done event can
// be lost — starts its successor at the first sling dated at or after that end,
// so a rework slung after a landing rejection is dated from its re-sling. A
// bead whose only sling is before the end is dated from the end itself until
// the re-sling is logged, and a bead the log never dispatched has no clock from
// this call at all (gt-chd44).
func TestDispatchClockStartSinceAnEndOutsideTheLog(t *testing.T) {
	t.Parallel()
	evs := []Event{
		dispatchEv(TypeSling, t9, "gt-a"),
		dispatchEv(TypeSling, t11, "gt-a"),
		dispatchEv(TypeSling, t11, "gt-b"),
	}
	for _, tt := range []struct {
		name string
		bead string
		end  string
		want string
		ok   bool
	}{
		{name: "a rework is dated from the first sling since the end", bead: "gt-a", end: "2026-10-27T10:30:00Z", want: t11, ok: true},
		{name: "a sling at the end is the new run's", bead: "gt-a", end: t11, want: t11, ok: true},
		{name: "an end after every sling dates the bead from the end", bead: "gt-a", end: "2026-10-27T13:00:00Z", want: "2026-10-27T13:00:00Z", ok: true},
		{name: "an end before the first sling leaves the clock alone", bead: "gt-a", end: "2026-10-27T08:00:00Z", want: t9, ok: true},
		{name: "no end is the log's clock", bead: "gt-a", want: t9, ok: true},
		{name: "a bead the log never dispatched has no clock", bead: "gt-none", end: t12, ok: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := NewDispatchClock()
			clock.Add(evs)
			var end time.Time
			if tt.end != "" {
				end = mustTime(t, tt.end)
			}
			got, ok := clock.StartSince(tt.bead, end)
			if ok != tt.ok {
				t.Fatalf("found = %t, want %t (start %v)", ok, tt.ok, got)
			}
			if tt.ok && !got.Equal(mustTime(t, tt.want)) {
				t.Errorf("start = %v, want %s", got, tt.want)
			}
		})
	}
}

// An end recorded outside the log is a boundary the clock keeps: folding the
// same slings in again, or a sling dated before the end arriving later, does
// not resurrect the dispatch it ended. A reader that rebuilds its clock from a
// replaced log depends on this.
func TestDispatchClockEndRunKeepsTheBoundary(t *testing.T) {
	t.Parallel()
	clock := NewDispatchClock()
	clock.Add([]Event{dispatchEv(TypeSling, t9, "gt-a")})
	clock.EndRun("gt-a", mustTime(t, t10))
	if _, ok := clock.Start("gt-a"); ok {
		t.Fatalf("the dispatch before the end is still the clock after EndRun")
	}

	clock.Add([]Event{dispatchEv(TypeSling, t9, "gt-a"), dispatchEv(TypeSling, t11, "gt-a")})
	if got, ok := clock.Start("gt-a"); !ok || !got.Equal(mustTime(t, t11)) {
		t.Errorf("start = %v, %v, want %s: the sling before the end came back", got, ok, t11)
	}

	clock.EndRun("gt-a", mustTime(t, t9))
	if got, ok := clock.Start("gt-a"); !ok || !got.Equal(mustTime(t, t11)) {
		t.Errorf("start = %v, %v, want %s: an older end moved the boundary back", got, ok, t11)
	}
}

// The spec dispatcher only slings a bead that is back in the pool, so no seat
// holds the run its earlier sling began: a sling it writes starts a fresh
// clock, and the time the held run spent is not the new seat's to answer for
// (gt-3ga5l).
func TestDispatchClockSpecDispatchSlingStartsNewRun(t *testing.T) {
	t.Parallel()
	clock := NewDispatchClock()
	clock.Add(specSlingRun)
	// The bead was submitted for landing at 12:20:47, between the two runs.
	got, ok := clock.StartSince("gt-a", mustTime(t, "2026-10-30T12:20:47Z"))
	if !ok || !got.Equal(mustTime(t, "2026-10-30T14:27:05Z")) {
		t.Errorf("start = %v (%t), want 2026-10-30T14:27:05Z: the re-sling starts the new run", got, ok)
	}
}

// A sling by a hand — the overseer, a crew member, a sling whose actor the log
// could not name — starts a new run, even to the seat that already holds the
// bead (gt-m14shr): the overseer hand-slung gt-8r17fp with actor "unknown" and
// the seat was stopped 35s into its run on the clock of the run before it.
func TestDispatchClockAHandSlingStartsANewRun(t *testing.T) {
	t.Parallel()
	const second = "2026-10-27T12:00:00Z" // three hours after the first sling
	for _, tt := range []struct {
		name   string
		actor  string
		target string
	}{
		{name: "a hand sling the log could not name, to the same seat", actor: "unknown", target: "gastown/polecats/nux"},
		{name: "a hand sling the log could not name, to another seat", actor: "unknown", target: "gastown/polecats/capable"},
		{name: "the overseer", actor: "town/crew/overseer", target: "gastown/polecats/nux"},
		{name: "a crew actor", actor: "gastown/crew/egret", target: "gastown/polecats/nux"},
		{name: "an empty actor", actor: "", target: "gastown/polecats/nux"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := NewDispatchClock()
			clock.Add([]Event{
				dispatchSlingEv(t9, "gt-a", SpecDispatchActor, "gastown/polecats/nux"),
				dispatchSlingEv(second, "gt-a", tt.actor, tt.target),
			})
			if got, ok := clock.Start("gt-a"); !ok || !got.Equal(mustTime(t, second)) {
				t.Errorf("start = %v (%t), want %s: a hand sling starts a new run", got, ok, second)
			}
		})
	}
}

// Only the exact "<rig>/polecats/<name>" form is a seat. Anything else is not
// one, and its sling starts a new run rather than inheriting the old clock
// (gt-m14shr): a two-segment name, an empty rig or polecat, an extra segment,
// the crew form, the bare role, or a casing role.Actor never writes.
func TestDispatchClockAFormThatMerelyResemblesASeatStartsANewRun(t *testing.T) {
	t.Parallel()
	const second = "2026-10-27T12:00:00Z" // three hours after the first sling
	for _, actor := range []string{
		"gastown/capable",
		"gastown/polecats/",
		"/polecats/capable",
		"gastown/polecats/capable/x",
		"gastown/crew/capable",
		"gastown/POLECATS/capable",
		"polecat",
	} {
		t.Run(actor, func(t *testing.T) {
			t.Parallel()
			clock := NewDispatchClock()
			clock.Add([]Event{
				dispatchSlingEv(t9, "gt-a", SpecDispatchActor, "gastown/polecats/nux"),
				dispatchSlingEv(second, "gt-a", actor, "gastown/polecats/nux"),
			})
			if got, ok := clock.Start("gt-a"); !ok || !got.Equal(mustTime(t, second)) {
				t.Errorf("start = %v (%t), want %s: %q is not a seat, so it starts a new run", got, ok, second, actor)
			}
		})
	}
}

// The seat forms internal/role writes keep the run: role.Actor(role.Polecat,
// rig, name) is "<rig>/polecats/<name>" for any rig, and a seat-to-seat handoff
// is the same run whatever rig it moves to (gt-m14shr). The forms role.Actor
// falls back to when the rig or the name is missing are not seats.
func TestDispatchClockRoleActorSeatForms(t *testing.T) {
	t.Parallel()
	for _, rig := range []string{"gastown", "longeye"} {
		rig := rig
		t.Run("a seat in "+rig, func(t *testing.T) {
			t.Parallel()
			actor := role.Actor(role.Polecat, rig, "capable")
			clock := NewDispatchClock()
			clock.Add([]Event{
				dispatchSlingEv(t9, "gt-a", SpecDispatchActor, "gastown/polecats/nux"),
				dispatchSlingEv(t11, "gt-a", actor, "gastown/polecats/rictus"),
			})
			if got, ok := clock.Start("gt-a"); !ok || !got.Equal(mustTime(t, t9)) {
				t.Errorf("start = %v (%t), want %s: %q is a seat, so its handoff keeps the run", got, ok, t9, actor)
			}
		})
	}
	for _, tt := range []struct {
		name  string
		actor string
	}{
		{name: "the crew role", actor: role.Actor(role.Crew, "gastown", "capable")},
		{name: "a polecat with no rig", actor: role.Actor(role.Polecat, "", "capable")},
		{name: "a polecat with no name", actor: role.Actor(role.Polecat, "gastown", "")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := NewDispatchClock()
			clock.Add([]Event{
				dispatchSlingEv(t9, "gt-a", SpecDispatchActor, "gastown/polecats/nux"),
				dispatchSlingEv(t11, "gt-a", tt.actor, "gastown/polecats/nux"),
			})
			if got, ok := clock.Start("gt-a"); !ok || !got.Equal(mustTime(t, t11)) {
				t.Errorf("start = %v (%t), want %s: %q is not a seat, so it starts a new run", got, ok, t11, tt.actor)
			}
		})
	}
}

// A seat that slings the bead on keeps the run its dispatcher began: the seat
// hands over a run that is still the bead's, and the earlier dispatch stays its
// clock (gt-m14shr).
func TestDispatchClockSeatSlingKeepsTheEarlierStart(t *testing.T) {
	t.Parallel()
	clock := NewDispatchClock()
	clock.Add([]Event{
		dispatchSlingEv(t9, "gt-a", "unknown", "gastown/capable"),
		dispatchSlingEv(t11, "gt-a", "gastown/polecats/capable", "gastown/polecats/rictus"),
	})
	if got, ok := clock.Start("gt-a"); !ok || !got.Equal(mustTime(t, t9)) {
		t.Errorf("start = %v (%t), want %s: a seat's handoff keeps the run the dispatch began", got, ok, t9)
	}
}

// The spec-dispatch rule is both order and replay safe: folding the same lines
// in twice, or folding in a run end for the run before the last sling, leaves
// the new run's clock where that sling put it.
func TestDispatchClockSpecDispatchSlingIsReplaySafe(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		chunks [][]Event
	}{
		{
			name:   "the log in order",
			chunks: [][]Event{specSlingRun},
		},
		{
			name:   "the same lines folded twice",
			chunks: [][]Event{specSlingRun, specSlingRun},
		},
		{
			name: "the submitted run's end between the slings",
			chunks: [][]Event{
				specSlingRun[:3],
				{dispatchEv(TypeDone, "2026-10-30T12:20:47Z", "gt-a")},
				specSlingRun[3:],
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := NewDispatchClock()
			for _, chunk := range tt.chunks {
				clock.Add(chunk)
			}
			if got, ok := clock.Start("gt-a"); !ok || !got.Equal(mustTime(t, "2026-10-30T14:27:05Z")) {
				t.Errorf("start = %v (%t), want 2026-10-30T14:27:05Z", got, ok)
			}
		})
	}
}

// The incident fixture is order and replay safe: folding the two slings in at
// any chunk boundary, or folding the same lines in twice, dates the run from
// the hand sling (gt-m14shr).
func TestDispatchClockNonSeatSlingIsReplaySafe(t *testing.T) {
	t.Parallel()
	first := dispatchSlingEv("2026-11-12T09:00:00Z", "gt-a", SpecDispatchActor, "gastown/nux")
	second := dispatchSlingEv("2026-11-12T12:00:00Z", "gt-a", "unknown", "gastown/nux")
	run := []Event{first, second}
	want := mustTime(t, "2026-11-12T12:00:00Z")
	for cut := 0; cut <= len(run); cut++ {
		clock := NewDispatchClock()
		clock.Add(run[:cut])
		clock.Add(run[cut:])
		if got, ok := clock.Start("gt-a"); !ok || !got.Equal(want) {
			t.Errorf("cut %d: start = %v (%t), want %v", cut, got, ok, want)
		}
	}
	clock := NewDispatchClock()
	clock.Add(run)
	clock.Add(run)
	if got, ok := clock.Start("gt-a"); !ok || !got.Equal(want) {
		t.Errorf("the lines folded twice: start = %v (%t), want %v", got, ok, want)
	}
}

// A repeat spec-dispatch sling to the seat that already holds the bead is the
// same run: it must not restart the clock, or a repeated sling could keep a
// runaway bead from ever being stopped (gt-3ga5l). A sling to another seat
// means the bead went back to the pool, and the run the earlier seat held is
// not the new seat's to answer for (gt-m14shr).
func TestDispatchClockSpecDispatchSlingTargetDecidesTheRun(t *testing.T) {
	t.Parallel()
	const first = "2026-10-30T12:00:00Z"
	const second = "2026-10-30T12:10:00Z"
	for _, tt := range []struct {
		name   string
		target string
		want   string
	}{
		{name: "a repeat to the same seat keeps the run", target: "gastown/polecats/nux", want: first},
		{name: "a sling to another seat starts a new run", target: "gastown/polecats/capable", want: second},
		// A sling that names no seat cannot show the bead moved, so it keeps
		// the run: the dispatcher's repeat protection fails toward the clock
		// that stops a runaway bead, not toward a fresh one.
		{name: "a sling naming no seat keeps the run", target: "", want: first},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := NewDispatchClock()
			clock.Add([]Event{
				dispatchSlingEv(first, "gt-a", SpecDispatchActor, "gastown/polecats/nux"),
				dispatchSlingEv(second, "gt-a", SpecDispatchActor, tt.target),
			})
			if got, ok := clock.Start("gt-a"); !ok || !got.Equal(mustTime(t, tt.want)) {
				t.Errorf("start = %v (%t), want %s", got, ok, tt.want)
			}
		})
	}
}

// A same-seat sling after a real stop is a new run, because the stop wrote its
// own run end.
func TestDispatchClockStopThenSameSeatSlingStartsNewRun(t *testing.T) {
	t.Parallel()
	clock := NewDispatchClock()
	clock.Add([]Event{
		dispatchSlingEv("2026-10-30T12:00:00Z", "gt-a", SpecDispatchActor, "gastown/nux"),
		dispatchEv(TypeOverrunStop, "2026-10-30T12:30:00Z", "gt-a"),
		dispatchSlingEv("2026-10-30T13:00:00Z", "gt-a", SpecDispatchActor, "gastown/nux"),
	})
	if got, ok := clock.Start("gt-a"); !ok || !got.Equal(mustTime(t, "2026-10-30T13:00:00Z")) {
		t.Errorf("start = %v (%t), want 13:00:00Z: a stop ends the run, so the next sling starts a new one", got, ok)
	}
}

// DispatchedBy reads the run that was current at a bead's end, so a landing can
// time a bead whose seat wrote no start event. The run's own done event is at
// or after that end, so the clock must not let it drop the sling (gt-v7ptp).
func TestDispatchedByReadsTheRunCurrentAtEnd(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		evs  []Event
		end  string
		want string // "" for not found
	}{
		{
			name: "the done event at the end does not drop the run's sling",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-a"),
				dispatchEv(TypeDone, t11, "gt-a"),
			},
			end:  t11,
			want: t9,
		},
		{
			name: "a rework after the end is not what the landing times",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-a"),
				dispatchEv(TypeDone, t10, "gt-a"),
				dispatchEv(TypeSling, t11, "gt-a"),
				dispatchEv(TypeDone, t12, "gt-a"),
			},
			end:  t10,
			want: t9,
		},
		{
			name: "a re-sling to the same seat before the end keeps the run's first dispatch",
			evs: []Event{
				dispatchEv(TypeSling, t9, "gt-a"),
				dispatchEv(TypeSling, t10, "gt-a"),
				dispatchEv(TypeDone, t11, "gt-a"),
			},
			end:  t11,
			want: t9,
		},
		{
			name: "a bead the log never dispatched has no clock",
			evs:  []Event{dispatchEv(TypeSling, t9, "gt-b")},
			end:  t11,
			want: "",
		},
		{
			name: "a sling at or after the end dates no run before it",
			evs:  []Event{dispatchEv(TypeSling, t11, "gt-a")},
			end:  t11,
			want: "",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			end := mustTime(t, tt.end)
			got, seat, ok := DispatchedBy(tt.evs, "gt-a", end)
			if tt.want == "" {
				if ok {
					t.Errorf("DispatchedBy = %v; want no dispatch", got)
				}
				if seat != "" {
					t.Errorf("seat = %q; want none with no dispatch", seat)
				}
				return
			}
			if !ok || !got.Equal(mustTime(t, tt.want)) {
				t.Errorf("DispatchedBy = %v (%t), want %s", got, ok, tt.want)
			}
			// the seat is the one the dated sling named, so a landing can tell
			// whose clock it is reading (gt-v7ptp).
			if want := "gastown/polecats/gt-a"; seat != want {
				t.Errorf("seat = %q, want %q", seat, want)
			}
		})
	}
}

// dispatchDoneEv builds a done event that records the exit status gt done logs
// (DonePayloadWithStatus), so a test can tell an escalated turn from a
// submission.
func dispatchDoneEv(at, bead, status string) Event {
	return Event{
		Timestamp: at,
		Type:      TypeDone,
		Payload:   DonePayloadWithStatus(bead, "polecat/x/"+bead, status),
	}
}

// An escalated seat submits nothing, so no submission repairs a lost done event
// for it (gt-1m9gr): the event, or the run-end block gt done writes on the work
// bead for a sandbox seat whose log dies with it, is what says the run is over.
// The next dispatch of the bead must start a fresh clock: a run left open dates
// the next seat from the previous seat's sling, and the overrun guard stops it
// at once on that clock (gt-ntvac).
func TestDispatchClockEscalatedDoneEndsRun(t *testing.T) {
	t.Parallel()
	clock := NewDispatchClock()
	clock.Add([]Event{
		dispatchSlingEv(t9, "gt-a", "gastown/polecats/dementus", "gastown/polecats/dementus"),
		dispatchDoneEv(t10, "gt-a", DoneStatusEscalated),
		dispatchSlingEv(t11, "gt-a", "town/crew/overseer", "gastown/polecats/furiosa"),
	})
	got, ok := clock.Start("gt-a")
	if !ok || !got.Equal(mustTime(t, t11)) {
		t.Errorf("start = %v (%t), want %s: the escalated run's end starts the next run", got, ok, t11)
	}
}

// A done event for a submitted bead ends the run as it always has, so a rework
// slung after it is judged from its own dispatch.
func TestDispatchClockSubmittedDoneStillEndsRun(t *testing.T) {
	t.Parallel()
	clock := NewDispatchClock()
	clock.Add([]Event{
		dispatchSlingEv(t9, "gt-a", "gastown/polecats/nux", "gastown/polecats/nux"),
		dispatchDoneEv(t10, "gt-a", DoneStatusCompleted),
		dispatchSlingEv(t11, "gt-a", "gastown/polecats/capable", "gastown/polecats/capable"),
	})
	got, ok := clock.Start("gt-a")
	if !ok || !got.Equal(mustTime(t, t11)) {
		t.Errorf("start = %v (%t), want %s: the submitted run's end starts the rework", got, ok, t11)
	}
}

// A bead handed from one live seat to another keeps the clock it went out on:
// neither seat ended its turn, so there is no run end between the slings and the
// first dispatch stays the bead's clock (gt-ntvac, gt-3ga5l).
func TestDispatchClockHandoffKeepsClock(t *testing.T) {
	t.Parallel()
	clock := NewDispatchClock()
	clock.Add([]Event{
		dispatchSlingEv(t9, "gt-a", "gastown/polecats/nux", "gastown/polecats/nux"),
		dispatchSlingEv(t11, "gt-a", "gastown/polecats/capable", "gastown/polecats/capable"),
	})
	got, ok := clock.Start("gt-a")
	if !ok || !got.Equal(mustTime(t, t9)) {
		t.Errorf("start = %v (%t), want %s: a seat-to-seat handoff keeps the run", got, ok, t9)
	}
}

// A done event ends the run whatever status it carries. The status says which
// exit ended the turn; it is not a condition on the end. A done whose status the
// clock cannot read — an exit added later, or a value of another type — must
// still end the run: leaving it open is the reading that hands the next seat the
// previous seat's clock and stops it at once (gt-ntvac).
func TestDispatchClockADoneWithAnyStatusEndsTheRun(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		status interface{}
	}{
		{name: "an exit the clock does not know", status: "PHASE_COMPLETE"},
		{name: "a status that is not a string", status: 200},
		{name: "no status at all", status: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			done := dispatchDoneEv(t10, "gt-a", "")
			if tt.status == nil {
				delete(done.Payload, "status")
			} else {
				done.Payload["status"] = tt.status
			}
			clock := NewDispatchClock()
			clock.Add([]Event{
				dispatchSlingEv(t9, "gt-a", "gastown/polecats/nux", "gastown/polecats/nux"),
				done,
				dispatchSlingEv(t11, "gt-a", "gastown/polecats/capable", "gastown/polecats/capable"),
			})
			got, ok := clock.Start("gt-a")
			if !ok || !got.Equal(mustTime(t, t11)) {
				t.Errorf("start = %v (%t), want %s: every done event ends the run", got, ok, t11)
			}
		})
	}
}

// spawnEv builds the spawn line the polecat spawn writes for rig's seat polecat.
func spawnEv(at, rig, polecat string) Event {
	return Event{Timestamp: at, Type: TypeSpawn, Actor: "gt", Payload: SpawnPayload(rig, polecat)}
}

// TestFirstSpawnAfter: the earliest spawn of the seat later than the bound, by
// timestamp, zero when none parses.
func TestFirstSpawnAfter(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		evs  []Event
		want string // "" for zero
	}{
		{"two spawns after the bound, the earlier wins", []Event{spawnEv("2026-10-27T12:00:00Z", "gastown", "nux"), spawnEv(t11, "gastown", "nux")}, t11},
		{"a spawn at or before the bound is skipped", []Event{spawnEv(t9, "gastown", "nux"), spawnEv(t10, "gastown", "nux"), spawnEv(t11, "gastown", "nux")}, t11},
		{"another rig's seat of the same name is ignored", []Event{spawnEv(t11, "longeye", "nux")}, ""},
		{"another seat in the same rig is ignored", []Event{spawnEv(t11, "gastown", "capable")}, ""},
		{"only spawn of the seat has an unparseable timestamp is zero", []Event{spawnEv("not-a-time", "gastown", "nux")}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := FirstSpawnAfter(tt.evs, "gastown", "nux", mustTime(t, t10))
			if tt.want == "" {
				if !got.IsZero() {
					t.Errorf("FirstSpawnAfter = %v, want zero time", got)
				}
				return
			}
			if !got.Equal(mustTime(t, tt.want)) {
				t.Errorf("FirstSpawnAfter = %v, want %s", got, tt.want)
			}
		})
	}
}

// TestResumedSince: a seat slung another bead since the bound is interrupted, and
// the bead is resumed at its earliest sling to the seat after that interruption.
func TestResumedSince(t *testing.T) {
	t.Parallel()
	const seat, capable = "gastown/polecats/nux", "gastown/polecats/capable"
	for _, tt := range []struct {
		name        string
		evs         []Event
		since       string // "" for the zero time
		want        string // "" for zero
		interrupted bool
	}{
		{"interrupted, and the bead is slung back after it", []Event{dispatchSlingEv(t10, "gt-b", capable, seat), dispatchSlingEv(t11, "gt-a", capable, seat)}, t9, t11, true},
		{"after the latest of two interruptions, the earliest sling of the bead answers", []Event{dispatchSlingEv(t10, "gt-b", capable, seat), dispatchSlingEv(t11, "gt-a", capable, seat), dispatchSlingEv(t12, "gt-b", capable, seat), dispatchSlingEv("2026-10-27T13:00:00Z", "gt-a", capable, seat), dispatchSlingEv("2026-10-27T14:00:00Z", "gt-a", capable, seat)}, t9, "2026-10-27T13:00:00Z", true},
		{"interrupted and the bead never slung back is zero and true", []Event{dispatchSlingEv(t10, "gt-b", capable, seat)}, t9, "", true},
		{"the bead's own slings alone do not interrupt", []Event{dispatchSlingEv(t10, "gt-a", capable, seat), dispatchSlingEv(t11, "gt-a", capable, seat)}, t9, "", false},
		{"another bead slung to a different seat does not interrupt", []Event{dispatchSlingEv(t10, "gt-b", capable, capable), dispatchSlingEv(t11, "gt-a", capable, seat)}, t9, "", false},
		{"another bead slung before since does not interrupt", []Event{dispatchSlingEv(t9, "gt-b", capable, seat), dispatchSlingEv(t11, "gt-a", capable, seat)}, t10, "", false},
		{"another bead slung exactly at since interrupts", []Event{dispatchSlingEv(t10, "gt-b", capable, seat)}, t10, "", true},
		{"another bead with an unparsable time does not interrupt", []Event{dispatchSlingEv("not-a-time", "gt-b", capable, seat)}, "", "", false},
		{"a sling that names no bead does not interrupt", []Event{{Timestamp: t10, Type: TypeSling, Actor: capable, Payload: map[string]interface{}{"target": seat}}}, t9, "", false},
		{"the bead's own sling with an unparsable time is skipped", []Event{dispatchSlingEv(t10, "gt-b", capable, seat), dispatchSlingEv("not-a-time", "gt-a", capable, seat)}, t9, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			since := time.Time{}
			if tt.since != "" {
				since = mustTime(t, tt.since)
			}
			want := time.Time{}
			if tt.want != "" {
				want = mustTime(t, tt.want)
			}
			got, interrupted := ResumedSince(tt.evs, "gt-a", seat, since)
			if interrupted != tt.interrupted {
				t.Fatalf("ResumedSince interrupted = %t, want %t: the bound or target check is off", interrupted, tt.interrupted)
			}
			if !got.Equal(want) {
				t.Errorf("ResumedSince resumed = %v, want %v: the earliest sling after the latest interruption", got, want)
			}
		})
	}
}
