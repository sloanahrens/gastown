package patrolscan

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/liveness"
)

// liveQuiet sets polecat p up as a live seat working bead gt-<p>, whose
// progress evidence has stood still for quiet.
func liveQuiet(env *fakeEnv, p string, quiet time.Duration) {
	env.polecats = []string{p}
	env.verdicts[p] = liveness.Result{Verdict: liveness.Alive, Reason: "quiet", QuietFor: quiet}
	env.work[p] = &Work{ID: "gt-" + p, Status: "in_progress", Assignee: "gastown/polecats/" + p, UpdatedAt: now.Add(-time.Hour)}
}

// liveQuietStoppedOnEscalation is liveQuiet for a seat whose agent record says
// its last turn ended on an escalated exit: the record gt done's ESCALATED exit
// writes, and the one reviveAnswered reads before the escalation list.
func liveQuietStoppedOnEscalation(env *fakeEnv, p string, quiet time.Duration) {
	liveQuiet(env, p, quiet)
	env.agents[p] = AgentRecord{State: "stuck", ExitType: ExitEscalated, CleanupStatus: "has_unpushed"}
}

// reviveScanner is scanner() with a clock the test can move, for the ticks that
// must happen minutes apart.
func reviveScanner(env *fakeEnv, at *time.Time) *Scanner {
	return New(env, memLedger{}, Options{
		Now:       func() time.Time { return *at },
		IsRefusal: func(err error) bool { return errors.Is(err, errRefused) },
		SeatCap:   env.seatCapFor,
	})
}

// gt-k6t2b3: a live seat that pushed its branch and then went quiet before gt
// done has finished its work and lost its turn — after a dropped API
// connection the pane sits at an empty prompt, and a nudge cannot reach a
// sandbox seat. The tick restarts it onto the pushed branch, names the bead,
// the head and the quiet time in the reason, and records its cooldown stamp.
func TestRevivePushedSeatIsRestarted(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuiet(env, "ruby", 6*time.Minute)
	env.pushed["ruby"] = "abc1234"

	r := scanner(env, nil).Tick("gastown")

	if got := strings.Join(env.restarts, ","); got != "ruby" {
		t.Fatalf("restarts = %q, want ruby; report %v", got, r.Lines())
	}
	f := seatFinding(t, r, "ruby")
	if f.Outcome != OutcomeRevived {
		t.Fatalf("outcome = %q, want %q; report %v", f.Outcome, OutcomeRevived, r.Lines())
	}
	for _, want := range []string{"gt-ruby", "abc1234", "6m0s"} {
		if !strings.Contains(f.Detail, want) {
			t.Errorf("detail = %q, want it to name %q", f.Detail, want)
		}
	}
	if line := r.Lines()[0]; !strings.Contains(line, "1 revived") {
		t.Errorf("summary = %q, want the revival counted", line)
	}
	if got, ok := env.revived["ruby=gt-ruby"]; !ok || !got.Equal(now) {
		t.Errorf("cooldown stamp = %v (present %v), want %v", got, ok, now)
	}
}

// A stalled seat has stood still longer still, and the rule fires before the
// stall is reported: a stall on a pushed branch is finished work too.
func TestReviveStalledSeatOnAPushedBranch(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuiet(env, "ruby", 31*time.Minute)
	env.verdicts["ruby"] = liveness.Result{Verdict: liveness.Stalled, Reason: "no progress for 31m", QuietFor: 31 * time.Minute}
	env.pushed["ruby"] = "abc1234"

	r := scanner(env, nil).Tick("gastown")

	if got := strings.Join(env.restarts, ","); got != "ruby" {
		t.Fatalf("restarts = %q, want ruby; report %v", got, r.Lines())
	}
	if f := seatFinding(t, r, "ruby"); f.Outcome != OutcomeRevived {
		t.Fatalf("outcome = %q, want %q; report %v", f.Outcome, OutcomeRevived, r.Lines())
	}
}

// Every other shape of a quiet live seat is left exactly as it was: too short
// a quiet, nothing pushed since the sling, work that is submitted or held or
// not assigned, a parked seat, a heartbeat that says stuck or is inside gt
// done, a revival still inside its cooldown, and any read or write that fails.
func TestRevivePushedSeatIsLeftAlone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		setup  func(*fakeEnv)
		want   Outcome // "" = no finding
		detail string
	}{
		{"quiet 3 minutes", func(env *fakeEnv) {
			env.verdicts["ruby"] = liveness.Result{Verdict: liveness.Alive, Reason: "quiet", QuietFor: 3 * time.Minute}
		}, "", ""},
		{"nothing pushed since the sling", func(env *fakeEnv) { env.pushed["ruby"] = "" }, "", ""},
		{"work submitted for landing", func(env *fakeEnv) {
			env.work["ruby"].Labels = []string{ReadyToLandLabel}
		}, "", ""},
		{"work held from dispatch", func(env *fakeEnv) {
			env.work["ruby"].Labels = []string{"needs-human"}
		}, "", ""},
		{"work status is not an assigned one", func(env *fakeEnv) {
			env.work["ruby"].Status = "blocked"
		}, "", ""},
		{"work is closed", func(env *fakeEnv) { env.work["ruby"].Status = "closed" }, "", ""},
		{"seat parked", func(env *fakeEnv) {
			env.intents["ruby"] = intent.Record{Desired: intent.DesiredPark}
		}, "", ""},
		{"heartbeat says stuck", func(env *fakeEnv) {
			env.heartbeats["ruby"] = &Heartbeat{State: "stuck", At: now.Add(-6 * time.Minute)}
		}, OutcomeSkipped, "heartbeat says stuck"},
		{"heartbeat says exiting inside gt done", func(env *fakeEnv) {
			env.heartbeats["ruby"] = &Heartbeat{State: "exiting", At: now.Add(-time.Minute)}
		}, OutcomeSkipped, "inside gt done"},
		{"revived inside the cooldown", func(env *fakeEnv) {
			env.revived["ruby=gt-ruby"] = now.Add(-10 * time.Minute)
		}, OutcomeSkipped, "cooldown holds it"},
		{"pushed read fails", func(env *fakeEnv) {
			env.pushedErr["ruby"] = errors.New("git: bad object")
		}, OutcomeUnknown, "pushed branch unreadable"},
		{"work read fails", func(env *fakeEnv) {
			env.workErr["ruby"] = errors.New("bd list: connection refused")
		}, OutcomeUnknown, "work unreadable"},
		{"cooldown read fails", func(env *fakeEnv) {
			env.reviveReadErr["ruby=gt-ruby"] = errors.New("intent record unreadable")
		}, OutcomeUnknown, "cooldown unreadable"},
		{"recording the revival fails", func(env *fakeEnv) {
			env.markRevivedErr["ruby=gt-ruby"] = errors.New("intent lock: timed out")
		}, OutcomeUnknown, "recording the revival"},
		{"liveness unknown", func(env *fakeEnv) {
			env.verdicts["ruby"] = liveness.Result{Verdict: liveness.Unknown, Err: errors.New("tmux: no server")}
		}, OutcomeUnknown, "liveness"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newFake()
			liveQuiet(env, "ruby", 6*time.Minute)
			env.pushed["ruby"] = "abc1234"
			tc.setup(env)
			before, hadBefore := env.revived["ruby=gt-ruby"]

			r := scanner(env, nil).Tick("gastown")

			if len(env.restarts) != 0 {
				t.Fatalf("restarted %v; want none. report: %v", env.restarts, r.Lines())
			}
			f := seatFinding(t, r, "ruby")
			if f.Outcome != tc.want {
				t.Fatalf("outcome = %q, want %q. report: %v", f.Outcome, tc.want, r.Lines())
			}
			if tc.detail != "" && !strings.Contains(f.Detail, tc.detail) {
				t.Errorf("detail = %q, want it to name %q", f.Detail, tc.detail)
			}
			if after, ok := env.revived["ruby=gt-ruby"]; ok != hadBefore || !after.Equal(before) {
				t.Errorf("cooldown stamp changed from %v (present %v) to %v (present %v) for a seat that was not revived", before, hadBefore, after, ok)
			}
		})
	}
}

// The supervisor refuses a restart for a held or e-stopped seat, and the
// refusal is reported as it is for every other restart of the seat. The stamp
// written before the attempt stays, so the refused restart is not retried on
// every tick.
func TestRevivePushedSeatRefusedByTheSupervisor(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuiet(env, "ruby", 6*time.Minute)
	env.pushed["ruby"] = "abc1234"
	env.restartErr["ruby"] = errRefused

	r := scanner(env, nil).Tick("gastown")

	if got := seatFinding(t, r, "ruby").Outcome; got != OutcomeRefused {
		t.Fatalf("outcome = %q, want %q. report: %v", got, OutcomeRefused, r.Lines())
	}
	if _, ok := env.revived["ruby=gt-ruby"]; !ok {
		t.Errorf("the refused attempt left no cooldown stamp; it would be retried every tick")
	}
}

// A seat revived and quiet again inside the 30-minute cooldown is reported and
// not restarted again, so a seat that genuinely cannot finish does not loop.
// The cooldown is the stamp the scan wrote before the restart, so a later
// supervisor action on the seat cannot erase it.
func TestReviveQuietAgainInsideTheCooldownIsReportedNotRestarted(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuiet(env, "ruby", 6*time.Minute)
	env.pushed["ruby"] = "abc1234"
	at := now
	s := reviveScanner(env, &at)

	if r := s.Tick("gastown"); len(env.restarts) != 1 {
		t.Fatalf("restarts = %v, want the one revival; report %v", env.restarts, r.Lines())
	}

	// Ten minutes on, the revived session is quiet again, its branch is still
	// the pushed one, and the supervisor has since written other actions on
	// the seat. The cooldown survives them.
	at = now.Add(10 * time.Minute)
	rec := env.intents["ruby"]
	rec.LastAction = nil
	rec.Restarts = append(rec.Restarts, now.Add(2*time.Minute))
	env.intents["ruby"] = rec
	env.verdicts["ruby"] = liveness.Result{Verdict: liveness.Alive, Reason: "quiet", QuietFor: 11 * time.Minute}
	r := s.Tick("gastown")

	if len(env.restarts) != 1 {
		t.Fatalf("restarts = %v, want no second restart inside the cooldown; report %v", env.restarts, r.Lines())
	}
	f := seatFinding(t, r, "ruby")
	if f.Outcome != OutcomeSkipped {
		t.Fatalf("outcome = %q, want %q; report %v", f.Outcome, OutcomeSkipped, r.Lines())
	}
	for _, want := range []string{"gt-ruby", "10m0s", "30m0s"} {
		if !strings.Contains(f.Detail, want) {
			t.Errorf("detail = %q, want it to name %q", f.Detail, want)
		}
	}
}

// The cooldown is per bead: the seat's revival of another bead does not hold
// this one.
func TestReviveCooldownIsPerBead(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuiet(env, "ruby", 6*time.Minute)
	env.pushed["ruby"] = "abc1234"
	env.revived["ruby=gt-other"] = now.Add(-10 * time.Minute)

	r := scanner(env, nil).Tick("gastown")

	if got := strings.Join(env.restarts, ","); got != "ruby" {
		t.Fatalf("restarts = %q, want ruby; report %v", got, r.Lines())
	}
	if got := seatFinding(t, r, "ruby").Outcome; got != OutcomeRevived {
		t.Fatalf("outcome = %q, want %q; report %v", got, OutcomeRevived, r.Lines())
	}
}

// The cooldown ends at 30 minutes: a stamp older than that does not hold the
// seat, so a seat that lost its turn again is revived again.
func TestReviveCooldownExpiresAfterThirtyMinutes(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuiet(env, "ruby", 6*time.Minute)
	env.pushed["ruby"] = "abc1234"
	env.revived["ruby=gt-ruby"] = now.Add(-31 * time.Minute)

	r := scanner(env, nil).Tick("gastown")

	if got := strings.Join(env.restarts, ","); got != "ruby" {
		t.Fatalf("restarts = %q, want ruby; report %v", got, r.Lines())
	}
	if got := seatFinding(t, r, "ruby").Outcome; got != OutcomeRevived {
		t.Fatalf("outcome = %q, want %q; report %v", got, OutcomeRevived, r.Lines())
	}
}

// A restart that failed after the stamp was written is not retried every tick:
// the first tick reports the failure and the cooldown holds the next one.
func TestReviveFailedRestartSpendsTheCooldown(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuiet(env, "ruby", 6*time.Minute)
	env.pushed["ruby"] = "abc1234"
	restartErr := errors.New("tmux: server exited")
	env.restartErr["ruby"] = restartErr
	at := now
	s := reviveScanner(env, &at)

	r := s.Tick("gastown")

	f := seatFinding(t, r, "ruby")
	if f.Outcome != OutcomeFailed {
		t.Fatalf("outcome = %q, want %q; report %v", f.Outcome, OutcomeFailed, r.Lines())
	}
	if !strings.Contains(f.Detail, restartErr.Error()) {
		t.Errorf("detail = %q, want it to carry %q", f.Detail, restartErr)
	}
	if _, ok := env.revived["ruby=gt-ruby"]; !ok {
		t.Fatalf("a failed restart left no cooldown stamp; the next tick would retry it")
	}

	at = now.Add(10 * time.Minute)
	env.verdicts["ruby"] = liveness.Result{Verdict: liveness.Alive, Reason: "quiet", QuietFor: 16 * time.Minute}
	r = s.Tick("gastown")

	if len(env.restarts) != 0 {
		t.Fatalf("restarts = %v, want no retry inside the cooldown; report %v", env.restarts, r.Lines())
	}
	if got := seatFinding(t, r, "ruby").Outcome; got != OutcomeSkipped {
		t.Fatalf("outcome = %q, want %q; report %v", got, OutcomeSkipped, r.Lines())
	}
}

// The exiting heartbeat only holds the seat while it is fresh: past
// HeartbeatFresh it is the previous session's and the revival goes ahead.
func TestReviveStaleExitingHeartbeatDoesNotHoldTheSeat(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuiet(env, "ruby", 6*time.Minute)
	env.pushed["ruby"] = "abc1234"
	env.heartbeats["ruby"] = &Heartbeat{State: "exiting", At: now.Add(-10 * time.Minute)}

	r := scanner(env, nil).Tick("gastown")

	if got := strings.Join(env.restarts, ","); got != "ruby" {
		t.Fatalf("restarts = %q, want ruby on a stale exiting heartbeat; report %v", got, r.Lines())
	}
	if got := seatFinding(t, r, "ruby").Outcome; got != OutcomeRevived {
		t.Fatalf("outcome = %q, want %q; report %v", got, OutcomeRevived, r.Lines())
	}
}

// answeredEscalation is an escalation ruby raised for its open bead gt-ruby,
// closed closedAgo before now, with a close reason the restart must carry.
func answeredEscalation(id string, closedAgo time.Duration) Escalation {
	return Escalation{ID: id, EscalatedBy: "gastown/polecats/ruby", RelatedBead: "gt-ruby",
		CloseReason: "use the staging key", CreatedAt: now.Add(-30 * time.Minute), ClosedAt: now.Add(-closedAgo)}
}

// gt-r3c58b: a live seat that stopped on an escalation of its own for its open
// bead, and then went quiet, is waiting on an answer its session never read: a
// sandbox seat cannot be nudged, and the close nudge only reaches a seat that
// saw the escalation open. The escalation was closed after the seat's last
// output, so the tick restarts the seat, whether or not it pushed, names the
// escalation and its close reason, and stamps the revival cooldown.
func TestReviveAnsweredSeatIsRestarted(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuietStoppedOnEscalation(env, "ruby", 10*time.Minute)
	env.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}

	r := scanner(env, nil).Tick("gastown")

	if got := strings.Join(env.restarts, ","); got != "ruby" {
		t.Fatalf("restarts = %q, want ruby; report %v", got, r.Lines())
	}
	f := seatFinding(t, r, "ruby")
	if f.Outcome != OutcomeRevived {
		t.Fatalf("outcome = %q, want %q; report %v", f.Outcome, OutcomeRevived, r.Lines())
	}
	for _, want := range []string{"gt-ruby", "hq-7", "use the staging key"} {
		if !strings.Contains(f.Detail, want) {
			t.Errorf("detail = %q, want it to name %q", f.Detail, want)
		}
	}
	if got, ok := env.revived["ruby=gt-ruby"]; !ok || !got.Equal(now) {
		t.Errorf("cooldown stamp = %v (present %v), want %v", got, ok, now)
	}
}

// Every other shape of an answered-looking seat is left alone: an escalation
// closed before the seat's last output (it answered itself, or kept working),
// one closed under the two-minute grace, one still open beside a closed one, a
// submitted bead, a heartbeat that says stuck, a seat with no escalation, and a
// record that does not say the seat stopped on one.
func TestReviveAnsweredSeatIsLeftAlone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		setup  func(*fakeEnv)
		want   Outcome // "" = no finding
		detail string
	}{
		{"escalation closed before the last output", func(env *fakeEnv) {
			env.raised = []Escalation{answeredEscalation("hq-7", 20*time.Minute)}
		}, "", ""},
		{"escalation closed 1 minute ago", func(env *fakeEnv) {
			env.raised = []Escalation{answeredEscalation("hq-7", time.Minute)}
		}, OutcomeSkipped, "close nudge"},
		{"open beside a closed one", func(env *fakeEnv) {
			open := answeredEscalation("hq-8", 0)
			open.ClosedAt, open.Open = time.Time{}, true
			env.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute), open}
		}, "", ""},
		{"closed with no close time beside a closed one", func(env *fakeEnv) {
			unclosed := answeredEscalation("hq-8", 0)
			unclosed.ClosedAt = time.Time{}
			env.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute), unclosed}
		}, OutcomeSkipped, "no close time"},
		{"work submitted for landing", func(env *fakeEnv) {
			env.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}
			env.work["ruby"].Labels = []string{ReadyToLandLabel}
		}, "", ""},
		{"heartbeat says stuck", func(env *fakeEnv) {
			env.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}
			env.heartbeats["ruby"] = &Heartbeat{State: "stuck", At: now.Add(-6 * time.Minute)}
		}, OutcomeSkipped, "heartbeat says stuck"},
		{"no escalation of the seat's names the bead", func(env *fakeEnv) {
			e := answeredEscalation("hq-7", 6*time.Minute)
			e.RelatedBead = "gt-other"
			env.raised = []Escalation{e}
		}, "", ""},
		{"record does not say the seat stopped on an escalation", func(env *fakeEnv) {
			env.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}
			env.agents["ruby"] = AgentRecord{State: "working"}
		}, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newFake()
			liveQuietStoppedOnEscalation(env, "ruby", 10*time.Minute)
			tc.setup(env)

			r := scanner(env, nil).Tick("gastown")

			if len(env.restarts) != 0 {
				t.Fatalf("restarts = %v, want none; report %v", env.restarts, r.Lines())
			}
			f := seatFinding(t, r, "ruby")
			if f.Outcome != tc.want {
				t.Fatalf("outcome = %q, want %q; report %v", f.Outcome, tc.want, r.Lines())
			}
			if tc.detail != "" && !strings.Contains(f.Detail, tc.detail) {
				t.Errorf("detail = %q, want it to name %q", f.Detail, tc.detail)
			}
		})
	}
}

// Unmeasured answers act on nothing: an escalation list, an agent record or a
// liveness read that cannot be read are reported unknown for a seat the rule
// applies to, and never restart it.
func TestReviveAnsweredUnmeasuredActsOnNothing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setup   func(*fakeEnv)
		outcome Outcome
		detail  string
	}{
		{"escalation list unreadable", func(env *fakeEnv) {
			env.agents["ruby"] = AgentRecord{State: "stuck", ExitType: ExitEscalated}
			env.raisedErr = errors.New("bd list escalations: connection refused")
		}, OutcomeUnknown, "escalations unreadable"},
		{"agent record unreadable", func(env *fakeEnv) {
			env.stateErr["ruby"] = errors.New("bd show: exit status 1")
		}, OutcomeUnknown, "agent state unreadable"},
		{"liveness unknown", func(env *fakeEnv) {
			env.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}
			env.verdicts["ruby"] = liveness.Result{Verdict: liveness.Unknown, Err: errors.New("tmux: no server")}
		}, OutcomeUnknown, "liveness"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newFake()
			liveQuiet(env, "ruby", 10*time.Minute)
			tc.setup(env)

			r := scanner(env, nil).Tick("gastown")

			if len(env.restarts) != 0 {
				t.Fatalf("restarts = %v, want none; report %v", env.restarts, r.Lines())
			}
			f := seatFinding(t, r, "ruby")
			if f.Outcome != tc.outcome || !strings.Contains(f.Detail, tc.detail) {
				t.Fatalf("finding = %q %q, want %q with %q; report %v", f.Outcome, f.Detail, tc.outcome, tc.detail, r.Lines())
			}
		})
	}
}

// The town-wide escalation list is read only for a seat whose record says it
// stopped on an escalation, so an outage of it is not reported unknown on every
// other quiet seat (gt-ywpshe).
func TestReviveAnsweredUnmeasuredActsOnNothingForQuietSeatsThatNeverEscalated(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuiet(env, "opal", 10*time.Minute)
	liveQuiet(env, "ruby", 10*time.Minute)
	env.polecats = []string{"opal", "ruby"}
	env.raisedErr = errors.New("bd list escalations: connection refused")

	r := scanner(env, nil).Tick("gastown")

	if len(env.restarts) != 0 {
		t.Fatalf("restarts = %v, want none; report %v", env.restarts, r.Lines())
	}
	if got := r.Count(OutcomeUnknown); got != 0 {
		t.Fatalf("unknown findings = %d, want none for seats that never escalated; report %v", got, r.Lines())
	}
	for _, p := range []string{"opal", "ruby"} {
		if f := seatFinding(t, r, p); f.Outcome != "" {
			t.Fatalf("finding for %s = %q %q, want none; report %v", p, f.Outcome, f.Detail, r.Lines())
		}
	}
}

// A second firing inside the cooldown is reported and not restarted: the seat
// was revived for the answer ten minutes ago, and the cooldown stamp holds it.
func TestReviveAnsweredInsideTheCooldownIsReportedNotRestarted(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuietStoppedOnEscalation(env, "ruby", 10*time.Minute)
	env.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}
	at := now
	s := reviveScanner(env, &at)

	if r := s.Tick("gastown"); len(env.restarts) != 1 {
		t.Fatalf("restarts = %v, want the one revival; report %v", env.restarts, r.Lines())
	}

	at = now.Add(10 * time.Minute)
	env.verdicts["ruby"] = liveness.Result{Verdict: liveness.Alive, Reason: "quiet", QuietFor: 20 * time.Minute}
	r := s.Tick("gastown")

	if len(env.restarts) != 1 {
		t.Fatalf("restarts = %v, want no second restart inside the cooldown; report %v", env.restarts, r.Lines())
	}
	f := seatFinding(t, r, "ruby")
	if f.Outcome != OutcomeSkipped || !strings.Contains(f.Detail, "cooldown holds") {
		t.Fatalf("finding = %q %q, want skipped by the cooldown; report %v", f.Outcome, f.Detail, r.Lines())
	}
}

// cutFake is the shared fake with the optional StreamCutter extension: cut
// answers StreamCut per seat, and cutErr makes the read fail.
type cutFake struct {
	*fakeEnv
	cut    map[string]bool
	cutErr map[string]error
}

func (f *cutFake) StreamCut(_, p string) (bool, error) { return f.cut[p], f.cutErr[p] }

// gt-ze3t74: a live seat whose model stream was cut before it pushed matches
// neither revival rule and idles at its prompt. reviveCut restarts it onto its
// preserved worktree with the bead still hooked, once per bead per cooldown.
func TestReviveCutFuncRestartsTheSeat(t *testing.T) {
	t.Parallel()
	base := newFake()
	liveQuiet(base, "ruby", reviveQuiet)
	base.work["ruby"].Status = "hooked"
	env := &cutFake{fakeEnv: base, cut: map[string]bool{"ruby": true}, cutErr: map[string]error{}}
	at := now
	s := scanner(base, nil)
	s.o.Now = func() time.Time { return at }
	s.env = env

	f, ok := s.reviveCut("gastown", "ruby", base.verdicts["ruby"])
	if !ok || f.Outcome != OutcomeRevived || !strings.Contains(f.Detail, "gt-ruby after 5m0s quiet: its model stream was cut") {
		t.Fatalf("reviveCut = %q ok=%v detail %q, want revived on a cut stream", f.Outcome, ok, f.Detail)
	}
	if got := strings.Join(base.restarts, ","); got != "ruby" {
		t.Fatalf("restarts = %q, want ruby", got)
	}

	// Ten minutes on, the revived seat is quiet again and its transcript still
	// ends cut: the cooldown holds it, not a second restart.
	at = now.Add(10 * time.Minute)
	f, ok = s.reviveCut("gastown", "ruby", liveness.Result{Verdict: liveness.Alive, QuietFor: 15 * time.Minute})
	if !ok || f.Outcome != OutcomeSkipped || len(base.restarts) != 1 {
		t.Fatalf("second call = %q ok=%v restarts=%v, want the cooldown to skip it", f.Outcome, ok, base.restarts)
	}
}

// reviveCut acts on nothing for every other quiet seat: a host without the
// StreamCutter extension, a quiet under five minutes, a transcript that does
// not end cut, a stuck heartbeat, submitted or held work, and a read that
// cannot answer.
func TestReviveCutFuncLeavesTheOtherSeatsAlone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		noCutter bool
		labels   []string
		setup    func(*cutFake)
		want     Outcome // "" = no finding
		detail   string
	}{
		{"env without StreamCutter", true, nil, nil, "", ""},
		{"quiet under five minutes", false, nil, func(env *cutFake) {
			env.verdicts["ruby"] = liveness.Result{Verdict: liveness.Alive, QuietFor: 4 * time.Minute}
		}, "", ""},
		{"stream not cut", false, nil, func(env *cutFake) { env.cut["ruby"] = false }, "", ""},
		{"heartbeat says stuck", false, nil, func(env *cutFake) { env.heartbeats["ruby"] = &Heartbeat{State: "stuck"} }, OutcomeSkipped, "heartbeat says stuck"},
		{"work submitted", false, []string{ReadyToLandLabel}, nil, "", ""},
		{"work held from dispatch", false, []string{"needs-human"}, nil, "", ""},
		{"work read fails", false, nil, func(env *cutFake) { env.workErr["ruby"] = errors.New("bd list: connection refused") }, OutcomeUnknown, "work unreadable"},
		{"StreamCut read fails", false, nil, func(env *cutFake) { env.cutErr["ruby"] = errors.New("transcript: sandbox unreachable") }, OutcomeUnknown, "model stream unreadable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := newFake()
			liveQuiet(base, "ruby", 6*time.Minute)
			env := &cutFake{fakeEnv: base, cut: map[string]bool{"ruby": true}, cutErr: map[string]error{}}
			base.work["ruby"].Labels = tc.labels
			if tc.setup != nil {
				tc.setup(env)
			}
			s := scanner(base, nil)
			s.env = env
			if tc.noCutter {
				s.env = base
			}

			f, ok := s.reviveCut("gastown", "ruby", base.verdicts["ruby"])

			if wantOK := tc.want != ""; ok != wantOK {
				t.Fatalf("reviveCut ok=%v (%q %q), want ok=%v", ok, f.Outcome, f.Detail, wantOK)
			}
			if ok && (f.Outcome != tc.want || !strings.Contains(f.Detail, tc.detail)) {
				t.Fatalf("finding = %q %q, want %q with %q", f.Outcome, f.Detail, tc.want, tc.detail)
			}
			if len(base.restarts) != 0 || len(base.revived) != 0 {
				t.Fatalf("restarts = %v, stamps = %v; want none", base.restarts, base.revived)
			}
		})
	}
}

// datedCutFake is cutFake with the optional StreamCutDater extension: cutAt is
// the time of each seat's cut record, and the zero time is one that does not parse.
type datedCutFake struct {
	*cutFake
	cutAt map[string]time.Time
	reads int // StreamCutAt calls, so a test can say a guarded seat costs no read
}

func (f *datedCutFake) StreamCutAt(_, p string) (bool, time.Time, error) {
	f.reads++
	return f.cut[p], f.cutAt[p], f.cutErr[p]
}

// gt-0lajvh: a seat whose stream was cut is as quiet as the cut record is old,
// so reviveCut revives it on the pass that first sees it instead of waiting
// for a second sample. A host without StreamCutDater keeps the quiet rule.
func TestReviveCutDatedAgesTheCut(t *testing.T) {
	t.Parallel()
	streamErr := errors.New("transcript: sandbox unreachable")
	cases := []struct {
		name    string
		quiet   time.Duration // the baseline sample's QuietFor
		cutAt   time.Time
		cut     bool
		cutErr  error
		noDater bool    // a host offering only StreamCutter
		want    Outcome // "" = no finding
		detail  string
	}{
		{"baseline sample, cut six minutes old: revived", 0, now.Add(-6 * time.Minute), true, nil, false, OutcomeRevived, "after 6m0s quiet: its model stream was cut"},
		{"baseline sample, cut two minutes old: left alone", 0, now.Add(-2 * time.Minute), true, nil, false, "", ""},
		{"quiet six minutes, unparseable cut time: revived as now", 6 * time.Minute, time.Time{}, true, nil, false, OutcomeRevived, "after 6m0s quiet: its model stream was cut"},
		{"baseline sample, no cut: left alone", 0, now.Add(-6 * time.Minute), false, nil, false, "", ""},
		{"quiet six minutes, stream unreadable: unknown", 6 * time.Minute, now.Add(-6 * time.Minute), true, streamErr, false, OutcomeUnknown, "model stream unreadable"},
		{"baseline sample, stream unreadable: unknown, never 'not old enough'", 0, now.Add(-6 * time.Minute), true, streamErr, false, OutcomeUnknown, "model stream unreadable"},
		{"quiet ten minutes, stream unreadable: unknown", 10 * time.Minute, time.Time{}, false, streamErr, false, OutcomeUnknown, "model stream unreadable: transcript: sandbox unreachable"},
		{"StreamCutter only, baseline sample, cut six minutes old: left alone as before", 0, now.Add(-6 * time.Minute), true, nil, true, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := newFake()
			liveQuiet(base, "ruby", tc.quiet)
			cut := &cutFake{fakeEnv: base, cut: map[string]bool{"ruby": tc.cut}, cutErr: map[string]error{}}
			if tc.cutErr != nil {
				cut.cutErr["ruby"] = tc.cutErr
			}
			s := scanner(base, nil)
			s.o.Now = func() time.Time { return now }
			s.env = cut
			if !tc.noDater {
				s.env = &datedCutFake{cutFake: cut, cutAt: map[string]time.Time{"ruby": tc.cutAt}}
			}

			f, ok := s.reviveCut("gastown", "ruby", base.verdicts["ruby"])

			if wantOK := tc.want != ""; ok != wantOK {
				t.Fatalf("reviveCut ok=%v (%q %q), want ok=%v", ok, f.Outcome, f.Detail, wantOK)
			}
			if ok && (f.Outcome != tc.want || !strings.Contains(f.Detail, tc.detail)) {
				t.Fatalf("finding = %q %q, want %q with %q", f.Outcome, f.Detail, tc.want, tc.detail)
			}
			if restarted := len(base.restarts) == 1; restarted != (tc.want == OutcomeRevived) {
				t.Fatalf("restarts = %v, want a restart only when revived", base.restarts)
			}
		})
	}
}

// gt-0lajvh: the guards run before the dated read, so a seat a guard holds costs
// no backend read, and an unreadable cut time makes the seat Unknown whatever
// its quiet time.
func TestReviveCutDatedGuardsRunBeforeTheRead(t *testing.T) {
	t.Parallel()
	base := newFake()
	liveQuiet(base, "ruby", 10*time.Minute)
	base.heartbeats["ruby"] = &Heartbeat{State: "stuck", At: now.Add(-6 * time.Minute)}
	cut := &cutFake{fakeEnv: base, cut: map[string]bool{"ruby": true}, cutErr: map[string]error{}}
	dated := &datedCutFake{cutFake: cut, cutAt: map[string]time.Time{"ruby": now.Add(-6 * time.Minute)}}
	s := scanner(base, nil)
	s.o.Now = func() time.Time { return now }
	s.env = dated

	f, ok := s.reviveCut("gastown", "ruby", base.verdicts["ruby"])

	if !ok || f.Outcome != OutcomeSkipped || !strings.Contains(f.Detail, "heartbeat says stuck") {
		t.Fatalf("reviveCut = %q %q ok=%v, want the heartbeat skip", f.Outcome, f.Detail, ok)
	}
	if dated.reads != 0 {
		t.Fatalf("StreamCutAt was read %d times for a seat its heartbeat holds, want none", dated.reads)
	}
}

// gt-hd29ip: the Alive tick runs reviveCut after revivePushed and before
// reviveAnswered, so a cut seat is restarted and a pushed one is revived first.
// gt-qmf0d3: a stream that cannot be read no longer skips an answered
// escalation, while an unreadable work record is still returned at once.
func TestReviveCutTickAliveCallsTheRule(t *testing.T) {
	t.Parallel()
	streamErr := errors.New("transcript: sandbox unreachable")
	cases := []struct {
		name      string
		pushed    string
		escalated bool
		cut       bool
		cutErr    error
		want      Outcome // "" = no finding
		detail    string
	}{
		{name: "cut stream, nothing pushed", cut: true, want: OutcomeRevived, detail: "model stream was cut"},
		{name: "cut stream and a pushed branch: revivePushed first", pushed: "abc1234", cut: true, want: OutcomeRevived, detail: "abc1234"},
		{name: "cut stream after an answered escalation: reviveCut first", escalated: true, cut: true, want: OutcomeRevived, detail: "model stream was cut"},
		{name: "stream not cut", want: ""},
		{name: "stream not cut, answered escalation: reviveAnswered restarts", escalated: true, want: OutcomeRevived, detail: "hq-7"},
		{name: "stream unreadable after an answered escalation: reviveAnswered still restarts", escalated: true, cut: true, cutErr: streamErr, want: OutcomeRevived, detail: "hq-7"},
		{name: "stream unreadable, no escalation: the Unknown is returned", cut: true, cutErr: streamErr, want: OutcomeUnknown, detail: "model stream unreadable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := newFake()
			liveQuiet(base, "ruby", reviveQuiet)
			base.pushed["ruby"] = tc.pushed
			if tc.escalated {
				liveQuietStoppedOnEscalation(base, "ruby", 10*time.Minute)
				base.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}
			}
			cutErr := map[string]error{}
			if tc.cutErr != nil {
				cutErr["ruby"] = tc.cutErr
			}
			s := scanner(base, nil)
			s.env = &cutFake{fakeEnv: base, cut: map[string]bool{"ruby": tc.cut}, cutErr: cutErr}
			r := s.Tick("gastown")
			f := seatFinding(t, r, "ruby")
			restarted := len(base.restarts) > 0
			if restarted != (tc.want == OutcomeRevived) || f.Outcome != tc.want || !strings.Contains(f.Detail, tc.detail) {
				t.Fatalf("restarted %v, finding %q %q; want outcome %q with %q. report %v", restarted, f.Outcome, f.Detail, tc.want, tc.detail, r.Lines())
			}
		})
	}
}

// gt-qmf0d3: only the failed model-stream read is held for reviveAnswered. The
// Unknown from an unreadable work record is returned at once, so reviveAnswered
// never runs for it — an answered escalation may pass a bad stream, but never a
// work read the seat cannot be restarted from. In the tick revivePushed runs
// first and reports the same work error, so this calls the helper directly; the
// heartbeat spy proves reviveAnswered stays out: reviveCutMemo's own guard reads
// it once, and a run of reviveAnswered would read it a second time.
func TestReviveCutThenAnsweredReturnsUnreadableWorkAtOnce(t *testing.T) {
	t.Parallel()
	base := newFake()
	liveQuietStoppedOnEscalation(base, "ruby", 10*time.Minute)
	base.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}
	base.workErr["ruby"] = errors.New("bd list: connection refused")
	env := &heartbeatSpy{cutFake: &cutFake{fakeEnv: base, cut: map[string]bool{"ruby": true}, cutErr: map[string]error{}}}
	s := scanner(base, nil)
	s.env = env

	f, ok := s.reviveCutThenAnswered("gastown", "ruby", base.verdicts["ruby"], &workMemo{})

	if !ok || f.Outcome != OutcomeUnknown || !strings.Contains(f.Detail, "work unreadable") {
		t.Fatalf("finding = %q %q ok=%v, want Unknown work unreadable", f.Outcome, f.Detail, ok)
	}
	if len(base.restarts) != 0 {
		t.Fatalf("restarts = %v, want none", base.restarts)
	}
	if env.beats != 1 {
		t.Fatalf("heartbeat read %d times, want 1 (reviveCutMemo's guard only); reviveAnswered must not run", env.beats)
	}
}

// heartbeatSpy counts Heartbeat calls so a test can tell whether the rule after
// reviveCut ran.
type heartbeatSpy struct {
	*cutFake
	beats int
}

func (f *heartbeatSpy) Heartbeat(rig, p string) *Heartbeat {
	f.beats++
	return f.cutFake.Heartbeat(rig, p)
}

// gt-1ytjck: the Stalled tick runs reviveCut after revivePushed and before
// reviveAnswered, so a cut stalled seat is restarted and a pushed one revived first.
//
// gt-x6wnaz: the Stalled tick holds an unreadable model stream for reviveAnswered,
// as the Alive tick does. An answered escalation restarts the seat; with none the
// held Unknown is reported.
func TestReviveCutTickStalledCallsTheRule(t *testing.T) {
	t.Parallel()
	streamErr := errors.New("transcript: sandbox unreachable")
	cases := []struct {
		name      string
		pushed    string
		escalated bool
		cut       bool
		cutErr    error
		want      Outcome
		detail    string
	}{
		{name: "cut stream, nothing pushed", cut: true, want: OutcomeRevived, detail: "model stream was cut"},
		{name: "cut and pushed: revivePushed first", pushed: "abc1234", cut: true, want: OutcomeRevived, detail: "abc1234"},
		{name: "cut after an answered escalation: reviveCut first", escalated: true, cut: true, want: OutcomeRevived, detail: "model stream was cut"},
		{name: "stream not cut: the stall is reported", want: OutcomeStalled, detail: "no progress"},
		{name: "stream unreadable after an answered escalation: reviveAnswered still restarts", escalated: true, cut: true, cutErr: streamErr, want: OutcomeRevived, detail: "hq-7"},
		{name: "stream unreadable, no escalation: the Unknown is returned", cut: true, cutErr: streamErr, want: OutcomeUnknown, detail: "model stream unreadable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := newFake()
			quiet := reviveQuiet
			if tc.escalated {
				quiet = 10 * time.Minute
			}
			liveQuiet(base, "ruby", reviveQuiet)
			if tc.escalated {
				liveQuietStoppedOnEscalation(base, "ruby", quiet)
				base.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}
			}
			base.verdicts["ruby"] = liveness.Result{Verdict: liveness.Stalled, Reason: "no progress", QuietFor: quiet}
			base.pushed["ruby"] = tc.pushed
			cutErr := map[string]error{}
			if tc.cutErr != nil {
				cutErr["ruby"] = tc.cutErr
			}
			s := scanner(base, nil)
			s.env = &cutFake{fakeEnv: base, cut: map[string]bool{"ruby": tc.cut}, cutErr: cutErr}
			r := s.Tick("gastown")
			f := seatFinding(t, r, "ruby")
			if restarted := len(base.restarts) > 0; restarted != (tc.want == OutcomeRevived) || f.Outcome != tc.want || !strings.Contains(f.Detail, tc.detail) {
				t.Fatalf("restarts %v, finding %q %q; want %q with %q. report %v", base.restarts, f.Outcome, f.Detail, tc.want, tc.detail, r.Lines())
			}
		})
	}
}

// A stall after an answered escalation is the same waiting seat, only quieter,
// so the rule fires before the stall is reported.
func TestReviveAnsweredStalledSeatIsRestarted(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuietStoppedOnEscalation(env, "ruby", 31*time.Minute)
	env.verdicts["ruby"] = liveness.Result{Verdict: liveness.Stalled, Reason: "no progress for 31m", QuietFor: 31 * time.Minute}
	env.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}

	r := scanner(env, nil).Tick("gastown")

	if got := strings.Join(env.restarts, ","); got != "ruby" {
		t.Fatalf("restarts = %q, want ruby; report %v", got, r.Lines())
	}
	if f := seatFinding(t, r, "ruby"); f.Outcome != OutcomeRevived {
		t.Fatalf("outcome = %q, want %q; report %v", f.Outcome, OutcomeRevived, r.Lines())
	}
}

// gt-fa2lky, piece 1 of 3: revivePushed reads a quiet seat's work through a
// per-seat memo the tick opens once. The memo answers its first call from
// AssignedWork and every later call with that read's work and error, a failed
// read included, so the rules a later piece moves onto it share one read.
func TestReviveWorkMemoReadsOnce(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		fail bool
	}{
		{"the read answers", false},
		{"the read fails", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newFake()
			liveQuiet(env, "ruby", 6*time.Minute)
			var readErr error
			if tc.fail {
				readErr = errors.New("bd list: connection refused")
				env.workErr["ruby"] = readErr
			}
			s := scanner(env, nil)
			memo := &workMemo{}

			first, firstErr := s.reviveWork("gastown", "ruby", memo)
			second, secondErr := s.reviveWork("gastown", "ruby", memo)

			if got := len(env.workReads); got != 1 {
				t.Errorf("AssignedWork calls = %d, want 1 for one seat's memo", got)
			}
			if firstErr != readErr || secondErr != readErr {
				t.Errorf("errors = %v then %v, want %v both times", firstErr, secondErr, readErr)
			}
			if tc.fail {
				if first != nil || second != nil {
					t.Errorf("work = %v then %v, want nil while the read fails", first, second)
				}
				return
			}
			if first != env.work["ruby"] || second != first {
				t.Errorf("work = %v then %v, want the seat's bead both times", first, second)
			}
		})
	}
}

// gt-1ks9i5, piece 2 of 3: reviveAnswered reads the seat's work through the
// same per-seat memo revivePushed uses, so one tick reads AssignedWork once for
// a quiet seat rather than once per rule. The seat has no pushed branch and no
// escalation, so both rules return without acting and the tick's only work read
// is the shared one.
func TestReviveReadsWorkOnce(t *testing.T) {
	t.Parallel()
	env := newFake()
	liveQuiet(env, "ruby", 10*time.Minute)

	scanner(env, nil).Tick("gastown")

	if got := len(env.workReads); got != 1 {
		t.Fatalf("AssignedWork calls = %d (%v), want 1 for one quiet seat; the revive rules share the tick's memo", got, env.workReads)
	}
}

// gt-ph0tc2, piece 3 of 3: reviveCut reads the seat's work through the tick's
// memo too, so the whole Alive revive chain (revivePushed, reviveCut,
// reviveAnswered) reads AssignedWork once for a quiet seat. The host is a
// StreamCutter that reports no cut, so reviveCut reaches its work read and
// revives nothing; the seat has no pushed branch and no escalation, so the
// chain restarts nothing.
func TestReviveChainReadsWorkOnce(t *testing.T) {
	t.Parallel()
	base := newFake()
	liveQuiet(base, "ruby", 10*time.Minute)
	s := scanner(base, nil)
	s.env = &cutFake{fakeEnv: base}

	r := s.Tick("gastown")

	if got := len(base.workReads); got != 1 {
		t.Fatalf("AssignedWork calls = %d (%v), want 1 for one quiet seat across revivePushed, reviveCut and reviveAnswered; report %v", got, base.workReads, r.Lines())
	}
	if len(base.restarts) != 0 {
		t.Fatalf("restarts = %v, want none: no push, no cut and no escalation; report %v", base.restarts, r.Lines())
	}
}

// escalationReadFake records the rig of each escalation read a tick makes.
type escalationReadFake struct {
	*fakeEnv
	reads []string
}

func (f *escalationReadFake) PolecatEscalations(rig string) ([]Escalation, error) {
	f.reads = append(f.reads, rig)
	return f.fakeEnv.PolecatEscalations(rig)
}

// gt-ryj7ud: a tick over several quiet stopped seats makes one escalation read,
// not one per seat. Answered, each answered seat is restarted; failed, each seat
// is Unknown "escalations unreadable" and none is restarted.
func TestReviveReadsEscalationsOnce(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("fail=", fail), func(t *testing.T) {
			t.Parallel()
			base := newFake()
			var raised []Escalation
			for _, p := range []string{"opal", "quartz", "ruby"} {
				liveQuietStoppedOnEscalation(base, p, 10*time.Minute)
				e := answeredEscalation("hq-"+p, 6*time.Minute)
				e.EscalatedBy, e.RelatedBead = "gastown/polecats/"+p, "gt-"+p
				raised = append(raised, e)
			}
			base.polecats = []string{"opal", "quartz", "ruby"}
			base.raised = raised
			if fail {
				base.raisedErr = errors.New("bd list escalations: connection refused")
			}
			wrap := &escalationReadFake{fakeEnv: base}
			s := scanner(base, nil)
			s.env = wrap

			r := s.Tick("gastown")

			if len(wrap.reads) != 1 {
				t.Fatalf("PolecatEscalations calls = %v, want one for three quiet stopped seats; report %v", wrap.reads, r.Lines())
			}
			if fail {
				if len(base.restarts) != 0 {
					t.Errorf("restarts = %v, want none while the list is unreadable", base.restarts)
				}
				for _, p := range base.polecats {
					if f := seatFinding(t, r, p); f.Outcome != OutcomeUnknown || !strings.Contains(f.Detail, "escalations unreadable") {
						t.Errorf("%s: outcome %q detail %q, want unknown escalations unreadable; report %v", p, f.Outcome, f.Detail, r.Lines())
					}
				}
				return
			}
			if got := strings.Join(base.restarts, ","); got != "opal,quartz,ruby" {
				t.Fatalf("restarts = %q, want every answered seat restarted; report %v", got, r.Lines())
			}
		})
	}
}

// gt-ryj7ud: one Scanner ticks every rig of a pass and the escalation list is
// one rig's, so a tick for a second rig reads that rig's list.
func TestReviveEscalationsReadPerRig(t *testing.T) {
	t.Parallel()
	base := newFake()
	liveQuietStoppedOnEscalation(base, "ruby", 10*time.Minute)
	base.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute)}
	wrap := &escalationReadFake{fakeEnv: base}
	s := scanner(base, nil)
	s.env = wrap

	s.Tick("gastown")
	s.Tick("otherrig")

	if got := strings.Join(wrap.reads, ","); got != "gastown,otherrig" {
		t.Fatalf("PolecatEscalations rigs = %q, want one read for each rig", got)
	}
}

// gt-4sm0bu: the escalation read lasts one pass. After a failed read the next
// Tick asks again, and so does a TickSeat on the same Scanner.
func TestReviveReadsEscalationsAgainEachTick(t *testing.T) {
	t.Parallel()
	base := newFake()
	liveQuietStoppedOnEscalation(base, "ruby", 10*time.Minute)
	liveQuietStoppedOnEscalation(base, "opal", 10*time.Minute)
	opal := answeredEscalation("hq-8", 6*time.Minute)
	opal.EscalatedBy, opal.RelatedBead = "gastown/polecats/opal", "gt-opal"
	base.raised = []Escalation{answeredEscalation("hq-7", 6*time.Minute), opal}
	base.polecats = []string{"ruby"}
	failure := errors.New("bd list escalations: connection refused")
	base.raisedErr = failure
	wrap := &escalationReadFake{fakeEnv: base}
	s := scanner(base, nil)
	s.env = wrap

	r := s.Tick("gastown")
	if f := seatFinding(t, r, "ruby"); f.Outcome != OutcomeUnknown {
		t.Fatalf("first tick outcome = %q, want %q while the list is unreadable", f.Outcome, OutcomeUnknown)
	}
	base.raisedErr = nil
	r = s.Tick("gastown")
	if got := strings.Join(base.restarts, ","); got != "ruby" {
		t.Fatalf("restarts after the second tick = %q, want ruby on the list read then; report %v", got, r.Lines())
	}
	base.raisedErr = failure
	r = s.TickSeat("gastown", "opal")
	if f := seatFinding(t, r, "opal"); f.Outcome != OutcomeUnknown || !strings.Contains(f.Detail, "escalations unreadable") {
		t.Fatalf("TickSeat outcome %q detail %q, want unknown escalations unreadable", f.Outcome, f.Detail)
	}
	if got := strings.Join(wrap.reads, ","); got != "gastown,gastown,gastown" {
		t.Fatalf("PolecatEscalations rigs = %q, want one read per pass", got)
	}
}

// gt-aku1c8: the dead ESCALATED branch reads the escalation list through the
// tick's one read (Scanner.polecatEscalations), so a tick holding dead stopped
// seats and a quiet live one asks once, not once per dead seat. Answered, every
// dead seat is held on its open escalation; failed, every dead seat is Unknown
// "escalations unreadable".
func TestReviveDeadSeatsShareEscalationRead(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("fail=", fail), func(t *testing.T) {
			t.Parallel()
			base := newFake()
			var raised []Escalation
			// The dead seats are unnamedStop's setup, one per seat: stopped on
			// ESCALATED, record older than the unnamed-escalation grace, with an
			// escalation naming each seat's bead so no unnamed filing is owed.
			for _, p := range []string{"opal", "quartz"} {
				stoppedOnEscalation(base, p)
				rec := base.agents[p]
				rec.UpdatedAt = now.Add(-unnamedEscalationGrace - time.Minute)
				base.agents[p] = rec
				raised = append(raised, Escalation{ID: "hq-" + p, EscalatedBy: "gastown/polecats/" + p,
					RelatedBead: "gt-" + p, Title: "gt-" + p + ": a decision", Open: true})
			}
			liveQuietStoppedOnEscalation(base, "ruby", 10*time.Minute)
			base.polecats = []string{"opal", "quartz", "ruby"}
			base.raised = raised
			if fail {
				base.raisedErr = errors.New("bd list escalations: connection refused")
			}
			wrap := &escalationReadFake{fakeEnv: base}
			s := scanner(base, nil)
			s.env = wrap

			r := s.Tick("gastown")

			if len(wrap.reads) != 1 {
				t.Fatalf("PolecatEscalations calls = %v, want one for two dead stopped seats and a quiet live one; report %v", wrap.reads, r.Lines())
			}
			if !fail {
				return
			}
			for _, p := range []string{"opal", "quartz"} {
				if f := seatFinding(t, r, p); f.Outcome != OutcomeUnknown || !strings.Contains(f.Detail, "escalations unreadable") {
					t.Errorf("%s: outcome %q detail %q, want unknown escalations unreadable; report %v", p, f.Outcome, f.Detail, r.Lines())
				}
			}
		})
	}
}
