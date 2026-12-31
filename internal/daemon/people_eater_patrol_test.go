package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gofrs/flock"
	"github.com/jonboulle/clockwork"
	updatejob "github.com/steveyegge/gastown/deploy/k8s/update-job"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/peopleeater"
)

// TestPeopleEaterAlertKeyMap pins each real Evaluate line to its stable key,
// against the package's own output, so a reworded alert fails here.
func TestPeopleEaterAlertKeyMap(t *testing.T) {
	t.Parallel()
	soft := peopleeater.Evaluate(peopleeater.Status{
		Month:           "2026-12",
		CommittedMicros: 5_000_000,
		SoftMicros:      4_000_000,
		HardMicros:      8_000_000,
		SoftReached:     true,
	}, 0)
	if len(soft) != 1 {
		t.Fatalf("Evaluate raised %q for a soft-reached status, want one line", soft)
	}
	unreachable := peopleeater.Evaluate(peopleeater.Status{}, 3)
	if len(unreachable) != 1 {
		t.Fatalf("Evaluate raised %q after 3 failures, want one line", unreachable)
	}
	cases := []struct {
		name   string
		line   string
		want   string
		wantOK bool
	}{
		{"a soft threshold reached", soft[0], alertKeyPeopleEaterSoft, true},
		{"an unreachable endpoint", unreachable[0], alertKeyPeopleEaterUnreachable, true},
		{"an unknown line", "people-eater check: nothing to report", "", false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			key, ok := peopleEaterAlertKey(tt.line)
			if ok != tt.wantOK || key != tt.want {
				t.Errorf("peopleEaterAlertKey(%q) = %q, %v; want %q, %v", tt.line, key, ok, tt.want, tt.wantOK)
			}
		})
	}
}

// TestPeopleEaterIsPatrolActive: people_eater is opt-in, active only with an
// enabled block.
func TestPeopleEaterIsPatrolActive(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  *DaemonPatrolConfig
		want bool
	}{
		{"no block", &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}, false},
		{"disabled", &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: false},
		}}, false},
		{"enabled", &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true},
		}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{patrolConfig: tt.cfg}
			if got := d.isPatrolActive(peopleEaterPatrol); got != tt.want {
				t.Errorf("isPatrolActive(%q) = %v, want %v", peopleEaterPatrol, got, tt.want)
			}
		})
	}
}

// TestPeopleEaterTicker: the patrol ticks at the interval its block names, and
// a town with no block or one that disables it still gets a ticker, so a reload
// that switches the patrol on runs it from the next tick.
func TestPeopleEaterTicker(t *testing.T) {
	t.Parallel()
	var intervals []time.Duration
	ticks := make(chan time.Time)
	d := &Daemon{
		config: &Config{TownRoot: t.TempDir()},
		logger: log.New(io.Discard, "", 0),
		newPeopleEaterTicker: func(interval time.Duration) (<-chan time.Time, func()) {
			intervals = append(intervals, interval)
			return ticks, func() {}
		},
	}
	for _, patrols := range []*PatrolsConfig{
		{},
		{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: false}},
	} {
		d.patrolConfig = &DaemonPatrolConfig{Patrols: patrols}
		if channel, stop := d.startPeopleEaterTicker(); channel == nil || stop == nil {
			t.Error("a town that does not enable people_eater started no ticker, so a reload that enables it runs at no tick")
		}
	}
	if len(intervals) != 2 {
		t.Fatalf("a town that does not enable people_eater asked for tickers at %v, want one each", intervals)
	}

	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true, Interval: "45m"},
	}}
	if channel, stop := d.startPeopleEaterTicker(); channel == nil || stop == nil {
		t.Fatal("an enabled people_eater started no ticker")
	}
	if len(intervals) != 3 || intervals[2] != 45*time.Minute {
		t.Errorf("the ticker asks for an interval of %v, want the configured 45m as the third", intervals)
	}

	// An interval the config refuses starts nothing, and the refusal is logged.
	var said bytes.Buffer
	d.logger = log.New(&said, "", 0)
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true, Interval: "30s"},
	}}
	before := len(intervals)
	if channel, stop := d.startPeopleEaterTicker(); channel != nil || stop != nil {
		t.Error("an interval the config refuses started a ticker")
	}
	if len(intervals) != before {
		t.Errorf("an interval the config refuses asked for a ticker at %v, want none", intervals[before:])
	}
	if !strings.Contains(said.String(), "patrols.people_eater.interval") {
		t.Errorf("the refused interval logged %q, want a line naming patrols.people_eater.interval", said.String())
	}
}

// TestPeopleEaterRaise: a soft line files one escalation under its stable key; an unknown line is reported and files nothing; a refused filing stays out of the raised set until a later call succeeds.
func TestPeopleEaterRaise(t *testing.T) {
	t.Parallel()
	soft := peopleeater.Evaluate(peopleeater.Status{Month: "2026-12", CommittedMicros: 5_000_000, SoftMicros: 4_000_000, HardMicros: 8_000_000, SoftReached: true}, 0)[0]
	filedOK := func(c notifyfake.Call) bool { return c.Err == nil }
	cases := []struct {
		name       string
		line       string
		fail       error
		wantRaised bool
		wantCalls  int
		wantErr    string
	}{
		{"a soft line", soft, nil, true, 1, ""},
		{"a line no key names", "people-eater check: nothing to report", nil, false, 0, "no alert key names the people-eater alert"},
		{"a refused filing", soft, errors.New("the notifier refused it"), false, 1, "filing the " + alertKeyPeopleEaterSoft + " alert: the notifier refused it"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := notifyfake.New()
			if tt.fail != nil {
				rec.Fail(notifyfake.KindEscalate, tt.fail)
			}
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), notifier: rec}
			err := d.raisePeopleEaterAlerts(t.Context(), []string{tt.line})
			if (err == nil) != (tt.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("raisePeopleEaterAlerts error = %v, want one naming %q", err, tt.wantErr)
			}
			calls := rec.Escalations()
			if len(calls) != tt.wantCalls {
				t.Fatalf("raising attempted %d escalations, want %d: %+v", len(calls), tt.wantCalls, calls)
			}
			for _, c := range calls {
				if c.Escalation.Fingerprint != alertKeyPeopleEaterSoft || c.Escalation.Reason != tt.line {
					t.Errorf("escalation = %+v, want fingerprint %q and reason %q", c.Escalation, alertKeyPeopleEaterSoft, tt.line)
				}
			}
			if filed := slices.ContainsFunc(calls, filedOK); filed != tt.wantRaised {
				t.Errorf("escalation filed = %v, want %v under %q", filed, tt.wantRaised, alertKeyPeopleEaterSoft)
			}
			if tt.fail == nil {
				return
			}
			rec.Fail(notifyfake.KindEscalate, nil)
			err = d.raisePeopleEaterAlerts(t.Context(), []string{tt.line})
			if err != nil || !slices.ContainsFunc(rec.Escalations(), filedOK) {
				t.Fatalf("re-raising after the refusal = %v; want %q filed", err, alertKeyPeopleEaterSoft)
			}
		})
	}
}

// TestPeopleEaterClear: a good reading that raised only the soft key clears the
// unreachable key and leaves the soft key open; both keys raised clears nothing;
// a refused clear is returned.
func TestPeopleEaterClear(t *testing.T) {
	t.Parallel()
	soft := map[string]bool{alertKeyPeopleEaterSoft: true}
	both := map[string]bool{alertKeyPeopleEaterSoft: true, alertKeyPeopleEaterUnreachable: true}
	cases := []struct {
		name      string
		raised    map[string]bool
		fail      error
		wantClear []string
		wantErr   string
	}{
		{"only the soft key raised", soft, nil, []string{alertKeyPeopleEaterUnreachable}, ""},
		{"both keys raised", both, nil, nil, ""},
		{"a refused clear", soft, errors.New("the notifier refused it"), []string{alertKeyPeopleEaterUnreachable}, "the notifier refused it"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := notifyfake.New()
			if tt.fail != nil {
				rec.Fail(notifyfake.KindClear, tt.fail)
			}
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), notifier: rec}
			err := d.clearPeopleEaterAlerts(t.Context(), tt.raised)
			if (err == nil) != (tt.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("clearPeopleEaterAlerts error = %v, want one naming %q", err, tt.wantErr)
			}
			calls := rec.Clears()
			wantCalls := 0
			if tt.wantClear != nil {
				wantCalls = 1
			}
			if len(calls) != wantCalls {
				t.Fatalf("clearing attempted %d clears, want %d: %+v", len(calls), wantCalls, calls)
			}
			for _, c := range calls {
				if !slices.Equal(c.Fingerprints, tt.wantClear) {
					t.Errorf("cleared %v, want %v", c.Fingerprints, tt.wantClear)
				}
			}
		})
	}
}

// TestPeopleEaterTick: an absent token file is the unconfigured town, said once per
// absence and re-armed by a token read; a canceled context stops the tick; a configured town fetches once and returns nil on a good reading; a read error is returned.
func TestPeopleEaterTick(t *testing.T) {
	t.Parallel()
	tokenFile := filepath.Join(t.TempDir(), "people-eater.token")
	goodLog := "clearAlerts(" + alertKeyPeopleEaterSoft + "," + alertKeyPeopleEaterUnreachable + "): the people-eater reading did not raise this alert\n"
	cases := []struct {
		name        string
		cancel      bool
		read        func() (string, bool, error)
		wantErr     string
		wantFetches int
		wantLog     string
	}{
		{"a canceled context returns context.Canceled before reading or logging", true, func() (string, bool, error) { return "tok-test-0000", true, nil }, "context canceled", 0, ""},
		{"a configured town fetches once and returns nil on a good reading", false, func() (string, bool, error) { return "tok-test-0000", true, nil }, "", 1, goodLog},
		{"an unreadable token file is an error", false, func() (string, bool, error) { return "", false, errors.New("the token file is unreadable") }, "the token file is unreadable", 0, ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			reads, fetches := 0, 0
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&out, "", 0), notifier: notifyfake.New()}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.cancel {
				cancel()
			}
			s := peopleEaterTickSeams{readToken: func(string) (string, bool, error) { reads++; return tt.read() }, fetch: func(context.Context, string) (peopleeater.Status, error) { fetches++; return peopleeater.Status{}, nil }, evaluate: peopleeater.Evaluate}
			if err := d.runPeopleEaterTick(ctx, &peopleEaterState{}, s, tokenFile); (err == nil) != (tt.wantErr == "") || (err != nil && (!strings.Contains(err.Error(), tt.wantErr) || (tt.cancel && !errors.Is(err, context.Canceled)))) || (reads == 0) != tt.cancel || fetches != tt.wantFetches || out.String() != tt.wantLog {
				t.Errorf("tick = %v, reads %d, fetches %d, log %q; want error %q, reads 0 when canceled (%v), fetches %d, log %q", err, reads, fetches, out.String(), tt.wantErr, tt.cancel, tt.wantFetches, tt.wantLog)
			}
		})
	}
	t.Run("an absent token file is unconfigured once per absence", func(t *testing.T) {
		t.Parallel()
		var logged bytes.Buffer
		rec := notifyfake.New()
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&logged, "", 0), notifier: rec}
		st, s := &peopleEaterState{}, peopleEaterTickSeams{readToken: peopleEaterReadToken, fetch: func(context.Context, string) (peopleeater.Status, error) { return peopleeater.Status{}, nil }, evaluate: peopleeater.Evaluate}
		tick := func() {
			if err := d.runPeopleEaterTick(t.Context(), st, s, tokenFile); err != nil {
				t.Fatalf("tick over %s returned %v, want nil", tokenFile, err)
			}
		}
		tick()
		tick()
		tick()
		if got := strings.Count(logged.String(), "people_eater: unconfigured:"); got != 1 {
			t.Fatalf("three ticks over no token file logged %d unconfigured lines, want one (log: %q)", got, logged.String())
		}
		if n := len(rec.Escalations()) + len(rec.Clears()); n != 0 {
			t.Errorf("an unconfigured town filed or cleared %d alerts, want none", n)
		}
		if err := os.WriteFile(tokenFile, []byte("tok-test-0000\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		tick()
		if err := os.Remove(tokenFile); err != nil {
			t.Fatal(err)
		}
		tick()
		if got := strings.Count(logged.String(), "people_eater: unconfigured:"); got != 2 {
			t.Errorf("the token came and went over %d unconfigured lines, want one per absence (2): %q", got, logged.String())
		}
	})
}

// TestPeopleEaterFailure: a failed fetch counts one failure and returns its error; the third raises the unreachable alert and the first two raise nothing; a refused raise is returned with the fetch error; no logged line, escalation or error carries the token.
func TestPeopleEaterFailure(t *testing.T) {
	t.Parallel()
	const token = "tok-test-0000"
	fetchErr := errors.New("peopleeater: status endpoint answered HTTP 503")
	unreachable := peopleeater.Evaluate(peopleeater.Status{}, 3)[0]
	cases := []struct {
		name    string
		fail    error
		wantErr string
	}{
		{"three failed fetches raise the unreachable alert on the third only", nil, ""},
		{"a refused raise is returned with the fetch error", errors.New("the notifier refused it"), "the notifier refused it"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			rec := notifyfake.New()
			if tt.fail != nil {
				rec.Fail(notifyfake.KindEscalate, tt.fail)
			}
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&logged, "", 0), notifier: rec}
			s := peopleEaterTickSeams{
				readToken: func(string) (string, bool, error) { return token, true, nil },
				fetch:     func(context.Context, string) (peopleeater.Status, error) { return peopleeater.Status{}, fetchErr },
				evaluate:  peopleeater.Evaluate,
			}
			st := &peopleEaterState{}
			for tick := 1; tick <= 3; tick++ {
				err := d.runPeopleEaterTick(t.Context(), st, s, "people-eater.token")
				if !errors.Is(err, fetchErr) || strings.Contains(err.Error(), token) {
					t.Fatalf("tick %d: the error is not the fetch error, or carries the token", tick)
				}
				if tick == 3 && tt.wantErr != "" {
					if !strings.Contains(err.Error(), tt.wantErr) {
						t.Fatalf("tick 3 returned %q, want the refused raise %q joined in", err, tt.wantErr)
					}
				} else if err.Error() != fetchErr.Error() {
					t.Fatalf("tick %d returned %q, want only the fetch error", tick, err)
				}
				// the notifier is asked once, on the third tick
				if n, want := len(rec.Escalations()), tick/3; n != want {
					t.Fatalf("after tick %d the notifier was asked to raise %d alerts, want %d", tick, n, want)
				}
			}
			for _, c := range rec.Escalations() {
				if c.Escalation.Fingerprint != alertKeyPeopleEaterUnreachable || c.Escalation.Reason != unreachable {
					t.Errorf("escalation = %+v, want fingerprint %q and reason %q", c.Escalation, alertKeyPeopleEaterUnreachable, unreachable)
				}
			}
			if strings.Contains(logged.String(), token) {
				t.Error("the log carries the token")
			}
		})
	}
}

// TestPeopleEaterTickReading: a good reading resets the failure count, raises the
// alerts it owes and clears the keys it did not ask for; a failed filing keeps its
// key wanted, so only the other key clears; raise and clear errors are joined.
func TestPeopleEaterTickReading(t *testing.T) {
	t.Parallel()
	soft := peopleeater.Status{Month: "2026-12", CommittedMicros: 5_000_000, SoftMicros: 4_000_000, HardMicros: 8_000_000, SoftReached: true}
	below := peopleeater.Status{Month: "2026-12", CommittedMicros: 1_000_000, SoftMicros: 4_000_000, HardMicros: 8_000_000}
	refuseRaise := errors.New("the notifier refused the raise")
	refuseClear := errors.New("the notifier refused the clear")
	cases := []struct {
		name                 string
		status               peopleeater.Status
		failRaise, failClear error
		wantErr              []string
		wantClear            []string
	}{
		{"a soft-reached reading raises soft and clears unreachable", soft, nil, nil, nil, []string{alertKeyPeopleEaterUnreachable}},
		{"a reading below the soft threshold raises nothing and clears both keys", below, nil, nil, nil, []string{alertKeyPeopleEaterSoft, alertKeyPeopleEaterUnreachable}},
		{"a failed raise and a failed clear both come back in the error", soft, refuseRaise, refuseClear, []string{refuseRaise.Error(), refuseClear.Error()}, []string{alertKeyPeopleEaterUnreachable}},
		{"a failed soft filing leaves soft wanted and clears unreachable", soft, refuseRaise, nil, []string{refuseRaise.Error()}, []string{alertKeyPeopleEaterUnreachable}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := notifyfake.New()
			rec.Fail(notifyfake.KindEscalate, tt.failRaise)
			rec.Fail(notifyfake.KindClear, tt.failClear)
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), notifier: rec}
			s := peopleEaterTickSeams{
				readToken: func(string) (string, bool, error) { return "tok-test-0000", true, nil },
				fetch:     func(context.Context, string) (peopleeater.Status, error) { return tt.status, nil },
				evaluate:  peopleeater.Evaluate,
			}
			st := &peopleEaterState{failures: 3}
			err := d.runPeopleEaterTick(t.Context(), st, s, "people-eater.token")
			if (err == nil) != (len(tt.wantErr) == 0) {
				t.Fatalf("tick = %v, want error naming %v", err, tt.wantErr)
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("tick = %q, want it to name %q", err, want)
				}
			}
			if st.failures != 0 {
				t.Errorf("a good reading left failures at %d, want 0", st.failures)
			}
			var raised []string
			for _, c := range rec.Escalations() {
				raised = append(raised, c.Escalation.Fingerprint)
			}
			wantRaised := []string(nil)
			if tt.status.SoftReached {
				wantRaised = []string{alertKeyPeopleEaterSoft}
			}
			if !slices.Equal(raised, wantRaised) {
				t.Errorf("raised %v, want %v", raised, wantRaised)
			}
			var cleared []string
			for _, c := range rec.Clears() {
				cleared = append(cleared, c.Fingerprints...)
			}
			if !slices.Equal(cleared, tt.wantClear) {
				t.Errorf("cleared %v, want %v", cleared, tt.wantClear)
			}
		})
	}
}

// TestPeopleEaterTickFilesIdeas: a good reading files the week once and a repeat tick for it only asks; a filing error comes back with its cause and raises no alert; a failed fetch never asks for the week; unset idea seams are never called.
func TestPeopleEaterTickFilesIdeas(t *testing.T) {
	t.Parallel()
	fetchErr := errors.New("peopleeater: status endpoint answered HTTP 503")
	cases := []struct {
		name                 string
		ticks                int
		fetchErr, fileErr    error
		noSeams              bool
		wantErr              error
		wantWeekly, wantFile int
	}{
		{"a good reading files the week once and a repeat tick for it only asks", 2, nil, nil, false, nil, 2, 1},
		{"a filing error comes back with its cause and raises no alert", 1, nil, errFileDown, false, errFileDown, 1, 1},
		{"a failed status fetch returns before asking for the week", 1, fetchErr, nil, false, fetchErr, 0, 0},
		{"unset idea seams are never called and the tick returns nil", 1, nil, nil, true, nil, 0, 0},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := notifyfake.New()
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), notifier: rec}
			status, week := peopleeater.Status{Month: "2026-12"}, tryReport("W51")
			weekly, files := 0, 0
			s := peopleEaterTickSeams{
				readToken: func(string) (string, bool, error) { return "tok-test-0000", true, nil },
				fetch:     func(context.Context, string) (peopleeater.Status, error) { return status, tt.fetchErr },
				evaluate:  peopleeater.Evaluate,
			}
			if !tt.noSeams {
				s.ideas = ideaSeams{
					weekly: func(context.Context, string) (peopleeater.Weekly, error) { weekly++; return week, nil },
					file: func(context.Context, string, []peopleeater.WeeklyIdeaText) ([]string, error) {
						files++
						return nil, tt.fileErr
					},
				}
			}
			st := &peopleEaterState{}
			for tick := 1; tick <= tt.ticks; tick++ {
				if err := d.runPeopleEaterTick(t.Context(), st, s, "people-eater.token"); !errors.Is(err, tt.wantErr) {
					t.Errorf("tick %d = %v, want an error that is %v", tick, err, tt.wantErr)
				}
			}
			if weekly != tt.wantWeekly || files != tt.wantFile || len(rec.Escalations()) != 0 {
				t.Errorf("weekly called %d times, file %d, alerts raised %d; want %d, %d and none", weekly, files, len(rec.Escalations()), tt.wantWeekly, tt.wantFile)
			}
		})
	}
}

// TestPeopleEaterTickProposals: a good reading runs the proposals step with the token when all three seams are set; unset or partly set seams run nothing; a failed status fetch runs nothing; a non-auth proposals error is joined into the tick's error and raises no alert.
func TestPeopleEaterTickProposals(t *testing.T) {
	t.Parallel()
	const token = "tok-test-0000"
	statusErr := errors.New("peopleeater: status endpoint answered HTTP 503")
	proposalErr := errors.New("peopleeater: proposals endpoint answered HTTP 503")
	soft := peopleeater.Status{Month: "2026-12", CommittedMicros: 5_000_000, SoftMicros: 4_000_000, HardMicros: 8_000_000, SoftReached: true}
	cases := []struct {
		name        string
		statusErr   error
		seams       string // "all" sets the three proposal seams, "fetch" sets only the first, "unset" sets none
		fetchErr    error
		wantErr     error
		wantFetches int
		wantRaised  []string
	}{
		{"a good reading with the seams set runs the proposals with the token", nil, "all", nil, nil, 1, []string{alertKeyPeopleEaterSoft}},
		{"a good reading with the seams unset runs no proposal step", nil, "unset", nil, nil, 0, []string{alertKeyPeopleEaterSoft}},
		{"a good reading with one seam unset runs no proposal step", nil, "fetch", nil, nil, 0, []string{alertKeyPeopleEaterSoft}},
		{"a good reading with file unset runs no proposal step", nil, "no-file", nil, nil, 0, []string{alertKeyPeopleEaterSoft}},
		{"a good reading with settle unset runs no proposal step", nil, "no-settle", nil, nil, 0, []string{alertKeyPeopleEaterSoft}},
		{"a failed status fetch runs no proposal step", statusErr, "all", nil, statusErr, 0, nil},
		{"a non-auth proposals error is joined into the tick's error and raises no alert", nil, "all", proposalErr, proposalErr, 1, []string{alertKeyPeopleEaterSoft}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := notifyfake.New()
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), notifier: rec}
			fetches, gotToken := 0, ""
			ps := proposalSeams{
				fetch: func(_ context.Context, tok string) ([]peopleeater.Proposal, error) {
					fetches++
					gotToken = tok
					return nil, tt.fetchErr
				},
				file:   func(context.Context, []peopleeater.Proposal) error { return nil },
				settle: func(context.Context, map[string]bool) error { return nil },
			}
			s := peopleEaterTickSeams{
				readToken: func(string) (string, bool, error) { return token, true, nil },
				fetch:     func(context.Context, string) (peopleeater.Status, error) { return soft, tt.statusErr },
				evaluate:  peopleeater.Evaluate,
			}
			switch tt.seams {
			case "all":
				s.proposals = ps
			case "fetch":
				s.proposals = proposalSeams{fetch: ps.fetch}
			case "no-file":
				s.proposals = proposalSeams{fetch: ps.fetch, settle: ps.settle}
			case "no-settle":
				s.proposals = proposalSeams{fetch: ps.fetch, file: ps.file}
			}
			err := d.runPeopleEaterTick(t.Context(), &peopleEaterState{}, s, "people-eater.token")
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("tick = %v, want an error that is %v", err, tt.wantErr)
			}
			if fetches != tt.wantFetches || (fetches > 0 && gotToken != token) {
				t.Errorf("proposal fetch ran %d times with token %q, want %d with the token", fetches, gotToken, tt.wantFetches)
			}
			var raised []string
			for _, c := range rec.Escalations() {
				raised = append(raised, c.Escalation.Fingerprint)
			}
			if !slices.Equal(raised, tt.wantRaised) {
				t.Errorf("raised %v, want %v", raised, tt.wantRaised)
			}
		})
	}
}

// TestPeopleEaterTickProposalsAuth: a proposals step refused with ErrUnauthorized raises the proposals-auth alert once with its message and returns the step's error; a failed raise is joined in; a non-auth error, unset seams and a failed status fetch raise nothing.
func TestPeopleEaterTickProposalsAuth(t *testing.T) {
	t.Parallel()
	const token = "tok-test-0000"
	authErr := fmt.Errorf("%w: proposals endpoint answered HTTP 401", peopleeater.ErrUnauthorized)
	otherErr := errors.New("peopleeater: proposals endpoint answered HTTP 503")
	statusErr := errors.New("peopleeater: status endpoint answered HTTP 503")
	refuseRaise := errors.New("the notifier refused the raise")
	below := peopleeater.Status{Month: "2026-12", CommittedMicros: 1_000_000, SoftMicros: 4_000_000, HardMicros: 8_000_000}
	cases := []struct {
		name        string
		statusErr   error
		seams       bool // all three proposal seams set
		proposalErr error
		failRaise   error
		wantErr     error  // the step's error, which the tick must still return
		wantRaiseIn string // a failed raise's text, which the tick must join in
		wantRaises  int
	}{
		{"an auth refusal raises the alert once and returns the step's error", nil, true, authErr, nil, authErr, "", 1},
		{"a failed raise is joined into the returned error", nil, true, authErr, refuseRaise, authErr, refuseRaise.Error(), 1},
		{"a non-auth proposals error raises nothing", nil, true, otherErr, nil, otherErr, "", 0},
		{"unset proposal seams run no step and raise nothing", nil, false, authErr, nil, nil, "", 0},
		{"a failed status fetch runs no step and raises nothing", statusErr, true, authErr, nil, statusErr, "", 0},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := notifyfake.New()
			if tt.failRaise != nil {
				rec.Fail(notifyfake.KindEscalate, tt.failRaise)
			}
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), notifier: rec}
			s := peopleEaterTickSeams{
				readToken: func(string) (string, bool, error) { return token, true, nil },
				fetch:     func(context.Context, string) (peopleeater.Status, error) { return below, tt.statusErr },
				evaluate:  peopleeater.Evaluate,
			}
			if tt.seams {
				s.proposals = proposalSeams{
					fetch:  func(context.Context, string) ([]peopleeater.Proposal, error) { return nil, tt.proposalErr },
					file:   func(context.Context, []peopleeater.Proposal) error { return nil },
					settle: func(context.Context, map[string]bool) error { return nil },
				}
			}
			err := d.runPeopleEaterTick(t.Context(), &peopleEaterState{}, s, "people-eater.token")
			if tt.wantErr == nil && err != nil || tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("tick = %v, want an error that is %v", err, tt.wantErr)
			}
			if tt.wantRaiseIn != "" && (err == nil || !strings.Contains(err.Error(), tt.wantRaiseIn)) {
				t.Errorf("tick = %v, want it to join the failed raise %q", err, tt.wantRaiseIn)
			}
			calls := rec.Escalations()
			if len(calls) != tt.wantRaises {
				t.Fatalf("raising attempted %d escalations, want %d: %+v", len(calls), tt.wantRaises, calls)
			}
			for _, c := range calls {
				if c.Escalation.Fingerprint != alertKeyPeopleEaterProposalsAuth || c.Escalation.Reason != peopleEaterProposalsAuthLine {
					t.Errorf("escalation = %+v, want fingerprint %q and reason %q", c.Escalation, alertKeyPeopleEaterProposalsAuth, peopleEaterProposalsAuthLine)
				}
			}
		})
	}
}

// keyClearFailer refuses each clear that names key when err is set, and passes every
// other send to the embedded recorder. attempts counts the clears that named key.
type keyClearFailer struct {
	*notifyfake.Recorder
	key      string
	err      error
	attempts int
}

// ClearEscalations counts and refuses a clear that names key, and passes the rest through.
func (f *keyClearFailer) ClearEscalations(ctx context.Context, reason string, fingerprints ...string) error {
	if !slices.Contains(fingerprints, f.key) {
		return f.Recorder.ClearEscalations(ctx, reason, fingerprints...)
	}
	f.attempts++
	if f.err != nil {
		return f.err
	}
	return f.Recorder.ClearEscalations(ctx, reason, fingerprints...)
}

// TestPeopleEaterTickProposalsClear: a proposals step that returns nil clears the
// proposals-auth alert once with its reason, and a later auth refusal does not clear
// it again; a proposals error of any kind, unset seams and a failed status fetch clear
// nothing; a failed clear is joined into the tick's error.
func TestPeopleEaterTickProposalsClear(t *testing.T) {
	t.Parallel()
	const token, reason = "tok-test-0000", "the proposals step ran without an auth refusal"
	authErr := fmt.Errorf("%w: proposals endpoint answered HTTP 401", peopleeater.ErrUnauthorized)
	otherErr := errors.New("peopleeater: proposals endpoint answered HTTP 503")
	statusErr := errors.New("peopleeater: status endpoint answered HTTP 503")
	refuseClear := errors.New("the notifier refused the clear")
	below := peopleeater.Status{Month: "2026-12", CommittedMicros: 1_000_000, SoftMicros: 4_000_000, HardMicros: 8_000_000}
	cases := []struct {
		name        string
		statusErr   error
		seams       bool // all three proposal seams set
		proposalErr error
		failClear   error
		wantClears  int    // clears of the auth key attempted
		wantErr     error  // the tick must return an error that is this
		wantErrIn   string // the tick's error must name this
	}{
		{"a nil proposals step clears the auth alert once", nil, true, nil, nil, 1, nil, ""},
		{"an auth refusal clears nothing", nil, true, authErr, nil, 0, authErr, ""},
		{"a non-auth proposals error clears nothing", nil, true, otherErr, nil, 0, otherErr, ""},
		{"unset proposal seams clear nothing", nil, false, nil, nil, 0, nil, ""},
		{"a failed status fetch clears nothing", statusErr, true, nil, nil, 0, statusErr, ""},
		{"a failed clear is joined into the tick's error", nil, true, nil, refuseClear, 1, nil, refuseClear.Error()},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := notifyfake.New()
			notifier := &keyClearFailer{Recorder: rec, key: alertKeyPeopleEaterProposalsAuth, err: tt.failClear}
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), notifier: notifier}
			s := peopleEaterTickSeams{
				readToken: func(string) (string, bool, error) { return token, true, nil },
				fetch:     func(context.Context, string) (peopleeater.Status, error) { return below, tt.statusErr },
				evaluate:  peopleeater.Evaluate,
			}
			if tt.seams {
				s.proposals = proposalSeams{
					fetch:  func(context.Context, string) ([]peopleeater.Proposal, error) { return nil, tt.proposalErr },
					file:   func(context.Context, []peopleeater.Proposal) error { return nil },
					settle: func(context.Context, map[string]bool) error { return nil },
				}
			}
			err := d.runPeopleEaterTick(t.Context(), &peopleEaterState{}, s, "people-eater.token")
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) || tt.wantErr == nil && tt.wantErrIn == "" && err != nil {
				t.Errorf("tick = %v, want an error that is %v", err, tt.wantErr)
			}
			if tt.wantErrIn != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErrIn)) {
				t.Errorf("tick = %v, want it to join the failed clear %q", err, tt.wantErrIn)
			}
			if notifier.attempts != tt.wantClears {
				t.Fatalf("the auth key was cleared %d times, want %d", notifier.attempts, tt.wantClears)
			}
			for _, c := range rec.Clears() {
				if slices.Contains(c.Fingerprints, alertKeyPeopleEaterProposalsAuth) && (!slices.Equal(c.Fingerprints, []string{alertKeyPeopleEaterProposalsAuth}) || c.Reason != reason) {
					t.Errorf("cleared %v for %q, want the auth key alone for %q", c.Fingerprints, c.Reason, reason)
				}
			}
		})
	}
	t.Run("a later auth refusal does not clear the alert again", func(t *testing.T) {
		t.Parallel()
		rec := notifyfake.New()
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), notifier: rec}
		var proposalErr error
		s := peopleEaterTickSeams{
			readToken: func(string) (string, bool, error) { return token, true, nil },
			fetch:     func(context.Context, string) (peopleeater.Status, error) { return below, nil },
			evaluate:  peopleeater.Evaluate,
			proposals: proposalSeams{
				fetch:  func(context.Context, string) ([]peopleeater.Proposal, error) { return nil, proposalErr },
				file:   func(context.Context, []peopleeater.Proposal) error { return nil },
				settle: func(context.Context, map[string]bool) error { return nil },
			},
		}
		st := &peopleEaterState{}
		if err := d.runPeopleEaterTick(t.Context(), st, s, "people-eater.token"); err != nil {
			t.Fatalf("tick 1 = %v, want nil", err)
		}
		proposalErr = authErr
		if err := d.runPeopleEaterTick(t.Context(), st, s, "people-eater.token"); !errors.Is(err, authErr) {
			t.Fatalf("tick 2 = %v, want the auth refusal", err)
		}
		cleared := 0
		for _, c := range rec.Clears() {
			if slices.Contains(c.Fingerprints, alertKeyPeopleEaterProposalsAuth) {
				cleared++
			}
		}
		if cleared != 1 {
			t.Errorf("the auth key was cleared %d times across a nil step and a refusal, want 1", cleared)
		}
	})
}

// TestWithIdeaFiling binds the ideas seams to the token-bearing weekly fetch and to the idea filer.
func TestWithIdeaFiling(t *testing.T) {
	t.Parallel()
	const token, baseURL = "tok-test-0000", "http://people-eater.test"
	for _, tt := range []struct {
		name    string
		status  int
		body    string
		wantErr bool
	}{
		{"a 200 decodes the weekly report", http.StatusOK, `{"month":"2026-12","committed_micros":1,"cap_micros":10,"scores":{"week":"W51"}}`, false},
		{"a 500 is an error without the token", http.StatusInternalServerError, "upstream down", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sent := false
			client := &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
				status, body := http.StatusUnauthorized, "unexpected request"
				if r.Method == http.MethodGet && r.URL.Path == "/v1/weekly" && r.Header.Get("Authorization") == "Bearer "+token {
					sent = true
					status, body = tt.status, tt.body
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			got, err := withIdeaFiling(peopleEaterTickSeams{}, client, baseURL, nil).ideas.weekly(t.Context(), token)
			if !sent || (err != nil) != tt.wantErr || (!tt.wantErr && got.Scores.Week != "W51") || (err != nil && strings.Contains(err.Error(), token)) {
				t.Fatalf("weekly = week %q, %v, token sent %v; want the token sent, week W51 with no error, or an error when %v, and no token in it", got.Scores.Week, err, sent, tt.wantErr)
			}
		})
	}
	for _, tt := range []struct {
		name    string
		fileErr error
	}{{"a filed idea returns its bead id", nil}, {"a filer error comes back", errFileDown}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			idea := peopleeater.WeeklyIdeaText{Title: "idea", Link: "https://example.test/1"}
			title, _ := peopleeater.IdeaBeadText("W51", idea)
			f := &fakeIdeaFiler{failTitle: title, fileErr: tt.fileErr}
			ids, err := withIdeaFiling(peopleEaterTickSeams{}, nil, baseURL, f).ideas.file(t.Context(), "W51", []peopleeater.WeeklyIdeaText{idea})
			if !errors.Is(err, tt.fileErr) || tt.fileErr == nil && !slices.Equal(ids, []string{"hq-new-1"}) {
				t.Fatalf("file = %v, %v; want ids [hq-new-1] with no error, or the filer's error %v", ids, err, tt.fileErr)
			}
		})
	}
}

// fakeProposalStore is the one beads surface withProposalFiling binds: the filer's
// calls and the settle's calls on the same store.
type fakeProposalStore struct {
	*fakeProposalFiler
	*fakeProposalBeads
}

// TestWithProposalFiling binds the proposals fetch to FetchProposals with the token, the file to fileProposals through the filer, and the settle to settleGoneProposals through the store.
func TestWithProposalFiling(t *testing.T) {
	t.Parallel()
	const token, baseURL = "tok-test-0000", "http://people-eater.test"
	pe1 := peopleeater.Proposal{ID: "pe-1", Kind: "email", Text: "Hello."}
	pe2 := peopleeater.Proposal{ID: "pe-2", Kind: "refund", Text: "Refund."}
	for _, tt := range []struct {
		name    string
		status  int
		body    string
		wantIDs []string
		wantErr string // the exact error text; empty when the fetch succeeds
	}{
		{"a 200 returns the held proposals", http.StatusOK, `{"proposals":[{"id":"pe-1","kind":"email","text":"Hello."},{"id":"pe-2","kind":"refund","text":"Refund."}]}`, []string{"pe-1", "pe-2"}, ""},
		{"a 500 returns FetchProposals' error unchanged, with the token sent", http.StatusInternalServerError, "upstream down", nil, "peopleeater: proposals endpoint answered HTTP 500"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sent := false
			client := &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
				status, body := http.StatusUnauthorized, "unexpected request"
				if r.Method == http.MethodGet && r.URL.Path == "/v1/proposals" && r.Header.Get("Authorization") == "Bearer "+token {
					sent = true
					status, body = tt.status, tt.body
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			got, err := withProposalFiling(peopleEaterTickSeams{}, client, baseURL, nil).proposals.fetch(t.Context(), token)
			var ids []string
			for _, p := range got {
				ids = append(ids, p.ID)
			}
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if !sent || gotErr != tt.wantErr || !slices.Equal(ids, tt.wantIDs) {
				t.Fatalf("fetch = ids %q, error %q, token sent %v; want ids %q, error %q, and the token sent", ids, gotErr, sent, tt.wantIDs, tt.wantErr)
			}
		})
	}
	// text is the call fileProposals makes for p: the text ProposalBeadText returns.
	text := func(p peopleeater.Proposal) [2]string {
		title, description := peopleeater.ProposalBeadText(p)
		return [2]string{title, description}
	}
	boom := errors.New("bd create failed")
	for _, tt := range []struct {
		name      string
		filer     *fakeProposalStore
		wantCalls [][2]string
		wantErr   string // the exact error text; empty when the file succeeds
	}{
		{"files only the proposals not yet filed", &fakeProposalStore{fakeProposalFiler: &fakeProposalFiler{filed: map[string]bool{"pe-1": true}}}, [][2]string{text(pe2)}, ""},
		{"a failed file returns fileProposals' error for the proposal that failed", &fakeProposalStore{fakeProposalFiler: &fakeProposalFiler{failTitle: text(pe2)[0], fileErr: boom}}, [][2]string{text(pe1), text(pe2)}, "proposal_filer: file pe-2: bd create failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := withProposalFiling(peopleEaterTickSeams{}, nil, baseURL, tt.filer).proposals.file(t.Context(), []peopleeater.Proposal{pe1, pe2})
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if !slices.Equal(tt.filer.created, tt.wantCalls) || gotErr != tt.wantErr {
				t.Fatalf("file created %q, error %q; want %q and error %q", tt.filer.created, gotErr, tt.wantCalls, tt.wantErr)
			}
		})
	}
	t.Run("a nil client falls back to http.DefaultClient", func(t *testing.T) {
		t.Parallel()
		// An unsupported scheme fails inside the client, before any dial, so the row
		// stays in-process; a nil client would fail with "nil http client" instead.
		_, err := withProposalFiling(peopleEaterTickSeams{}, nil, "bogus://people-eater.test", &fakeProposalStore{fakeProposalFiler: &fakeProposalFiler{}}).proposals.fetch(t.Context(), token)
		if err == nil || !strings.Contains(err.Error(), "unsupported protocol scheme") {
			t.Fatalf("fetch error = %v; want the default client's unsupported protocol scheme error", err)
		}
	})
	t.Run("settle closes the bead of a proposal no longer held and leaves a held one alone", func(t *testing.T) {
		t.Parallel()
		const gone = "no longer held: decided or expired, nothing posted"
		var paths []string
		client := &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
			paths = append(paths, r.URL.Path)
			return &http.Response{StatusCode: http.StatusInternalServerError, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("unexpected request")), Request: r}, nil
		})}
		store := &fakeProposalStore{fakeProposalFiler: &fakeProposalFiler{}, fakeProposalBeads: &fakeProposalBeads{beads: []proposalBead{{ID: "hq-b1", ProposalID: "pe-1"}, {ID: "hq-b2", ProposalID: "pe-2"}}}}
		err := withProposalFiling(peopleEaterTickSeams{}, client, baseURL, store).proposals.settle(t.Context(), map[string]bool{"pe-2": true})
		wantSettled := [][2]string{{"hq-b1", gone}}
		decision := slices.ContainsFunc(paths, func(p string) bool { return strings.HasSuffix(p, "/decision") })
		if err != nil || !slices.Equal(store.settled, wantSettled) || decision {
			t.Fatalf("settle = %v; settled %q, decision request %v, requests %q; want nil, settled %q, and no decision request", err, store.settled, decision, paths, wantSettled)
		}
	})
	t.Run("a failed list is returned unchanged from settle", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("bd list failed")
		store := &fakeProposalStore{fakeProposalFiler: &fakeProposalFiler{}, fakeProposalBeads: &fakeProposalBeads{listErr: boom}}
		err := withProposalFiling(peopleEaterTickSeams{}, nil, baseURL, store).proposals.settle(t.Context(), nil)
		const want = "proposal_decider: list proposal beads: bd list failed"
		gotErr := ""
		if err != nil {
			gotErr = err.Error()
		}
		if gotErr != want || len(store.settled) != 0 {
			t.Fatalf("settle error = %q, settled %q; want error %q and nothing settled", gotErr, store.settled, want)
		}
	})
}

// TestTriggerPeopleEaterIdeaGate: a tick reads the weekly report only when file_ideas is set.
func TestTriggerPeopleEaterIdeaGate(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		fileIdeas  bool
		wantWeekly int
	}{{"file_ideas set reads the weekly report", true, 1}, {"file_ideas unset reads no weekly report", false, 0}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			token := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			weekly := 0
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), notifier: notifyfake.New(), ctx: context.Background(), execCmd: peopleEaterExecIdle()}
			d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true, TokenFile: token, URL: "http://people-eater.test", FileIdeas: tt.fileIdeas}}}
			d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
				body := `{"month":"2026-12"}`
				if r.URL.Path == "/v1/weekly" {
					weekly++
					body = `{"scores":{"week":""}}`
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			d.triggerPeopleEater()
			if weekly != tt.wantWeekly {
				t.Fatalf("weekly reads = %d; want %d", weekly, tt.wantWeekly)
			}
		})
	}
}

// TestTriggerPeopleEaterRecordsFromTheIdeaFetch: with file_ideas set a tick makes one weekly request and records its report; unset, it makes none and writes no record.
func TestTriggerPeopleEaterRecordsFromTheIdeaFetch(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name       string
		fileIdeas  bool
		wantWeekly int
	}{{"file_ideas set records the fetched report", true, 1}, {"file_ideas unset records nothing", false, 0}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town, weekly := t.TempDir(), 0
			peopleEaterRecordTick(t, town, now, tt.fileIdeas, func(path string) (int, string) {
				if path != "/v1/weekly" {
					return http.StatusOK, `{"month":"2026-12"}`
				}
				weekly++
				return http.StatusOK, `{"month":"2026-12","cap_micros":10,"committed_micros":4,"scores":{"week":""}}`
			})
			if weekly != tt.wantWeekly {
				t.Fatalf("weekly reads = %d; want %d", weekly, tt.wantWeekly)
			}
			rec, err := peopleeater.ReadWeekly(town)
			if tt.wantWeekly == 0 {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("ReadWeekly = %+v, %v; want no record file", rec, err)
				}
			} else if err != nil || !rec.At.Equal(now) || rec.Weekly.Month != "2026-12" {
				t.Fatalf("ReadWeekly = %+v, %v; want At %v and month 2026-12", rec, err, now)
			}
		})
	}
}

// TestTriggerPeopleEaterKeepsTheRecordWhenTheWeeklyFetchFails: a weekly answer of 500 records nothing, so an earlier record file stays byte for byte.
func TestTriggerPeopleEaterKeepsTheRecordWhenTheWeeklyFetchFails(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := peopleeater.WriteWeekly(town, peopleeater.WeeklyRecord{At: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Weekly: peopleeater.Weekly{Month: "2026-11"}}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(peopleeater.WeeklyPath(town))
	if err != nil {
		t.Fatal(err)
	}
	weekly := 0
	peopleEaterRecordTick(t, town, time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC), true, func(path string) (int, string) {
		if path != "/v1/weekly" {
			return http.StatusOK, `{"month":"2026-12"}`
		}
		weekly++
		return http.StatusInternalServerError, `{"error":"down"}`
	})
	after, err := os.ReadFile(peopleeater.WeeklyPath(town))
	if weekly != 1 || err != nil || !bytes.Equal(before, after) {
		t.Fatalf("weekly reads = %d; the record is %q, %v; want one read and the earlier %q unchanged", weekly, after, err, before)
	}
}

// peopleEaterRecordTick runs one tick of a daemon recording under town, with file_ideas as given; answer gives the status and body for each request path.
func peopleEaterRecordTick(t *testing.T, town string, now time.Time, fileIdeas bool, answer func(path string) (int, string)) {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{config: &Config{TownRoot: town}, logger: discardLogger, notifier: notifyfake.New(), ctx: context.Background(), clock: clockwork.NewFakeClockAt(now), execCmd: peopleEaterExecIdle()}
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true, TokenFile: token, URL: "http://people-eater.test", FileIdeas: fileIdeas}}}
	d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
		status, body := answer(r.URL.Path)
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	d.triggerPeopleEater()
}

// TestTriggerPeopleEaterProposalGate: a tick reads the proposals and files them through the bead store only when file_proposals is set.
func TestTriggerPeopleEaterProposalGate(t *testing.T) {
	t.Parallel()
	// The file step's log prefix. A tick that runs the step logs it only when the filer fails.
	const fileProposalsLogPrefix = "people_eater: file proposals"
	for _, tt := range []struct {
		name          string
		fileProposals bool
		wantProposals int
		wantFileLog   string // the line the file step logs when the bead store's list call fails; empty when no file-proposals line may be logged
	}{
		{"file_proposals set runs the proposals step against the endpoint and the bead store", true, 1, "people_eater: file proposals: proposal_filer: list filed proposals:"},
		{"file_proposals unset sends no request to the proposals endpoint", false, 0, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			token := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var logged bytes.Buffer
			proposals := 0
			// A bd path that does not exist makes every bead-store call fail in-process. The first
			// such call is the filer's list, so its wrapped error in the file step's log line shows
			// the step reached the bead store without running bd.
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&logged, "", 0), notifier: notifyfake.New(), ctx: context.Background(), bdPath: filepath.Join(t.TempDir(), "no-such-bd"), execCmd: peopleEaterExecIdle()}
			d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true, TokenFile: token, URL: "http://people-eater.test", FileProposals: tt.fileProposals}}}
			d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
				body := `{"month":"2026-12","committed_micros":1,"soft_micros":4,"hard_micros":8}`
				if r.URL.Path == "/v1/proposals" {
					proposals++
					body = `{"proposals":[{"id":"pe-1","kind":"email","text":"Hello."}]}`
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			d.triggerPeopleEater()
			if proposals != tt.wantProposals {
				t.Fatalf("proposals requests = %d; want %d", proposals, tt.wantProposals)
			}
			if tt.wantFileLog == "" {
				if strings.Contains(logged.String(), fileProposalsLogPrefix) {
					t.Fatalf("the trigger logged %q; want no file proposals line when unset", logged.String())
				}
			} else if !strings.Contains(logged.String(), tt.wantFileLog) {
				t.Fatalf("the trigger logged %q; want a line containing %q", logged.String(), tt.wantFileLog)
			}
		})
	}
}

// TestPeopleEaterToken: a token file reads back trimmed and configured; an absent file is the unconfigured town; a whitespace-only file and an unreadable path are errors naming the path and never the token.
func TestPeopleEaterToken(t *testing.T) {
	t.Parallel()
	write := func(content string) func(*testing.T, string) {
		return func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name      string
		setup     func(*testing.T, string)
		wantToken string
		wantErr   bool
	}{
		{"a token and a newline", write("tok-test-0000\n"), "tok-test-0000", false},
		{"an absent file", func(*testing.T, string) {}, "", false},
		{"a whitespace-only file", write(" \n\t\n"), "", true},
		{"a directory at the path", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, "", true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "people-eater.token")
			tt.setup(t, path)
			got, set, err := peopleEaterReadToken(path)
			if got != tt.wantToken || set != (tt.wantToken != "") || (err != nil) != tt.wantErr {
				t.Fatalf("peopleEaterReadToken() = %q, %v, %v; want %q, configured %v, error %v", got, set, err, tt.wantToken, tt.wantToken != "", tt.wantErr)
			}
			if err != nil && (!strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "tok-test-0000")) {
				t.Errorf("error %q must name %q and never the token", err, path)
			}
		})
	}
}

// TestPeopleEaterSettings: the patrol's interval, token file and service URL read
// from the daemon config, defaulting when absent and refusing a bad code-built block.
func TestPeopleEaterSettings(t *testing.T) {
	t.Parallel()
	block := func(c *agentconfig.PeopleEaterConfig) *DaemonPatrolConfig {
		return &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: c}}
	}
	cases := []struct {
		name       string
		cfg        *DaemonPatrolConfig
		wantEvery  time.Duration
		wantToken  string
		wantURL    string
		wantIntErr string
		wantTokErr string
		wantURLErr string
	}{
		{"a nil config", nil, 10 * time.Minute, agentconfig.PeopleEaterDefaultTokenFile, "", "", "", "patrols.people_eater.url"},
		{"a config with no patrols", &DaemonPatrolConfig{}, 10 * time.Minute, agentconfig.PeopleEaterDefaultTokenFile, "", "", "", "patrols.people_eater.url"},
		{"a config with no block", &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}, 10 * time.Minute, agentconfig.PeopleEaterDefaultTokenFile, "", "", "", "patrols.people_eater.url"},
		{"a configured block", block(&agentconfig.PeopleEaterConfig{Interval: "2h", TokenFile: "/run/k/token", URL: "http://people-eater.gt.svc:8080/"}), 2 * time.Hour, "/run/k/token", "http://people-eater.gt.svc:8080", "", "", ""},
		{"a block built in code the loader never judged", block(&agentconfig.PeopleEaterConfig{Interval: "30s", TokenFile: "token", URL: "http://people-eater.gt.svc:8080"}), 0, "", "http://people-eater.gt.svc:8080", "patrols.people_eater.interval", "patrols.people_eater.token_file", ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			every, err := peopleEaterInterval(tt.cfg)
			if tt.wantIntErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantIntErr) {
					t.Errorf("peopleEaterInterval error = %v, want one naming %q", err, tt.wantIntErr)
				}
			} else if err != nil || every != tt.wantEvery {
				t.Errorf("peopleEaterInterval = %v, %v; want %v, nil", every, err, tt.wantEvery)
			}
			token, err := peopleEaterTokenFile(tt.cfg)
			if tt.wantTokErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantTokErr) {
					t.Errorf("peopleEaterTokenFile error = %v, want one naming %q", err, tt.wantTokErr)
				}
			} else if err != nil || token != tt.wantToken {
				t.Errorf("peopleEaterTokenFile = %q, %v; want %q, nil", token, err, tt.wantToken)
			}
			url, err := peopleEaterURL(tt.cfg)
			if tt.wantURLErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantURLErr) {
					t.Errorf("peopleEaterURL error = %v, want one naming %q", err, tt.wantURLErr)
				}
			} else if err != nil || url != tt.wantURL {
				t.Errorf("peopleEaterURL = %q, %v; want %q, nil", url, err, tt.wantURL)
			}
		})
	}
}

// peopleEaterTransport answers one http.Client's requests in process.
type peopleEaterTransport func(*http.Request) (*http.Response, error)

// RoundTrip implements http.RoundTripper.
func (f peopleEaterTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// peopleEaterExecFake answers the daemon's execCmd seam and records the command it saw.
type peopleEaterExecFake struct {
	calls          int
	argv           []string
	stdout, stderr []byte
	err            error
}

func (f *peopleEaterExecFake) run(cmd *exec.Cmd) ([]byte, []byte, error) {
	f.calls++
	f.argv = cmd.Args
	return f.stdout, f.stderr, f.err
}

// peopleEaterExecIdle answers the funnel Job list with no Jobs, for existing tick tests not about the funnel check.
func peopleEaterExecIdle() func(*exec.Cmd) ([]byte, []byte, error) {
	return func(*exec.Cmd) ([]byte, []byte, error) { return []byte(`{"items":[]}`), nil, nil }
}

func peopleEaterFunnelTick(t *testing.T, rec *notifyfake.Recorder, run func(*exec.Cmd) ([]byte, []byte, error), fetchErr error) (error, string) {
	t.Helper()
	var logged bytes.Buffer
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&logged, "", 0), notifier: rec}
	d.execCmd = run
	err := d.runPeopleEaterTick(t.Context(), &peopleEaterState{}, peopleEaterTickSeams{
		readToken: func(string) (string, bool, error) { return "tok-test-0000", true, nil },
		funnelJob: d.checkPeopleEaterFunnelJob,
		fetch:     func(context.Context, string) (peopleeater.Status, error) { return peopleeater.Status{}, fetchErr },
		evaluate:  peopleeater.Evaluate,
	}, "people-eater.token")
	return err, logged.String()
}

// TestPeopleEaterFunnelJob: the newest funnel Job's conditions raise or clear its alert, even with a failed fetch or a warning on stderr; a running Job or no funnel Job does neither; an unreadable list raises the unread alert, logs an error and echoes no output; the trigger runs the Jobs list through execCmd and records the last run when the list cannot be read.
func TestPeopleEaterFunnelJob(t *testing.T) {
	t.Parallel()
	job := func(name, ts, conds string) string {
		return fmt.Sprintf(`{"metadata":{"name":%q,"creationTimestamp":%q},"status":{"conditions":[%s]}}`, name, ts, conds)
	}
	list := func(items ...string) string { return `{"items":[` + strings.Join(items, ",") + `]}` }
	const (
		oldTS, newTS = "2026-12-21T06:00:00Z", "2026-12-28T06:00:00Z"
		failed       = `{"type":"Failed","status":"True"}`
		complete     = `{"type":"Complete","status":"True"}`
		running      = `{"type":"Active","status":"True"},{"type":"Failed","status":"False"}`
		sentinel     = "SENTINEL-KUBECTL-OUTPUT"
		unreadText   = "the weekly funnel Job could not be read"
	)
	fetchErr := errors.New("service down")
	clearErr := errors.New("the notifier refused the clear")
	tests := []struct {
		name        string
		run         *peopleEaterExecFake
		fetchErr    error
		failClear   error  // when set, every clear is refused with this error
		wantErr     string // fixed wording the people_eater: log line must hold
		wantErrIs   error  // when set, the log line must hold this error's text
		wantEsc     string // escalation fingerprint; empty means none
		wantEscText string // substring the alert reason must hold
		wantClears  []string
	}{
		{"newest Failed escalates naming the Job even when the fetch fails", &peopleEaterExecFake{stdout: []byte(list(job("people-eater-funnel-old", oldTS, complete), job("people-eater-funnel-new", newTS, failed)))}, fetchErr, nil, "", nil, alertKeyPeopleEaterFunnelJob, "people-eater-funnel-new", []string{alertKeyPeopleEaterFunnelJobUnread}},
		{"a warning on stderr beside good JSON raises as usual", &peopleEaterExecFake{stdout: []byte(list(job("people-eater-funnel-new", newTS, failed))), stderr: []byte("Warning: kubectl deprecated a flag\n" + sentinel)}, nil, nil, "", nil, alertKeyPeopleEaterFunnelJob, "people-eater-funnel-new", []string{alertKeyPeopleEaterFunnelJobUnread}},
		{"a newest Failed Job escalates even when every clear fails", &peopleEaterExecFake{stdout: []byte(list(job("people-eater-funnel-new", newTS, failed)))}, nil, clearErr, "clearing the funnel Job alerts", clearErr, alertKeyPeopleEaterFunnelJob, "people-eater-funnel-new", nil},
		{"newest Complete clears and an older Failed does not raise", &peopleEaterExecFake{stdout: []byte(list(job("people-eater-funnel-old", oldTS, failed), job("people-eater-funnel-new", newTS, complete)))}, nil, nil, "", nil, "", "", []string{alertKeyPeopleEaterFunnelJob, alertKeyPeopleEaterFunnelJobUnread}},
		{"a running Job raises nothing and leaves the funnel Job alert", &peopleEaterExecFake{stdout: []byte(list(job("people-eater-funnel-run", newTS, running)))}, nil, nil, "", nil, "", "", []string{alertKeyPeopleEaterFunnelJobUnread}},
		{"no funnel Job clears unread and leaves the funnel Job alert", &peopleEaterExecFake{stdout: []byte(list(job("other-job", newTS, failed)))}, nil, nil, "", nil, "", "", []string{alertKeyPeopleEaterFunnelJobUnread}},
		{"a failed command escalates unread without its output", &peopleEaterExecFake{stdout: []byte(sentinel), stderr: []byte(sentinel), err: errors.New("exec failed")}, nil, nil, "kubectl get jobs command failed", nil, alertKeyPeopleEaterFunnelJobUnread, unreadText, nil},
		{"bad JSON escalates unread without echoing it", &peopleEaterExecFake{stdout: []byte(sentinel)}, nil, nil, "not a Job list", nil, alertKeyPeopleEaterFunnelJobUnread, unreadText, nil},
		{"missing items escalates unread without echoing it", &peopleEaterExecFake{stdout: []byte(`{"kind":"List","note":"` + sentinel + `"}`)}, nil, nil, "has no items", nil, alertKeyPeopleEaterFunnelJobUnread, unreadText, nil},
		{"an unreadable creationTimestamp escalates unread without echoing it", &peopleEaterExecFake{stdout: []byte(list(`{"metadata":{"name":"people-eater-funnel-x","creationTimestamp":"` + sentinel + `"}}`))}, nil, nil, "unreadable creationTimestamp", nil, alertKeyPeopleEaterFunnelJobUnread, unreadText, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := notifyfake.New()
			if tt.failClear != nil {
				rec.Fail(notifyfake.KindClear, tt.failClear)
			}
			err, logged := peopleEaterFunnelTick(t, rec, tt.run.run, tt.fetchErr)
			if tt.run.calls != 1 {
				t.Fatalf("runner calls = %d, want 1", tt.run.calls)
			}
			// The funnel step never sets the tick's error. A refused clear still
			// fails the tick through the spend alerts' own clear, as it did before.
			wantTick := tt.fetchErr
			if wantTick == nil {
				wantTick = tt.failClear
			}
			if (wantTick != nil && !errors.Is(err, wantTick)) || (wantTick == nil && err != nil) {
				t.Fatalf("tick error = %v, want %v (the fetch error, else the spend alerts' refused clear, else nil)", err, wantTick)
			}
			if tt.wantErr != "" {
				if !strings.Contains(logged, "people_eater: ") || !strings.Contains(logged, tt.wantErr) || strings.Contains(logged, sentinel) {
					t.Fatalf("tick log = %q, want a people_eater: line holding %q and none of kubectl's output", logged, tt.wantErr)
				}
			}
			if tt.wantErrIs != nil && !strings.Contains(logged, tt.wantErrIs.Error()) {
				t.Fatalf("tick log = %q, want it holding %v", logged, tt.wantErrIs)
			}
			escs := rec.Escalations()
			if tt.wantEsc == "" {
				if len(escs) != 0 {
					t.Fatalf("escalations = %+v, want none", escs)
				}
			} else if len(escs) != 1 || escs[0].Escalation.Fingerprint != tt.wantEsc || !strings.Contains(escs[0].Escalation.Reason, tt.wantEscText) || strings.Contains(escs[0].Escalation.Reason, sentinel) {
				t.Fatalf("escalations = %+v, want one under %s naming %q and no kubectl output", escs, tt.wantEsc, tt.wantEscText)
			}
			cleared := map[string]bool{}
			for _, c := range rec.Clears() {
				if c.Err != nil {
					continue
				}
				for _, fp := range c.Fingerprints {
					cleared[fp] = true
				}
			}
			for _, key := range []string{alertKeyPeopleEaterFunnelJob, alertKeyPeopleEaterFunnelJobUnread} {
				if cleared[key] != slices.Contains(tt.wantClears, key) {
					t.Errorf("clear of %s = %v, want %v (clears %+v)", key, cleared[key], slices.Contains(tt.wantClears, key), rec.Clears())
				}
			}
		})
	}
	notifyErr := errors.New("notify refused")
	for _, tt := range []struct {
		name, wantErr string
		fail          notifyfake.Kind
		stdout        string
	}{
		{"a failed funnel Job alert clear is logged", "clearing the funnel Job alerts", notifyfake.KindClear, `{"items":[]}`},
		{"a failed funnel Job escalation is logged", "filing the " + alertKeyPeopleEaterFunnelJob + " alert", notifyfake.KindEscalate, list(job("people-eater-funnel-new", newTS, failed))},
		{"a failed unread escalation is logged", "filing the " + alertKeyPeopleEaterFunnelJobUnread + " alert", notifyfake.KindEscalate, sentinel},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := notifyfake.New()
			rec.Fail(tt.fail, notifyErr)
			run := &peopleEaterExecFake{stdout: []byte(tt.stdout)}
			err, logged := peopleEaterFunnelTick(t, rec, run.run, nil)
			// A refused clear also fails the tick through the spend alerts' own
			// clear; a refused escalation touches only the funnel step, which logs.
			tickOK := err == nil
			if tt.fail == notifyfake.KindClear {
				tickOK = errors.Is(err, notifyErr)
			}
			if run.calls != 1 || !tickOK || !strings.Contains(logged, "people_eater: ") || !strings.Contains(logged, tt.wantErr) || !strings.Contains(logged, notifyErr.Error()) || strings.Contains(logged, sentinel) {
				t.Fatalf("runner calls = %d, tick error = %v, log = %q; want 1, a people_eater: line holding %q and %q and no kubectl output", run.calls, err, logged, tt.wantErr, notifyErr.Error())
			}
		})
	}
	t.Run("triggerPeopleEater runs the Jobs list through execCmd", func(t *testing.T) {
		t.Parallel()
		token := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		run := &peopleEaterExecFake{stdout: []byte(`{"items":[]}`)}
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: discardLogger, notifier: notifyfake.New(), ctx: context.Background()}
		d.execCmd = run.run
		d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true, TokenFile: token, URL: "http://people-eater.test"}}}
		d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"month":"2026-12"}`)), Request: r}, nil
		})}
		d.triggerPeopleEater()
		want := []string{"kubectl", "get", "jobs", "-n", updatejob.DefaultNamespace, "-o", "json"}
		if run.calls != 1 || !slices.Equal(run.argv, want) {
			t.Errorf("execCmd calls = %d, argv %q; want 1, %q", run.calls, run.argv, want)
		}
	})
	t.Run("an unreadable list still records the people_eater last run", func(t *testing.T) {
		t.Parallel()
		token := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		townRoot := t.TempDir()
		clock := clockwork.NewFakeClockAt(time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC))
		var logged bytes.Buffer
		run := &peopleEaterExecFake{stdout: []byte(sentinel)}
		rec := notifyfake.New()
		d := &Daemon{config: &Config{TownRoot: townRoot}, logger: log.New(&logged, "", 0), notifier: rec, ctx: context.Background(), clock: clock}
		d.execCmd = run.run
		d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true, TokenFile: token, URL: "http://people-eater.test"}}}
		d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"month":"2026-12"}`)), Request: r}, nil
		})}
		d.triggerPeopleEater()
		runs, err := ReadPatrolLastRuns(townRoot)
		if err != nil {
			t.Fatalf("ReadPatrolLastRuns: %v", err)
		}
		at, ok := runs[peopleEaterPatrol]
		if !ok || !at.Equal(clock.Now()) {
			t.Fatalf("people_eater last run = %v (recorded %t), want recorded at the daemon clock's %v", at, ok, clock.Now())
		}
		if run.calls != 1 || !strings.Contains(logged.String(), "people_eater: ") || !strings.Contains(logged.String(), unreadText) || strings.Contains(logged.String(), sentinel) {
			t.Errorf("execCmd calls = %d, log = %q; want 1 and a people_eater: line holding %q and no kubectl output", run.calls, logged.String(), unreadText)
		}
		escs := rec.Escalations()
		if len(escs) != 1 || escs[0].Escalation.Fingerprint != alertKeyPeopleEaterFunnelJobUnread {
			t.Errorf("escalations = %+v, want one under %s", escs, alertKeyPeopleEaterFunnelJobUnread)
		}
	})
}

// TestPeopleEaterTickStart: a second start while the first runs is skipped with the skip line and starts no second tick.
func TestPeopleEaterTickStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		token := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var logged bytes.Buffer
		entered, release := make(chan struct{}, 1), make(chan struct{})
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&logged, "", 0), notifier: notifyfake.New(), ctx: context.Background(), execCmd: peopleEaterExecIdle()}
		d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true, TokenFile: token, URL: "http://people-eater.test"}}}
		d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
			entered <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"month":"2026-12"}`)), Request: r}, nil
		})}
		f := &peopleEaterFlight{}
		d.startPeopleEaterTick(f)
		awaitOrFail(t, entered, "the first tick never reached the service")
		d.startPeopleEaterTick(f)
		skipped := strings.Contains(logged.String(), "people_eater: previous tick still running, skipping")
		close(release)
		synctest.Wait()
		if !skipped || len(entered) != 0 {
			t.Errorf("second start: skip line logged = %v, %d service calls queued; want true and 0", skipped, len(entered))
		}
		if !f.Begin() {
			t.Fatal("the guard stayed held after the first tick ended")
		}
	})
}

// TestPatrolGuardPeopleEaterSurvivesPanic: a panic at the fetch seam ends the pass, not the daemon: it is recorded as patrol:people_eater_patrol and the flight returns to idle.
func TestPatrolGuardPeopleEaterSurvivesPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		token := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), execCmd: peopleEaterExecIdle(), notifier: notifyfake.New()}
		d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true, TokenFile: token, URL: "http://people-eater.test"}}}
		d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(*http.Request) (*http.Response, error) {
			panic("people_eater_patrol probe boom")
		})}
		f := &peopleEaterFlight{}

		d.startPeopleEaterTick(f)
		synctest.Wait()

		if f.running.Load() {
			t.Error("the people_eater flight is still running after the pass panicked")
		}
		assertPatrolPanicRecorded(t, d, "people_eater_patrol")
	})
}

// TestPeopleEaterFetchSeam: the production fetch seam sends the bearer token to
// /v1/status and reads a soft-reached status; a 500 is an error that never
// carries the token.
func TestPeopleEaterFetchSeam(t *testing.T) {
	t.Parallel()
	const token = "tok-test-0000"
	cases := []struct {
		name    string
		status  int
		body    string
		want    peopleeater.Status
		wantErr bool
	}{
		{"a soft-reached status with the bearer token", http.StatusOK, `{"month":"2026-12","committed_micros":5000000,"soft_micros":4000000,"hard_micros":8000000,"soft_reached":true}`,
			peopleeater.Status{Month: "2026-12", CommittedMicros: 5_000_000, SoftMicros: 4_000_000, HardMicros: 8_000_000, SoftReached: true}, false},
		{"a 500 is an error without the token", http.StatusInternalServerError, "upstream down", peopleeater.Status{}, true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
				status, body := http.StatusUnauthorized, "unexpected request"
				if r.Method == http.MethodGet && r.URL.Path == "/v1/status" && r.Header.Get("Authorization") == "Bearer "+token {
					status, body = tt.status, tt.body
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			got, err := peopleEaterSeamsOf(client, "http://people-eater.test").fetch(t.Context(), token)
			if (err != nil) != tt.wantErr || (!tt.wantErr && got != tt.want) || (err != nil && strings.Contains(err.Error(), token)) {
				t.Fatalf("fetch = %+v, %v; want %+v, error %v, and no token in the error", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

// TestPeopleEaterTrigger: a nil config or an inactive patrol does nothing; setting errors and a tick error are logged under people_eater:; an active configured patrol fetches once.
func TestPeopleEaterTrigger(t *testing.T) {
	t.Parallel()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	block := func(enabled bool, token, url string) *DaemonPatrolConfig {
		return &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: enabled, TokenFile: token, URL: url}}}
	}
	const serviceURL = "http://people-eater.test"
	cases := []struct {
		name      string
		cfg       *Config
		patrols   *DaemonPatrolConfig
		wantFetch bool
		wantLog   string
	}{
		{"a nil config does nothing", nil, block(true, token, serviceURL), false, ""},
		{"an inactive patrol does nothing", &Config{TownRoot: t.TempDir()}, block(false, token, serviceURL), false, ""},
		{"a relative token_file is logged and fetches nothing", &Config{TownRoot: t.TempDir()}, block(true, "token", serviceURL), false, "people_eater: patrols.people_eater.token_file"},
		{"a missing url is logged and fetches nothing", &Config{TownRoot: t.TempDir()}, block(true, token, ""), false, "people_eater: patrols.people_eater.url"},
		{"a token read error is logged", &Config{TownRoot: t.TempDir()}, block(true, t.TempDir(), serviceURL), false, "people_eater: reading the token file"},
		{"an active configured patrol fetches once", &Config{TownRoot: t.TempDir()}, block(true, token, serviceURL), true, ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			fetches := 0
			d := &Daemon{config: tt.cfg, patrolConfig: tt.patrols, logger: log.New(&logged, "", 0), notifier: notifyfake.New(), execCmd: peopleEaterExecIdle()}
			d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
				fetches++
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"month":"2026-12","committed_micros":1,"soft_micros":4,"hard_micros":8}`)), Request: r}, nil
			})}
			d.triggerPeopleEater()
			if (fetches == 1) != tt.wantFetch {
				t.Errorf("the trigger fetched %d times, want %v", fetches, tt.wantFetch)
			}
			if tt.wantLog != "" && !strings.Contains(logged.String(), tt.wantLog) || tt.wantLog == "" && (strings.Contains(logged.String(), "people_eater: ") || !tt.wantFetch && logged.Len() != 0) {
				t.Errorf("the trigger logged %q, want %q", logged.String(), tt.wantLog)
			}
		})
	}
}

// TestTriggerPeopleEaterRecordsTheLastRun: only a tick that checked the spend and
// returns no error records people_eater as the patrol's last run, at the daemon
// clock's time (gt-70hjvv's model for image_pins).
func TestTriggerPeopleEaterRecordsTheLastRun(t *testing.T) {
	t.Parallel()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const serviceURL = "http://people-eater.test"
	tests := []struct {
		name       string
		enabled    bool
		tokenFile  string
		status     int
		wantRecord bool
	}{
		{name: "a good fetch records the last run", enabled: true, tokenFile: token, status: http.StatusOK, wantRecord: true},
		{name: "a fetch that returns HTTP 500 records nothing", enabled: true, tokenFile: token, status: http.StatusInternalServerError},
		{name: "an inactive patrol records nothing", enabled: false, tokenFile: token, status: http.StatusOK},
		{name: "an unconfigured tick with no token file records nothing", enabled: true, tokenFile: filepath.Join(t.TempDir(), "absent"), status: http.StatusOK},
		{name: "a token read error records nothing", enabled: true, tokenFile: t.TempDir(), status: http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			clock := clockwork.NewFakeClockAt(time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC))
			patrols := &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: tt.enabled, TokenFile: tt.tokenFile, URL: serviceURL}}}
			d := &Daemon{config: &Config{TownRoot: townRoot}, patrolConfig: patrols, logger: log.New(io.Discard, "", 0), notifier: notifyfake.New(), clock: clock, execCmd: peopleEaterExecIdle()}
			d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tt.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"month":"2026-12","committed_micros":1,"soft_micros":4,"hard_micros":8}`)), Request: r}, nil
			})}

			d.triggerPeopleEater()

			runs, err := ReadPatrolLastRuns(townRoot)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("ReadPatrolLastRuns: %v", err)
			}
			at, ok := runs[peopleEaterPatrol]
			if ok != tt.wantRecord {
				t.Fatalf("people_eater recorded = %t (at %v), want %t", ok, at, tt.wantRecord)
			}
			if tt.wantRecord && !at.Equal(clock.Now()) {
				t.Errorf("last run = %v, want the daemon clock's %v", at, clock.Now())
			}
		})
	}
}

// TestPeopleEaterStop: stop calls stop and logs nothing when idle, tolerates a nil stop, and logs a tick past the bound (10s at bound <= 0).
func TestPeopleEaterStop(t *testing.T) {
	t.Parallel()
	const bound = 20 * time.Millisecond
	for _, tc := range []struct {
		name      string
		stop      func(*int) func()
		bound     time.Duration
		wantWait  time.Duration
		wantCalls int
		wantLog   string
	}{
		{"no tick calls stop and logs nothing", func(c *int) func() { return func() { *c++ } }, bound, 0, 1, ""},
		{"a nil stop func does not panic", func(*int) func() { return nil }, 0, 0, 0, ""},
		{"a tick past the bound logs it", func(*int) func() { return nil }, bound, bound, 0, "people_eater: a tick is still running " + bound.String() + " after the ticker stopped; Run leaves without it"},
		{"a zero bound uses the 10s default", func(*int) func() { return nil }, 0, peopleEaterJoinWait, 0, "people_eater: a tick is still running " + peopleEaterJoinWait.String() + " after the ticker stopped; Run leaves without it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var logged bytes.Buffer
				d := &Daemon{logger: log.New(&logged, "", 0)}
				f := &peopleEaterFlight{}
				if tc.wantWait > 0 {
					f.Begin()
				}
				calls := 0
				start := time.Now()
				d.stopPeopleEaterPatrol(tc.stop(&calls), f, tc.bound)
				if tc.wantWait > 0 && time.Since(start) < tc.wantWait {
					t.Errorf("returned after %v, want at least %v", time.Since(start), tc.wantWait)
				}
				if calls != tc.wantCalls {
					t.Errorf("stop called %d times, want %d", calls, tc.wantCalls)
				}
				if got := logged.String(); (tc.wantLog == "") != (got == "") || !strings.Contains(got, tc.wantLog) {
					t.Errorf("logged %q, want %q", got, tc.wantLog)
				}
			})
		})
	}
}

// TestPeopleEaterBeat: the beat starts one tick against the fake service unless a shutdown holds the lock.
func TestPeopleEaterBeat(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		shutdown bool
		want     int
	}{{"a daemon not shutting down runs one tick", false, 1}, {"a daemon shutting down runs no tick", true, 0}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				town, token := t.TempDir(), filepath.Join(t.TempDir(), "token")
				if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if tt.shutdown {
					if err := os.Mkdir(filepath.Join(town, "daemon"), 0o755); err != nil {
						t.Fatal(err)
					}
					lock := flock.New(filepath.Join(town, "daemon", "shutdown.lock"))
					if locked, err := lock.TryLock(); err != nil || !locked {
						t.Fatalf("holding the shutdown lock: locked %v, err %v", locked, err)
					}
					defer func() { _ = lock.Unlock() }()
				}
				served := make(chan struct{}, 4)
				d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0), notifier: notifyfake.New(), patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true, TokenFile: token, URL: "http://people-eater.test"}}}, execCmd: peopleEaterExecIdle()}
				d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
					served <- struct{}{}
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"month":"2026-12","committed_micros":1,"soft_micros":4,"hard_micros":8}`)), Request: r}, nil
				})}
				d.onPeopleEaterBeat()
				synctest.Wait()
				if got := len(served); got != tt.want {
					t.Errorf("the beat reached the fake service %d times, want %d", got, tt.want)
				}
			})
		})
	}
}
