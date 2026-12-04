package patrolscan

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/liveness"
)

// releasedFake is the fake Env with the optional ClearReleasedClaim. failAt makes
// the Nth Intent read fail with readErr; cleared records each seat asked about.
type releasedFake struct {
	*fakeEnv
	released bool
	clearErr error
	cleared  []string
	reads    int
	failAt   int
	readErr  error
}

func (f *releasedFake) ClearReleasedClaim(_, polecat string) (bool, error) {
	f.cleared = append(f.cleared, polecat)
	return f.released, f.clearErr
}

func (f *releasedFake) Intent(rig, polecat string) (intent.Record, error) {
	if f.reads++; f.reads == f.failAt {
		return intent.Record{}, f.readErr
	}
	return f.fakeEnv.Intent(rig, polecat)
}

// releasedSeat is live polecat ruby, quiet for quiet, holding rec and work.
func releasedSeat(quiet time.Duration, rec intent.Record, work *Work) *releasedFake {
	env := newFake()
	env.polecats = []string{"ruby"}
	env.verdicts["ruby"] = liveness.Result{Verdict: liveness.Alive, Reason: "quiet", QuietFor: quiet}
	env.intents["ruby"] = rec
	env.work["ruby"] = work
	return &releasedFake{fakeEnv: env, released: true}
}

// TestClearReleasedClaim: a live seat quiet for reviveQuiet, holding a slung bead
// with no turn state and no work, has its claim cleared; every other shape is left alone.
func TestClearReleasedClaim(t *testing.T) {
	t.Parallel()
	slung := intent.Record{SlungBead: "gt-ruby"}
	assigned := &Work{ID: "gt-ruby", Status: "in_progress", Assignee: "gastown/polecats/ruby", UpdatedAt: now.Add(-time.Hour)}
	tests := []struct {
		name            string
		quiet           time.Duration
		rec             intent.Record
		work            *Work
		released, plain bool    // plain: the Env has no ClearReleasedClaim
		wantClear       bool    // the host is asked to clear
		want            Outcome // "" = no finding
	}{
		{"quiet, slung, no work", 6 * time.Minute, slung, nil, true, false, true, OutcomeCleared},
		{"host reports nothing cleared", 6 * time.Minute, slung, nil, false, false, true, ""},
		{"assigned work", 6 * time.Minute, slung, assigned, true, false, false, ""},
		{"turn state set", 6 * time.Minute, intent.Record{SlungBead: "gt-ruby", TurnState: "done"}, nil, true, false, false, ""},
		{"no slung bead", 6 * time.Minute, intent.Record{}, nil, true, false, false, ""},
		{"quiet under reviveQuiet", 3 * time.Minute, slung, nil, true, false, false, ""},
		{"Env without the method", 6 * time.Minute, slung, nil, true, true, false, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := releasedSeat(tc.quiet, tc.rec, tc.work)
			host.released = tc.released
			var env Env = host
			if tc.plain {
				env = host.fakeEnv
			}
			r := New(env, memLedger{}, Options{Now: func() time.Time { return now }}).Tick("gastown")
			f := seatFinding(t, r, "ruby")
			if f.Outcome != tc.want || (tc.want == OutcomeCleared && !strings.Contains(f.Detail, "claim on gt-ruby released")) {
				t.Fatalf("outcome = %q, detail = %q; want %q; report %v", f.Outcome, f.Detail, tc.want, r.Lines())
			}
			if (len(host.cleared) > 0) != tc.wantClear {
				t.Errorf("cleared = %v, want a clear asked: %v", host.cleared, tc.wantClear)
			}
		})
	}
}

// TestClearReleasedClaimFailsLoud: an unreadable record or work bead is Unknown,
// and a failed clear is Failed; none of them is reported as cleared.
func TestClearReleasedClaimFailsLoud(t *testing.T) {
	t.Parallel()
	boom := errors.New("dolt: connection refused")
	tests := []struct {
		name   string
		set    func(*releasedFake)
		want   Outcome
		detail string
		asked  bool // the clear is asked for
	}{
		{"intent unreadable on the second read", func(f *releasedFake) { f.failAt, f.readErr = 2, boom }, OutcomeUnknown, "intent record unreadable", false},
		{"work unreadable", func(f *releasedFake) { f.workErr["ruby"] = boom }, OutcomeUnknown, "work unreadable", false},
		{"clear fails", func(f *releasedFake) { f.clearErr = boom }, OutcomeFailed, boom.Error(), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := releasedSeat(6*time.Minute, intent.Record{SlungBead: "gt-ruby"}, nil)
			tc.set(host)
			f := seatFinding(t, New(host, memLedger{}, Options{Now: func() time.Time { return now }}).Tick("gastown"), "ruby")
			if f.Outcome != tc.want || !strings.Contains(f.Detail, tc.detail) || (len(host.cleared) > 0) != tc.asked {
				t.Fatalf("outcome = %q, detail = %q, cleared = %v; want %q naming %q", f.Outcome, f.Detail, host.cleared, tc.want, tc.detail)
			}
		})
	}
}
