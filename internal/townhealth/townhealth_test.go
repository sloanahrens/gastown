package townhealth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return now.Add(-d) }

// fake answers every source from its fields.
type fake struct {
	pings    []time.Duration
	pingErrs []error
	pinged   int

	execTax    time.Duration
	execTaxErr error

	load    HostLoad
	loadErr error

	hb    HeartbeatRecord
	hbErr error

	ticks    []Tick
	ticksErr error

	landings    []RigLandings
	landingsErr error
	since       time.Time

	escOpened time.Time
	escOK     bool
	escErr    error

	holders    []SlotHolder
	holdersErr error

	backupAt  time.Time
	backupOK  bool
	backupErr error

	mains    []RigMain
	mainsErr error

	promotions    []RigPromotion
	promotionsErr error

	configErr error

	waits   []PersonWait
	waitErr error

	seats    []Seat
	seatsErr error

	dispatch    DispatchRecord
	dispatchErr error

	// infra is the landing-infrastructure probe's last observation.
	infra LandingInfraReport

	// started is the daemon's start time the dispatch field reads.
	started time.Time

	// loadCtx is the context the last host read ran under.
	loadCtx context.Context
}

func (f *fake) Ping(context.Context) (time.Duration, error) {
	i := f.pinged
	f.pinged++
	if i < len(f.pingErrs) && f.pingErrs[i] != nil {
		return 0, f.pingErrs[i]
	}
	if i < len(f.pings) {
		return f.pings[i], nil
	}
	return 10 * time.Millisecond, nil
}

func (f *fake) Heartbeat() (HeartbeatRecord, error) { return f.hb, f.hbErr }
func (f *fake) ExecTax(context.Context) (time.Duration, error) {
	return f.execTax, f.execTaxErr
}
func (f *fake) Load1(ctx context.Context) (HostLoad, error) {
	f.loadCtx = ctx
	return f.load, f.loadErr
}

func (f *fake) Ticks() ([]Tick, error) { return f.ticks, f.ticksErr }
func (f *fake) Landings(_ context.Context, since time.Time) ([]RigLandings, error) {
	f.since = since
	return f.landings, f.landingsErr
}
func (f *fake) OldestEscalation(context.Context) (time.Time, bool, error) {
	return f.escOpened, f.escOK, f.escErr
}
func (f *fake) SlotHolders() ([]SlotHolder, error)     { return f.holders, f.holdersErr }
func (f *fake) NewestBackup() (time.Time, bool, error) { return f.backupAt, f.backupOK, f.backupErr }
func (f *fake) Mains() ([]RigMain, error)              { return f.mains, f.mainsErr }
func (f *fake) Promotions() ([]RigPromotion, error)    { return f.promotions, f.promotionsErr }
func (f *fake) Validate() error                        { return f.configErr }
func (f *fake) Seats() ([]Seat, error)                 { return f.seats, f.seatsErr }
func (f *fake) Dispatch() (DispatchRecord, error)      { return f.dispatch, f.dispatchErr }
func (f *fake) LandingInfra() LandingInfraReport       { return f.infra }
func (f *fake) NeedsHuman(context.Context) ([]PersonWait, error) {
	return f.waits, f.waitErr
}

// healthy is a fake town with every field green.
func healthy() *fake {
	return &fake{
		execTax: 9 * time.Millisecond,
		// A host well under its core count, so a healthy town's exec-tax
		// reading is judged on the probe alone.
		load:     HostLoad{Average: 1, Cores: 8},
		hb:       HeartbeatRecord{At: ago(time.Minute), Count: 41},
		ticks:    []Tick{{Name: "wisp_reaper", Interval: 30 * time.Minute, LastFired: ago(10 * time.Minute)}},
		landings: []RigLandings{{Rig: "gastown", Landed: 7, Pending: 1, Oldest: ago(time.Minute), OldestBead: "gt-x"}},
		backupAt: ago(12 * time.Hour), backupOK: true,
		mains:      []RigMain{{Rig: "gastown", LastRun: "abc", LastGreen: "abc", LastGreenAt: ago(time.Hour)}},
		promotions: []RigPromotion{{Rig: "gastown", LastPromoted: "abc", Green: "abc", GreenAt: ago(time.Hour)}},
		seats:      []Seat{{Rig: "gastown", Name: "polecat/opal", Run: true, Sampled: ago(time.Minute), Changed: ago(5 * time.Minute)}},
		dispatch: DispatchRecord{Active: true, Ticks: []DispatchTick{
			{At: ago(2 * time.Minute), Candidates: 2, Seats: []DispatchSeat{{Live: 1, Cap: 2}}, Dispatched: 1},
		}},
		started: ago(time.Hour),
	}
}

func inputs(f *fake) Inputs {
	return Inputs{
		Now: now, Thresholds: DefaultThresholds(), DaemonStarted: f.started,
		Dolt: f, ExecTax: f, Load: f, Heartbeat: f, Ticks: f, Landings: f, Escalations: f, Slots: f,
		Backups: f, Mains: f, Promotions: f, Config: f, NeedsHuman: f, Seats: f, Dispatch: f,
		LandingInfra: f,
	}
}

// field returns the report's field with key, failing when absent.
func field(t *testing.T, r Report, key string) Field {
	t.Helper()
	for _, f := range r.Fields {
		if f.Key() == key {
			return f
		}
	}
	var keys []string
	for _, f := range r.Fields {
		keys = append(keys, f.Key())
	}
	t.Fatalf("no field %q in %v", key, keys)
	return Field{}
}

func TestHealthyTownIsGreen(t *testing.T) {
	t.Parallel()
	r := Compute(context.Background(), inputs(healthy()))
	if r.Verdict != Green {
		for _, f := range r.Fields {
			if f.Verdict != Green {
				t.Errorf("field %s: %s %s %q", f.Key(), f.Verdict, f.Tag, f.Detail)
			}
		}
		t.Fatalf("verdict = %s, want green", r.Verdict)
	}
	if r.Landed == nil || *r.Landed != 7 {
		t.Errorf("Landed = %v, want 7", r.Landed)
	}
	if !r.At.Equal(now) || r.HeartbeatCount != 41 {
		t.Errorf("At %v count %d, want %v and 41", r.At, r.HeartbeatCount, now)
	}
	if f := field(t, r, "dolt"); f.Tag != Live || f.Value != "p50 10ms" {
		t.Errorf("dolt = %+v, want LIVE p50 10ms", f)
	}
}

func TestUnwiredSourcesAreUnknownNeverGreen(t *testing.T) {
	t.Parallel()
	r := Compute(context.Background(), Inputs{Now: now, Thresholds: DefaultThresholds()})
	if r.Verdict != VerdictUnknown || r.Verdict.ExitCode() != 3 {
		t.Fatalf("verdict = %s (exit %d), want unknown (3)", r.Verdict, r.Verdict.ExitCode())
	}
	if r.Landed != nil {
		t.Errorf("Landed = %d, want nil: an uncounted day is not zero", *r.Landed)
	}
	for _, f := range r.Fields {
		if f.Tag != Unknown || f.Verdict != VerdictUnknown || f.Value != "?" {
			t.Errorf("field %s = %+v, want UNKNOWN with value ?", f.Key(), f)
		}
	}
	// One field per source, less the host: a town with no load source has no
	// host reading to show, and an UNKNOWN would outrank every other field's
	// verdict for a reading that was only ever corroboration. The
	// person source is the exception: it reports one field per person label,
	// so it adds two to the count.
	if len(r.Fields) != 16 {
		t.Errorf("got %d fields, want one per source but the host, and three for the person source (16)", len(r.Fields))
	}
	for _, f := range r.Fields {
		if f.Key() == FieldHost {
			t.Errorf("an unwired host source still claimed a %s field: %+v", FieldHost, f)
		}
	}
}

func TestFailedQueriesAreUnknown(t *testing.T) {
	t.Parallel()
	boom := errors.New("bd: connection refused")
	f := healthy()
	f.hbErr, f.ticksErr, f.landingsErr, f.escErr, f.holdersErr = boom, boom, boom, boom, boom
	f.backupErr, f.mainsErr, f.waitErr, f.seatsErr = boom, boom, boom, boom
	f.execTaxErr, f.dispatchErr = boom, boom
	f.promotionsErr = boom
	r := Compute(context.Background(), inputs(f))
	for _, key := range []string{"daemon", "tick", "landing", "escalation", "slot", "backup", "main", "promote", "needs-human", "seat", "exec-tax", "dispatch"} {
		got := field(t, r, key)
		if got.Tag != Unknown || got.Detail != boom.Error() {
			t.Errorf("%s = %+v, want UNKNOWN carrying the error", key, got)
		}
	}
	if r.Verdict != VerdictUnknown {
		t.Errorf("verdict = %s, want unknown", r.Verdict)
	}
}

func TestVerdictIsWorstField(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   []Verdict
		want Verdict
	}{
		{[]Verdict{Green, Green}, Green},
		{[]Verdict{Green, Degraded}, Degraded},
		{[]Verdict{Red, Degraded, Green}, Red},
		{[]Verdict{Red, VerdictUnknown}, VerdictUnknown},
		{[]Verdict{Green, "bogus"}, "bogus"},
	} {
		v := Green
		for _, w := range tc.in {
			v = v.Worse(w)
		}
		if v != tc.want {
			t.Errorf("worst of %v = %s, want %s", tc.in, v, tc.want)
		}
	}
	for v, code := range map[Verdict]int{Green: 0, Degraded: 1, Red: 2, VerdictUnknown: 3} {
		if v.ExitCode() != code {
			t.Errorf("%s exit = %d, want %d", v, v.ExitCode(), code)
		}
	}
}

func TestDolt(t *testing.T) {
	t.Parallel()
	refused := errors.New("dial tcp 127.0.0.1:3307: connection refused")
	for name, tc := range map[string]struct {
		pings     []time.Duration
		errs      []error
		want      Verdict
		value     string
		detailHas string
	}{
		"p50 not mean":   {pings: []time.Duration{5 * time.Millisecond, 20 * time.Millisecond, 9 * time.Second}, want: Green, value: "p50 20ms"},
		"slow degraded":  {pings: []time.Duration{2 * time.Second, 2 * time.Second, 2 * time.Second}, want: Degraded, value: "p50 2s"},
		"slow red":       {pings: []time.Duration{6 * time.Second, 6 * time.Second, time.Second}, want: Red, value: "p50 6s"},
		"one failed":     {errs: []error{refused}, want: Degraded, value: "p50 10ms", detailHas: "1 of 3 pings failed"},
		"all failed red": {errs: []error{refused, refused, refused}, want: Red, value: "unreachable", detailHas: "connection refused"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.pings, f.pingErrs = tc.pings, tc.errs
			got := field(t, Compute(context.Background(), inputs(f)), "dolt")
			if got.Tag != Live || got.Verdict != tc.want || got.Value != tc.value || !strings.Contains(got.Detail, tc.detailHas) {
				t.Errorf("dolt = %+v, want LIVE %s %q detail containing %q", got, tc.want, tc.value, tc.detailHas)
			}
			if f.pinged != 3 {
				t.Errorf("pinged %d times, want DoltSamples (3)", f.pinged)
			}
		})
	}
}

// TestExecTax checks the field the daemon's exec probe publishes: the
// verdict on the median, and the raw milliseconds a reader compares between
// reports.
func TestExecTax(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		median    time.Duration
		threshold Limits
		want      Verdict
		value     string
	}{
		"clear":                           {median: 9 * time.Millisecond, threshold: DefaultThresholds().ExecTax, want: Green, value: "9ms/exec"},
		"at the threshold":                {median: 50 * time.Millisecond, threshold: DefaultThresholds().ExecTax, want: Red, value: "50ms/exec"},
		"taxed":                           {median: 180 * time.Millisecond, threshold: DefaultThresholds().ExecTax, want: Red, value: "180ms/exec"},
		"degenerate is degraded":          {median: 80 * time.Millisecond, threshold: Limits{Degraded: 60 * time.Millisecond, Red: 100 * time.Millisecond}, want: Degraded, value: "80ms/exec"},
		"a threshold of zero never trips": {median: time.Minute, threshold: Limits{}, want: Green, value: "1m/exec"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.execTax = tc.median
			in := inputs(f)
			in.Thresholds.ExecTax = tc.threshold
			r := Compute(context.Background(), in)
			got := field(t, r, "exec-tax")
			if got.Tag != Live || got.Verdict != tc.want || got.Value != tc.value {
				t.Errorf("exec-tax = %+v, want LIVE %s %q", got, tc.want, tc.value)
			}
			if r.ExecTaxMS == nil || *r.ExecTaxMS != float64(tc.median)/float64(time.Millisecond) {
				t.Errorf("ExecTaxMS = %v, want %v", r.ExecTaxMS, tc.median)
			}
			if tc.want != Green && got.Detail == "" {
				t.Errorf("exec-tax = %+v, want a detail naming what pays the cost", got)
			}
		})
	}
	// An unanswered probe is a question nobody can answer, not a fast tree.
	r := Compute(context.Background(), Inputs{Now: now, Thresholds: DefaultThresholds(), ExecTax: &fake{execTaxErr: errors.New("no temp dir")}})
	if r.ExecTaxMS != nil {
		t.Errorf("ExecTaxMS = %v with the probe failed, want nil", *r.ExecTaxMS)
	}
}

// TestExecTaxUnderLoad is the overload reading gt-v50sn: on 2026-10-05 a 79 ms
// exec probe under 54 load on an 8-core host read RED while the tree's grant
// was intact, and a red that clears itself teaches everyone to ignore red. A
// host far past its core count takes the reading down to degraded and names
// the load; a lost grant still reads red at any load, because the probe is
// then slow on an idle host too.
func TestExecTaxUnderLoad(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		median  time.Duration
		load    HostLoad
		loadErr error
		want    Verdict
		// town is the verdict every field together yields; "" means want. No
		// case differs today: a host that cannot be read has no field of its
		// own, so it leaves the probe's verdict standing.
		town   Verdict
		value  string
		detail string
	}{
		"a saturated host is degraded, not red": {
			median: 79 * time.Millisecond,
			load:   HostLoad{Average: 54, Cores: 8},
			want:   Degraded,
			value:  "79ms/exec load 54 on 8 cores",
			detail: "overloaded (load 54 on 8 cores)",
		},
		"a fractional load keeps its digits": {
			median: 79 * time.Millisecond,
			load:   HostLoad{Average: 6.75, Cores: 4},
			want:   Degraded,
			value:  "79ms/exec load 6.75 on 4 cores",
			detail: "overloaded (load 6.75 on 4 cores)",
		},
		"normal load stays red": {
			median: 79 * time.Millisecond,
			load:   HostLoad{Average: 8, Cores: 8},
			want:   Red,
			value:  "79ms/exec",
			detail: "every fresh executable in this tree pays 79ms",
		},
		// The reading the bead is about: 38 on 24 cores is past the old
		// per-core limit, so the thread-inflated load average alone excused
		// the red reading. Half the machine is idle, so nothing was
		// competing with the probe and the tax is the tree's.
		"a threaded host with idle CPU keeps the red reading": {
			median: 79 * time.Millisecond,
			load:   HostLoad{Average: 38, Cores: 24, CPUIdle: float64Ptr(47)},
			want:   Red,
			value:  "79ms/exec",
			detail: "every fresh executable in this tree pays 79ms",
		},
		"a host with no CPU to spare is degraded on the idle reading": {
			median: 79 * time.Millisecond,
			load:   HostLoad{Average: 38, Cores: 24, CPUIdle: float64Ptr(6)},
			want:   Degraded,
			value:  "79ms/exec 6% cpu idle",
			detail: "overloaded (6% cpu idle)",
		},
		"at the limit stays red": {
			median: 79 * time.Millisecond,
			load:   HostLoad{Average: 12, Cores: 8},
			want:   Red,
			value:  "79ms/exec",
		},
		"a clear probe is never rewritten": {
			median: 4 * time.Millisecond,
			load:   HostLoad{Average: 54, Cores: 8},
			want:   Green,
			value:  "4ms/exec",
		},
		"an unreadable host leaves the probe's verdict": {
			median:  79 * time.Millisecond,
			loadErr: errors.New("sysctl: not found"),
			want:    Red,
			value:   "79ms/exec",
		},
		"a host that reports no cores cannot corroborate": {
			median: 79 * time.Millisecond,
			load:   HostLoad{Average: 54},
			want:   Red,
			value:  "79ms/exec",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.execTax, f.load, f.loadErr = tc.median, tc.load, tc.loadErr
			r := Compute(context.Background(), inputs(f))
			got := field(t, r, "exec-tax")
			if got.Tag != Live || got.Verdict != tc.want || got.Value != tc.value {
				t.Errorf("exec-tax = %+v, want LIVE %s %q", got, tc.want, tc.value)
			}
			if tc.detail != "" && got.Detail != tc.detail {
				t.Errorf("exec-tax detail = %q, want %q", got.Detail, tc.detail)
			}
			// A downgraded verdict never hides the reading: the daemon's
			// transition log and the dashboard both compare the number.
			if r.ExecTaxMS == nil || *r.ExecTaxMS != float64(tc.median)/float64(time.Millisecond) {
				t.Errorf("ExecTaxMS = %v, want the probe's %v", r.ExecTaxMS, tc.median)
			}
			town := tc.want
			if tc.town != "" {
				town = tc.town
			}
			if r.Verdict != town {
				t.Errorf("town verdict = %s, want the exec-tax field's %s (every other field is green)", r.Verdict, town)
			}
		})
	}

	// The status line carries the probe's own reading and the load figure, so
	// an operator reading only the one line sees both what the exec cost and
	// why it was not called a tax.
	f := healthy()
	f.execTax, f.load = 79*time.Millisecond, HostLoad{Average: 54, Cores: 8}
	r := Compute(context.Background(), inputs(f))
	if !strings.Contains(Line(r, r.At, DefaultStaleAfter), "exec-tax=79ms/exec_load_54_on_8_cores") {
		t.Errorf("Line = %q, want the probe reading and the load", Line(r, r.At, DefaultStaleAfter))
	}
}

func TestDaemonHeartbeatFreshAndAdvancing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		hb   HeartbeatRecord
		prev *Report
		tag  Tag
		want Verdict
	}{
		"no baseline is recorded": {hb: HeartbeatRecord{At: ago(time.Minute), Count: 5}, tag: Recorded, want: Green},
		"advancing is live":       {hb: HeartbeatRecord{At: ago(time.Minute), Count: 6}, prev: &Report{At: ago(3 * time.Minute), HeartbeatCount: 5}, tag: Live, want: Green},
		"stale is red":            {hb: HeartbeatRecord{At: ago(40 * time.Minute), Count: 6}, prev: &Report{At: ago(3 * time.Minute), HeartbeatCount: 5}, tag: Live, want: Red},
		"stuck count degrades":    {hb: HeartbeatRecord{At: ago(time.Minute), Count: 5}, prev: &Report{At: ago(12 * time.Minute), HeartbeatCount: 5}, tag: Live, want: Degraded},
		"stuck briefly is fine":   {hb: HeartbeatRecord{At: ago(time.Minute), Count: 5}, prev: &Report{At: ago(time.Minute), HeartbeatCount: 5}, tag: Live, want: Green},
		"never beat is unknown":   {tag: Unknown, want: VerdictUnknown},
		// gt-v9oug: a restarted daemon records its start time as the heartbeat
		// with count 0, which reads fresh until the threshold passes.
		"fresh restart is green":                 {hb: HeartbeatRecord{At: ago(10 * time.Second)}, tag: Recorded, want: Green},
		"count 0 after a restart is not stuck":   {hb: HeartbeatRecord{At: ago(10 * time.Second)}, prev: &Report{At: ago(3 * time.Minute), HeartbeatCount: 12}, tag: Live, want: Green},
		"count 0 twice running is not stuck":     {hb: HeartbeatRecord{At: ago(time.Minute)}, prev: &Report{At: ago(12 * time.Minute)}, tag: Recorded, want: Green},
		"old start without a beat is degraded":   {hb: HeartbeatRecord{At: ago(15 * time.Minute)}, tag: Recorded, want: Degraded},
		"much older start without a beat is red": {hb: HeartbeatRecord{At: ago(40 * time.Minute)}, tag: Recorded, want: Red},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.hb = tc.hb
			in := inputs(f)
			in.Prev = tc.prev
			got := field(t, Compute(context.Background(), in), "daemon")
			if got.Tag != tc.tag || got.Verdict != tc.want {
				t.Errorf("daemon = %+v, want %s %s", got, tc.tag, tc.want)
			}
		})
	}
}

func TestTicksAgainstInterval(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.ticks = []Tick{
		{Name: "ok", Interval: time.Hour, LastFired: ago(90 * time.Minute)},
		{Name: "late", Interval: 15 * time.Minute, LastFired: ago(31 * time.Minute)},
		{Name: "dead", Interval: 15 * time.Minute, LastFired: ago(time.Hour)},
		{Name: "never", Interval: time.Hour},
	}
	r := Compute(context.Background(), inputs(f))
	for key, want := range map[string]Verdict{"tick:ok": Green, "tick:late": Degraded, "tick:dead": Red, "tick:never": VerdictUnknown} {
		if got := field(t, r, key); got.Verdict != want {
			t.Errorf("%s = %+v, want %s", key, got, want)
		}
	}
	if got := field(t, r, "tick:late"); got.Tag != Recorded || got.Value != "31m/15m" {
		t.Errorf("tick:late = %+v, want RECORDED 31m/15m", got)
	}
}

// gt-kwlnj1: a tick whose pass is in flight is judged by how long it has run.
func TestOverrunPassHealthRunning(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		lastFired time.Time
		running   time.Duration
		want      Verdict
		value     string
		detail    string
	}{
		{"under three intervals is green", ago(time.Minute), 80 * time.Second, Green, "running 1m20s/1m", ""},
		{"three intervals is degraded", ago(time.Minute), 3 * time.Minute, Degraded, "running 3m/1m", "pass running for 3m"},
		{"six intervals is red", ago(time.Minute), 6 * time.Minute, Red, "running 6m/1m", "pass running for 6m"},
		{"a first pass has no earlier end", time.Time{}, 80 * time.Second, Green, "running 1m20s/1m", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.ticks = []Tick{{Name: "overrun_guard", Interval: time.Minute, LastFired: tc.lastFired, RunningSince: ago(tc.running)}}
			got := field(t, Compute(context.Background(), inputs(f)), "tick:overrun_guard")
			if got.Verdict != tc.want || got.Value != tc.value || got.Detail != tc.detail {
				t.Errorf("tick:overrun_guard = %+v, want %s %q detail %q", got, tc.want, tc.value, tc.detail)
			}
		})
	}
}

func TestOverrunPassHealthNotRunning(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.ticks = []Tick{{Name: "overrun_guard", Interval: time.Minute, LastFired: ago(2 * time.Minute)}}
	got := field(t, Compute(context.Background(), inputs(f)), "tick:overrun_guard")
	if got.Verdict != Degraded || got.Value != "2m/1m" || got.Detail != "last fired 2m ago, interval 1m" {
		t.Errorf("tick:overrun_guard = %+v, want DEGRADED 2m/1m last fired 2m ago", got)
	}
}

// gt-6gugus: a running tick whose last end is six intervals old is red, even
// when its start marker says a pass is in flight; a last end one interval old
// leaves the running rule to judge it.
func TestOverrunPassHealthStaleLastRun(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		lastFired time.Time
		want      Verdict
		value     string
		detail    string
	}{
		{"last end seven intervals ago is red", ago(7 * time.Minute), Red, "running 30s/1m", "last pass ended 7m ago"},
		{"last end one interval ago is green", ago(time.Minute), Green, "running 30s/1m", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.ticks = []Tick{{Name: "overrun_guard", Interval: time.Minute, LastFired: tc.lastFired, RunningSince: ago(30 * time.Second)}}
			got := field(t, Compute(context.Background(), inputs(f)), "tick:overrun_guard")
			if got.Verdict != tc.want || got.Value != tc.value || got.Detail != tc.detail {
				t.Errorf("tick:overrun_guard = %+v, want %s %q detail %q", got, tc.want, tc.value, tc.detail)
			}
		})
	}
}

// gt-6gugus: a wedged pass stays red when its last end is stale too, and the
// field names both the running time and the age of the last end.
func TestOverrunPassHealthWedged(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.ticks = []Tick{{Name: "overrun_guard", Interval: time.Minute, LastFired: ago(10 * time.Minute), RunningSince: ago(10 * time.Minute)}}
	got := field(t, Compute(context.Background(), inputs(f)), "tick:overrun_guard")
	if got.Verdict != Red || got.Value != "running 10m/1m" || got.Detail != "pass running for 10m; last pass ended 10m ago" {
		t.Errorf("tick:overrun_guard = %+v, want RED running 10m/1m pass running for 10m; last pass ended 10m ago", got)
	}
}

// gt-6gugus: with no pass in flight, a last end six intervals old stays red
// as before.
func TestOverrunPassHealthStaleLastRunNotRunning(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.ticks = []Tick{{Name: "overrun_guard", Interval: time.Minute, LastFired: ago(7 * time.Minute)}}
	got := field(t, Compute(context.Background(), inputs(f)), "tick:overrun_guard")
	if got.Verdict != Red || got.Value != "7m/1m" || got.Detail != "last fired 7m ago, interval 1m" {
		t.Errorf("tick:overrun_guard = %+v, want RED 7m/1m last fired 7m ago", got)
	}
}

// gt-q1hyxt: a tick carrying its own error is one UNKNOWN field naming that
// tick and the error, and every other tick is judged as it would be alone.
func TestTicksOneErroredTickDoesNotBlankTheOthers(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.ticks = []Tick{
		{Name: "wisp_reaper", Interval: 30 * time.Minute, LastFired: ago(10 * time.Minute)},
		{Name: "dead", Interval: 15 * time.Minute, LastFired: ago(time.Hour)},
		{Name: "spec_dispatch", Err: errors.New("daemon start unknown")},
	}
	r := Compute(context.Background(), inputs(f))
	if got := field(t, r, "tick:spec_dispatch"); got.Tag != Unknown || got.Verdict != VerdictUnknown || got.Detail != "daemon start unknown" {
		t.Errorf("tick:spec_dispatch = %+v, want UNKNOWN naming the error", got)
	}
	if got := field(t, r, "tick:wisp_reaper"); got.Verdict != Green || got.Value != "10m/30m" {
		t.Errorf("tick:wisp_reaper = %+v, want GREEN 10m/30m", got)
	}
	if got := field(t, r, "tick:dead"); got.Verdict != Red || got.Value != "1h/15m" {
		t.Errorf("tick:dead = %+v, want RED 1h/15m", got)
	}
}

// gt-05kp1s: a tick's own error outranks its interval and its last firing.
// Each row would be judged GREEN or RED without the error, and each has only
// the error making it UNKNOWN, so moving the error check below either field
// turns a row red.
func TestTickErrOutranksIntervalAndLastFired(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		tick Tick
	}{
		{"usable interval and fresh last fire", Tick{Name: "wisp_reaper", Interval: 30 * time.Minute, LastFired: ago(time.Minute), Err: errors.New("tick read failed")}},
		{"usable interval and no last fire", Tick{Name: "wisp_reaper", Interval: 30 * time.Minute, Err: errors.New("tick read failed")}},
		{"no interval and fresh last fire", Tick{Name: "wisp_reaper", LastFired: ago(time.Minute), Err: errors.New("tick read failed")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.ticks = []Tick{tc.tick}
			got := field(t, Compute(context.Background(), inputs(f)), "tick:wisp_reaper")
			if got.Tag != Unknown || got.Verdict != VerdictUnknown || got.Detail != "tick read failed" {
				t.Errorf("tick:wisp_reaper = %+v, want UNKNOWN naming the tick error", got)
			}
		})
	}
}

// gt-m36as: the landing field judges the oldest pending submission's own age,
// not the time since the rig last landed. A submission made after hours of
// quiet is green, one that has outlived a whole gate plus a pass is red
// naming the bead and its wait, and a rig with nothing waiting is green
// however quiet it has been.
func TestLandings(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.landings = []RigLandings{
		// No landings in the day and nothing waiting: quiet is not a fault.
		{Rig: "quiet", Landed: 0, Pending: 0},
		// A fresh submission on the same quiet rig: green, because the bead
		// is young however old the rig's last landing is.
		{Rig: "fresh", Landed: 0, Pending: 2, Oldest: ago(time.Minute), OldestBead: "gt-fresh"},
		// A normal landing: the CI wait plus om review plus the merge takes
		// 3 to 5 minutes, and the 20 minute CI window dominates the budget, so
		// a five-minute wait is a healthy landing, not a stuck one.
		{Rig: "slow", Landed: 1, Pending: 1, Oldest: ago(5 * time.Minute), OldestBead: "gt-slow"},
		// At the whole stage budget: still a landing, not a queue.
		{Rig: "gating", Landed: 1, Pending: 1, Oldest: ago(LandingStageBudget), OldestBead: "gt-gating"},
		// Past the budget plus a pass interval: the queue is the problem.
		{Rig: "stuck", Landed: 1, Pending: 1, Oldest: ago(LandingWaitBudget + time.Minute), OldestBead: "gt-stuck"},
		// A pending bead with no readable submission time is a question the
		// field cannot answer.
		{Rig: "unstamped", Pending: 2},
	}
	r := Compute(context.Background(), inputs(f))
	if !f.since.Equal(ago(24 * time.Hour)) {
		t.Errorf("since = %v, want 24h before now", f.since)
	}
	for key, want := range map[string]Verdict{"landing/quiet": Green, "landing/fresh": Green, "landing/slow": Green, "landing/gating": Degraded, "landing/stuck": Red, "landing/unstamped": Degraded} {
		if got := field(t, r, key); got.Verdict != want {
			t.Errorf("%s = %+v, want %s", key, got, want)
		}
	}
	if got := field(t, r, "landing/fresh"); got.Value != "2 pending, oldest 1m" {
		t.Errorf("landing/fresh = %+v, want the oldest wait in the value", got)
	}
	if got := field(t, r, "landing/stuck"); !strings.Contains(got.Detail, "gt-stuck") || !strings.Contains(got.Detail, "32m") {
		t.Errorf("landing/stuck = %+v, want the bead and its wait in the detail", got)
	}
	if r.Landed == nil || *r.Landed != 3 {
		t.Errorf("Landed = %v, want 3", r.Landed)
	}

	f.landings = append(f.landings, RigLandings{Rig: "broken", Err: errors.New("unreadable")})
	r = Compute(context.Background(), inputs(f))
	if r.Landed != nil {
		t.Errorf("Landed = %d with one rig unknown, want nil", *r.Landed)
	}
	if got := field(t, r, "landing/broken"); got.Tag != Unknown {
		t.Errorf("landing/broken = %+v, want UNKNOWN", got)
	}
}

// gt-cpefw: the landing wait budget scales with the depth of the queue. The
// oldest of n waiting submissions may legitimately spend n passes in the
// pipeline, so a three-deep queue is not red until its oldest has waited
// three budgets; a single submission keeps the flat budget, and a depth below
// one never shrinks it.
func TestLandingWaitLimits(t *testing.T) {
	t.Parallel()
	base := Limits{Degraded: LandingStageBudget, Red: LandingWaitBudget}
	for _, tc := range []struct {
		name    string
		pending int
		want    Limits
	}{
		{"depth one is the flat budget", 1, base},
		{"depth three triples", 3, Limits{Degraded: 3 * LandingStageBudget, Red: 3 * LandingWaitBudget}},
		{"empty queue is depth one", 0, base},
		{"negative depth is depth one", -2, base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := LandingWaitLimits(base, tc.pending); got != tc.want {
				t.Errorf("LandingWaitLimits(%+v, %d) = %+v, want %+v", base, tc.pending, got, tc.want)
			}
		})
	}
}

// gt-cpefw: the landing field reads a healthy serial queue of three as green
// while the oldest has waited past one budget but not three, and red once the
// oldest is past three; the flat depth-one case still reds past one budget.
func TestLandingsScaleWithQueueDepth(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.landings = []RigLandings{
		// Three submissions 9 minutes into a loaded sequence: the oldest has
		// waited 20m, under three budgets. Healthy, not stuck.
		{Rig: "busy", Landed: 1, Pending: 3, Oldest: ago(20 * time.Minute), OldestBead: "gt-busy"},
		// Three waiting with nothing in flight and the oldest past three
		// budgets: the queue, not the gate, is the problem.
		{Rig: "hoarding", Landed: 1, Pending: 3, Oldest: ago(3*LandingWaitBudget + time.Minute), OldestBead: "gt-hoarding"},
		// One submission past one budget is still red.
		{Rig: "stale", Landed: 0, Pending: 1, Oldest: ago(LandingWaitBudget + time.Minute), OldestBead: "gt-stale"},
	}
	r := Compute(context.Background(), inputs(f))
	for key, want := range map[string]Verdict{"landing/busy": Green, "landing/hoarding": Red, "landing/stale": Red} {
		if got := field(t, r, key); got.Verdict != want {
			t.Errorf("%s = %+v, want %s", key, got, want)
		}
	}
	if got := field(t, r, "landing/hoarding"); !strings.Contains(got.Detail, "gt-hoarding") {
		t.Errorf("landing/hoarding = %+v, want the bead named in the detail", got)
	}
}

func TestAgeFields(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		set  func(*fake)
		key  string
		tag  Tag
		want Verdict
	}{
		"no escalation":        {set: func(f *fake) {}, key: "escalation", tag: Live, want: Green},
		"young escalation":     {set: func(f *fake) { f.escOpened, f.escOK = ago(2*time.Hour), true }, key: "escalation", tag: Live, want: Degraded},
		"old escalation":       {set: func(f *fake) { f.escOpened, f.escOK = ago(5*time.Hour), true }, key: "escalation", tag: Live, want: Red},
		"free slots":           {set: func(f *fake) {}, key: "slot", tag: Recorded, want: Green},
		"long slot holder":     {set: func(f *fake) { f.holders = []SlotHolder{{"a", ago(time.Minute)}, {"b", ago(40 * time.Minute)}} }, key: "slot", tag: Recorded, want: Degraded},
		"holder without start": {set: func(f *fake) { f.holders = []SlotHolder{{Name: "a"}} }, key: "slot", tag: Unknown, want: VerdictUnknown},
		"stale backup":         {set: func(f *fake) { f.backupAt = ago(40 * time.Hour) }, key: "backup", tag: Recorded, want: Degraded},
		"no backup":            {set: func(f *fake) { f.backupOK = false }, key: "backup", tag: Recorded, want: Red},
		"invalid config":       {set: func(f *fake) { f.configErr = errors.New("rigs.json: unknown key") }, key: "config", tag: Live, want: Red},
		"one needs human": {set: func(f *fake) {
			f.waits = []PersonWait{{Label: FieldNeedsHuman, Count: 1, Oldest: ago(time.Hour)}}
		}, key: "needs-human", tag: Live, want: Degraded},
		"needs human for a day": {set: func(f *fake) {
			f.waits = []PersonWait{{Label: FieldNeedsHuman, Count: 2, Oldest: ago(25 * time.Hour)}}
		}, key: "needs-human", tag: Live, want: Red},
		// gt-slmaz: a hold under a newer label is its own field, named by the
		// label, so the line and the pill say who must act.
		"an overseer hold": {set: func(f *fake) {
			f.waits = []PersonWait{{Label: FieldNeedsOverseer, Count: 1, Oldest: ago(time.Hour)}}
		}, key: "needs-overseer", tag: Live, want: Degraded},
		"an operator hold for a day": {set: func(f *fake) {
			f.waits = []PersonWait{{Label: FieldNeedsOperator, Count: 1, Oldest: ago(25 * time.Hour)}}
		}, key: "needs-operator", tag: Live, want: Red},
		"nothing waiting": {set: func(f *fake) {}, key: "needs-human", tag: Live, want: Green},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			tc.set(f)
			got := field(t, Compute(context.Background(), inputs(f)), tc.key)
			if got.Tag != tc.tag || got.Verdict != tc.want {
				t.Errorf("%s = %+v, want %s %s", tc.key, got, tc.tag, tc.want)
			}
			if got.Verdict != Green && got.Detail == "" {
				t.Errorf("%s is %s with no detail", tc.key, got.Verdict)
			}
		})
	}
}

// gt-l49x8: the detail names the person behind the label, so a hold for the
// overseer does not read as one waiting on the operator. The age suffix is
// unchanged.
func TestPersonWaitNamesWhoIsWaitedOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		label  string
		oldest time.Time
		want   string
	}{
		"overseer":        {label: FieldNeedsOverseer, want: "1 waiting for overseer"},
		"operator":        {label: FieldNeedsOperator, want: "1 waiting for operator"},
		"old human label": {label: FieldNeedsHuman, want: "1 waiting for operator"},
		"with an age":     {label: FieldNeedsOverseer, oldest: ago(2 * time.Hour), want: "1 waiting for overseer, oldest 2h"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.waits = []PersonWait{{Label: tc.label, Count: 1, Oldest: tc.oldest}}
			got := field(t, Compute(context.Background(), inputs(f)), tc.label)
			if got.Detail != tc.want {
				t.Errorf("%s detail = %q, want %q", tc.label, got.Detail, tc.want)
			}
		})
	}
}

// gt-4f8pc: a label outside the person set names itself rather than borrowing
// an operator. Compute only walks the known set, so personWait, the caller of
// waitedOn, is driven directly.
func TestPersonWaitNamesALabelOutsideTheSetItself(t *testing.T) {
	t.Parallel()
	got := personWait(PersonWait{Label: "needs-auditor", Count: 1}, Inputs{})
	if want := "1 waiting for needs-auditor"; got.Detail != want {
		t.Errorf("detail = %q, want %q", got.Detail, want)
	}
}

// gt-slmaz: every person label has a field, even when only one label holds
// beads, so a missing field can never read as nobody waiting.
func TestPersonFieldsAlwaysPresent(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.waits = []PersonWait{{Label: FieldNeedsOverseer, Count: 1, Oldest: ago(time.Hour)}}
	r := Compute(context.Background(), inputs(f))
	for _, key := range []string{"needs-overseer", "needs-operator", "needs-human"} {
		if got := field(t, r, key); got.Tag != Live {
			t.Errorf("%s = %+v, want a LIVE field", key, got)
		}
	}
	if got := field(t, r, "needs-human"); got.Verdict != Green || got.Value != "0" {
		t.Errorf("needs-human = %+v, want a green zero beside the overseer hold", got)
	}
}

// A failed person read does not say which label it failed on, so every person
// field is UNKNOWN rather than any one of them reading as nobody waiting.
func TestPersonFieldsUnknownOnFailedRead(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.waitErr = errors.New("bd list: connection refused")
	r := Compute(context.Background(), inputs(f))
	for _, key := range []string{"needs-overseer", "needs-operator", "needs-human"} {
		if got := field(t, r, key); got.Verdict != VerdictUnknown {
			t.Errorf("%s = %+v, want UNKNOWN", key, got)
		}
	}
}

// A needs-overseer hold younger than its grace period does not degrade the
// town: it reads green with the (new) marker, which the GREEN line still
// shows. A hold with no age, at or past the grace, under another label or
// with no grace configured reads as before.
func TestNewOverseerHoldDoesNotDegrade(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		wait     PersonWait
		settings string
		want     Verdict
		wantVal  string
		wantLine string
	}{
		"younger than the grace": {
			wait: PersonWait{Label: FieldNeedsOverseer, Count: 1, Oldest: ago(time.Minute)},
			want: Green, wantVal: "1(new)",
			wantLine: "GREEN tick 40s ago, 7 landed/24h, needs-overseer=1(new)",
		},
		"just younger than the grace": {
			wait: PersonWait{Label: FieldNeedsOverseer, Count: 1, Oldest: ago(10*time.Minute - time.Second)},
			want: Green, wantVal: "1(new)",
		},
		"at the grace": {
			wait: PersonWait{Label: FieldNeedsOverseer, Count: 1, Oldest: ago(10 * time.Minute)},
			want: Degraded, wantVal: "1",
		},
		"past the grace": {
			wait: PersonWait{Label: FieldNeedsOverseer, Count: 1, Oldest: ago(time.Hour)},
			want: Degraded, wantVal: "1",
		},
		"no age": {
			wait: PersonWait{Label: FieldNeedsOverseer, Count: 1},
			want: Degraded, wantVal: "1",
		},
		"an operator hold": {
			wait: PersonWait{Label: FieldNeedsOperator, Count: 1, Oldest: ago(time.Minute)},
			want: Degraded, wantVal: "1",
		},
		"no grace configured": {
			wait:     PersonWait{Label: FieldNeedsOverseer, Count: 1, Oldest: ago(time.Minute)},
			settings: `{"needs_overseer_grace":"0s"}`,
			want:     Degraded, wantVal: "1",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.waits = []PersonWait{tc.wait}
			in := inputs(f)
			if tc.settings != "" {
				var s Settings
				if err := json.Unmarshal([]byte(tc.settings), &s); err != nil {
					t.Fatal(err)
				}
				th, _, err := s.Resolve()
				if err != nil {
					t.Fatal(err)
				}
				in.Thresholds = th
			}
			r := Compute(context.Background(), in)
			got := field(t, r, tc.wait.Label)
			if got.Verdict != tc.want || got.Value != tc.wantVal {
				t.Errorf("%s = %s %q, want %s %q", tc.wait.Label, got.Verdict, got.Value, tc.want, tc.wantVal)
			}
			if tc.wantLine != "" {
				if line := Line(r, now.Add(40*time.Second), DefaultStaleAfter); line != tc.wantLine {
					t.Errorf("Line = %q, want %q", line, tc.wantLine)
				}
			}
		})
	}
}

// TestMains covers the per-rig main field: a recorded verdict is red or
// green, a rig with a post-landing check, no verdict and no landing record is
// NEW (green, not landed since it was added: gt-30ehe8), the same rig with a
// landing record is UNKNOWN (the check never ran), an unreadable record is
// UNKNOWN, and a rig with no check at all is n/a, so a misconfiguration is
// distinguishable from nothing to check.
func TestMains(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.mains = []RigMain{
		{Rig: "a", LastRun: "1111111111", LastGreen: "1111111111", LastGreenAt: ago(time.Hour), PostLand: PostLandCheck{Context: "ci / post-land"}},
		{Rig: "b", LastRun: "2222222222", LastGreen: "1111111111", LastGreenAt: ago(time.Hour), PostLand: PostLandCheck{Context: "ci / post-land"}},
		{Rig: "c", PostLand: PostLandCheck{Context: "ci / post-land"}},
		{Rig: "d", Err: errors.New("corrupt state")},
		{Rig: "no-check"},
		{Rig: "landed", Landed: true, PostLand: PostLandCheck{Context: "ci / post-land"}},
	}
	r := Compute(context.Background(), inputs(f))
	for key, want := range map[string]Verdict{
		"main/a": Green, "main/b": Red, "main/c": Green,
		"main/d": VerdictUnknown, "main/no-check": Green, "main/landed": VerdictUnknown,
	} {
		if got := field(t, r, key); got.Verdict != want {
			t.Errorf("%s = %+v, want %s", key, got, want)
		}
	}
	if got := field(t, r, "main/b"); got.Detail != "main red at 22222222" {
		t.Errorf("main/b detail = %q", got.Detail)
	}
	if got := field(t, r, "main/c"); got.Tag != New || got.Detail != "no post-landing verdict recorded yet" {
		t.Errorf("main/c = %+v, want a NEW field for the rig that has not landed", got)
	}
	if got := field(t, r, "main/landed"); got.Tag != Unknown || got.Detail != "landed, but no post-landing verdict recorded" {
		t.Errorf("main/landed = %+v, want UNKNOWN naming the landing with no recorded verdict", got)
	}
	if got := field(t, r, "main/no-check"); got.Tag != Recorded || got.Value != "n/a" || got.Detail != "no post_land_command configured" {
		t.Errorf("main/no-check = %+v, want a recorded n/a naming the missing command", got)
	}
	// A town whose only main is the n/a rig keeps its Health line green: an
	// n/a field is not a complaint the line carries.
	g := healthy()
	g.mains = []RigMain{{Rig: "no-check"}}
	if line := Line(Compute(context.Background(), inputs(g)), now, DefaultStaleAfter); !strings.HasPrefix(line, "GREEN") {
		t.Errorf("Line = %q, want green for a town whose only rig has no check", line)
	}
}

// With a status context configured the verdict is the recorded
// one: green, red naming the short sha, NEW when the context is configured but
// the rig has not landed yet, and UNKNOWN when it has landed with no verdict
// recorded.
func TestMainFieldWithAStatusContext(t *testing.T) {
	t.Parallel()
	f := healthy()
	check := PostLandCheck{Context: "ci / post-land"}
	f.mains = []RigMain{
		{Rig: "green", LastRun: "1111111111", LastGreen: "1111111111", LastGreenAt: ago(time.Hour), PostLand: check},
		{Rig: "red", LastRun: "2222222222", LastGreen: "1111111111", LastGreenAt: ago(time.Hour), PostLand: check},
		{Rig: "unrecorded", PostLand: check},
		{Rig: "landed-unrecorded", Landed: true, PostLand: check},
	}
	r := Compute(context.Background(), inputs(f))
	if got := field(t, r, "main/green"); got.Verdict != Green || got.Tag != Recorded {
		t.Errorf("main/green = %+v, want the recorded green verdict", got)
	}
	if got := field(t, r, "main/red"); got.Verdict != Red || got.Detail != "main red at 22222222" {
		t.Errorf("main/red = %+v, want red naming the short sha", got)
	}
	if got := field(t, r, "main/unrecorded"); got.Verdict != Green || got.Tag != New || got.Value != "no landing yet" {
		t.Errorf("main/unrecorded = %+v, want a green NEW field for a rig with no landing yet", got)
	}
	if got := field(t, r, "main/landed-unrecorded"); got.Verdict != VerdictUnknown || got.Tag != Unknown {
		t.Errorf("main/landed-unrecorded = %+v, want UNKNOWN: a landed rig with no verdict has a check that never ran", got)
	}
}

// A rig that has not recorded a verdict yet (no landing since it was added).
// Beside nine green
// rigs it must not make the town UNKNOWN or stop the readiness probe: the
// roll-up is GREEN, the field reads NEW, and Ready is true with no reason.
func TestNewRigLeavesTheTownGreenAndReady(t *testing.T) {
	t.Parallel()
	check := PostLandCheck{Context: "ci / post-land"}
	f := healthy()
	for i := range 9 {
		f.mains = append(f.mains, RigMain{Rig: fmt.Sprintf("rig%d", i), LastRun: "1111111111", LastGreen: "1111111111", LastGreenAt: ago(time.Hour), PostLand: check})
	}
	f.mains = append(f.mains, RigMain{Rig: "toolbox", PostLand: check})
	r := Compute(context.Background(), inputs(f))
	if r.Verdict != Green {
		t.Fatalf("report verdict = %s, want green with one NEW rig beside nine green ones", r.Verdict)
	}
	if got := field(t, r, "main/toolbox"); got.Tag != New || got.Verdict != Green {
		t.Errorf("main/toolbox = %+v, want a green NEW field", got)
	}
	if ok, reason := Ready(r, now, DefaultStaleAfter); !ok || reason != "" {
		t.Errorf("Ready = %v (%q), want ready with no reason", ok, reason)
	}
	if line := Line(r, now, DefaultStaleAfter); !strings.HasPrefix(line, "GREEN ") {
		t.Errorf("Line = %q, want a green line", line)
	}
}

// The other side of the NEW tag: a rig that has landed but recorded no
// post-land verdict reads UNKNOWN and is not ready. A configured check that
// never records a verdict must not read green forever, or its silence would
// mask the very thing the field is for.
func TestLandedRigWithNoPostLandVerdictIsUnknown(t *testing.T) {
	t.Parallel()
	check := PostLandCheck{Context: "ci / post-land"}
	f := healthy()
	for i := range 9 {
		f.mains = append(f.mains, RigMain{Rig: fmt.Sprintf("rig%d", i), LastRun: "1111111111", LastGreen: "1111111111", LastGreenAt: ago(time.Hour), PostLand: check})
	}
	f.mains = append(f.mains, RigMain{Rig: "toolbox", Landed: true, PostLand: check})
	r := Compute(context.Background(), inputs(f))
	if r.Verdict != VerdictUnknown {
		t.Fatalf("report verdict = %s, want unknown: a landed rig with no post-land verdict must not read green", r.Verdict)
	}
	if got := field(t, r, "main/toolbox"); got.Verdict != VerdictUnknown || got.Tag != Unknown || got.Detail != "landed, but no post-landing verdict recorded" {
		t.Errorf("main/toolbox = %+v, want UNKNOWN naming the unrun check", got)
	}
	if ok, reason := Ready(r, now, DefaultStaleAfter); ok || reason != "verdict is unknown" {
		t.Errorf("Ready = %v (%q), want not ready for the unknown main field", ok, reason)
	}
}

// A rig whose verdict record is unreadable, or whose green has no recorded
// time, is still UNKNOWN: the field says so and the town is not ready. Only a
// rig with no record at all is NEW.
func TestMainFieldUnreadableRecordStaysUnknown(t *testing.T) {
	t.Parallel()
	check := PostLandCheck{Context: "ci / post-land"}
	tests := []struct {
		name string
		main RigMain
	}{
		{"unreadable", RigMain{Rig: "toolbox", PostLand: check, Err: errors.New("corrupt verdict file")}},
		{"unreadable-with-a-run", RigMain{Rig: "toolbox", LastRun: "1111111111", PostLand: check, Err: errors.New("corrupt verdict file")}},
		{"untimed-green", RigMain{Rig: "toolbox", LastRun: "1111111111", LastGreen: "1111111111", PostLand: check}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.mains = []RigMain{tt.main}
			r := Compute(context.Background(), inputs(f))
			got := field(t, r, "main/toolbox")
			if got.Verdict != VerdictUnknown || got.Tag != Unknown {
				t.Errorf("main/toolbox = %+v, want an UNKNOWN field", got)
			}
			if r.Verdict != VerdictUnknown {
				t.Errorf("report verdict = %s, want unknown", r.Verdict)
			}
			if ok, reason := Ready(r, now, DefaultStaleAfter); ok || reason != "verdict is unknown" {
				t.Errorf("Ready = %v (%q), want not ready for an unknown verdict", ok, reason)
			}
		})
	}
}

// A rig whose command is exactly the interim placeholder `true` checks
// nothing, so a green recorded under it is not evidence about main: UNKNOWN
// with the placeholder named. With no command and no context a rig still
// reads n/a, and a context beside the placeholder decides.
func TestMainFieldPlaceholderCommandIsUnknown(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.mains = []RigMain{
		// The placeholder recorded its usual green: it is what every rig ran
		// while the container daemon had no toolchain.
		{Rig: "placeholder", LastRun: "1111111111", LastGreen: "1111111111", LastGreenAt: ago(time.Hour), PostLand: PostLandCheck{Command: "true"}},
		// Both settings: the context wins, so the placeholder text does not
		// make this rig check nothing.
		{Rig: "context-wins", LastRun: "1111111111", LastGreen: "1111111111", LastGreenAt: ago(time.Hour),
			PostLand: PostLandCheck{Command: "true", Context: "ci / post-land"}},
		{Rig: "no-check"},
	}
	r := Compute(context.Background(), inputs(f))
	got := field(t, r, "main/placeholder")
	if got.Verdict != VerdictUnknown || got.Detail != "post-land check is a placeholder" {
		t.Errorf("main/placeholder = %+v, want UNKNOWN naming the placeholder", got)
	}
	if got := field(t, r, "main/context-wins"); got.Verdict != Green {
		t.Errorf("main/context-wins = %+v, want green from the context that wins over the command", got)
	}
	if got := field(t, r, "main/no-check"); got.Tag != Recorded || got.Value != "n/a" {
		t.Errorf("main/no-check = %+v, want a recorded n/a", got)
	}
}

// A recorded green stays green however old it is: its verdict
// stands until a newer one moves LastRun.
// Past PostLandAgeShownAfter its age rides in the value. A red stands at any
// age, a rig that has landed with no verdict stays UNKNOWN, a rig that never
// landed is NEW, and a status green with no recorded time stays UNKNOWN
// because its age cannot be shown. A
// command-configured rig records its verdict synchronously, so its green is
// never aged.
func TestMainFieldRecordedGreenStaysGreen(t *testing.T) {
	t.Parallel()
	status := PostLandCheck{Context: "ci / post-land"}
	command := PostLandCheck{Command: "make test"}
	green := func(age time.Duration, check PostLandCheck) RigMain {
		return RigMain{Rig: "mango", LastRun: "1111111111", LastGreen: "1111111111", LastGreenAt: ago(age), PostLand: check}
	}
	tests := []struct {
		name        string
		main        RigMain
		wantVerdict Verdict
		wantValue   string
		wantDetail  string
	}{
		{"green-1h", green(time.Hour, status), Green, "green", ""},
		{"green-30h", green(30*time.Hour, status), Green, "green 30h", ""},
		{"green-10d", green(10*24*time.Hour, status), Green, "green 10d", ""},
		{"red-30h", RigMain{Rig: "mango", LastRun: "2222222222", LastGreen: "1111111111", LastGreenAt: ago(30 * time.Hour), PostLand: status}, Red, "red", "main red at 22222222"},
		{"never-landed", RigMain{Rig: "mango", PostLand: status}, Green, "no landing yet", "no post-landing verdict recorded yet"},
		{"landed-no-verdict", RigMain{Rig: "mango", Landed: true, PostLand: status}, VerdictUnknown, "?", "landed, but no post-landing verdict recorded"},
		{"untimed-green", RigMain{Rig: "mango", LastRun: "1111111111", LastGreen: "1111111111", PostLand: status}, VerdictUnknown, "?", "green verdict has no recorded time"},
		{"command-green-30h", green(30*time.Hour, command), Green, "green", ""},
		{"command-untimed", RigMain{Rig: "mango", LastRun: "1111111111", LastGreen: "1111111111", PostLand: command}, Green, "green", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.mains = []RigMain{tt.main}
			r := Compute(context.Background(), inputs(f))
			got := field(t, r, "main/mango")
			if got.Verdict != tt.wantVerdict || got.Value != tt.wantValue || got.Detail != tt.wantDetail {
				t.Errorf("main/mango = %+v, want verdict %s value %q detail %q", got, tt.wantVerdict, tt.wantValue, tt.wantDetail)
			}
		})
	}
}

// A post-land note rides in the main field's detail and leaves the status
// alone: the rig reads the same tag, verdict and value with the note as without
// it, and a rig with no note prints none.
func TestMainPostLandNote(t *testing.T) {
	t.Parallel()
	const note = "ci / post-land (push) is posted only for some pushes: post-land.yml posts it only for commits touching the filtered paths"
	status := PostLandCheck{Context: "ci / post-land (push)"}
	tests := []struct {
		name string
		main RigMain
	}{
		{"green-1h", RigMain{Rig: "mango", LastRun: "1111111111", LastGreen: "1111111111", LastGreenAt: ago(time.Hour), PostLand: status}},
		{"green-30h", RigMain{Rig: "mango", LastRun: "1111111111", LastGreen: "1111111111", LastGreenAt: ago(30 * time.Hour), PostLand: status}},
		{"red", RigMain{Rig: "mango", LastRun: "2222222222", LastGreen: "1111111111", LastGreenAt: ago(30 * time.Hour), PostLand: status}},
		{"never-landed", RigMain{Rig: "mango", PostLand: status}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bare := healthy()
			bare.mains = []RigMain{tt.main}
			want := field(t, Compute(context.Background(), inputs(bare)), "main/mango")

			noted := tt.main
			noted.PostLandNote = note
			withNote := healthy()
			withNote.mains = []RigMain{noted}
			got := field(t, Compute(context.Background(), inputs(withNote)), "main/mango")

			if got.Tag != want.Tag || got.Verdict != want.Verdict || got.Value != want.Value {
				t.Errorf("main/mango with a note = %+v, want the status without one, %+v", got, want)
			}
			wantDetail := note
			if want.Detail != "" {
				wantDetail = want.Detail + "; " + note
			}
			if got.Detail != wantDetail {
				t.Errorf("main/mango detail with a note = %q, want %q", got.Detail, wantDetail)
			}
			if strings.Contains(want.Detail, note) {
				t.Errorf("main/mango detail without a note = %q, want no note", want.Detail)
			}
		})
	}
}

// An aged green keeps the whole town green, and its age appears in gt status
// but not on the one line, which lists only non-green fields.
func TestAgedGreenKeepsTheLineGreen(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.mains = []RigMain{{Rig: "mango", LastRun: "1111111111", LastGreen: "1111111111", LastGreenAt: ago(30 * time.Hour), PostLand: PostLandCheck{Context: "ci / post-land"}}}
	r := Compute(context.Background(), inputs(f))
	if r.Verdict != Green {
		t.Fatalf("report verdict = %s, want green for an idle rig with a recorded green", r.Verdict)
	}
	if got := Line(r, now, DefaultStaleAfter); !strings.HasPrefix(got, "GREEN ") || strings.Contains(got, "main/") {
		t.Errorf("Line = %q, want a green line that does not list the idle rig", got)
	}
	if got := strings.Join(Lines(r, now, DefaultStaleAfter), "\n"); !strings.Contains(got, "green 30h") {
		t.Errorf("Lines = %q, want the idle rig's age in gt status", got)
	}
}

// The promote field answers, beside main/<rig>, whether the rig's GitHub main
// is keeping up: green with the lag when it is, DEGRADED when a promotion
// failed or a green candidate has waited past PromoteWait, RED when the two
// mains diverged, and UNKNOWN with a reason for the questions the record
// cannot answer.
func TestPromotions(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.promotions = []RigPromotion{
		{Rig: "current", LastPromoted: "aaaa1111", Green: "aaaa1111", GreenAt: ago(time.Hour)},
		{Rig: "behind", LastPromoted: "aaaa1111", Green: "bbbb2222", Behind: 3, GreenAt: ago(time.Minute)},
		{Rig: "waiting", LastPromoted: "aaaa1111", Green: "bbbb2222", Behind: 3, GreenAt: ago(DefaultPromoteWait - time.Minute)},
		{Rig: "failed", LastPromoted: "aaaa1111", Green: "bbbb2222", Behind: 3, GreenAt: ago(time.Hour), LastError: "pushing bbbb2222: rejected"},
		{Rig: "late", LastPromoted: "aaaa1111", Green: "bbbb2222", Behind: 3, GreenAt: ago(DefaultPromoteWait)},
		{Rig: "diverged", LastPromoted: "aaaa1111", Green: "bbbb2222", Diverged: true, DivergedTip: "cccc3333"},
		// A target nobody ever promoted to can still be diverged: the first
		// attempt found a main this rig's history does not contain.
		{Rig: "diverged-first", Green: "bbbb2222", Diverged: true, DivergedTip: "cccc3333"},
		{Rig: "untimed", LastPromoted: "aaaa1111", Green: "bbbb2222", Behind: 3},
		{Rig: "never", Green: "bbbb2222", GreenAt: ago(time.Hour)},
		{Rig: "unreadable", Err: errors.New("corrupt state")},
	}
	r := Compute(context.Background(), inputs(f))
	for key, want := range map[string]Verdict{
		"promote/current":        Green,
		"promote/behind":         Green,
		"promote/waiting":        Green,
		"promote/failed":         Degraded,
		"promote/late":           Degraded,
		"promote/diverged":       Red,
		"promote/diverged-first": Red,
		"promote/untimed":        VerdictUnknown,
		"promote/never":          Green,
		"promote/unreadable":     VerdictUnknown,
	} {
		got := field(t, r, key)
		if got.Verdict != want {
			t.Errorf("%s = %+v, want %s", key, got, want)
		}
		if got.Value != "0 behind" && got.Value != "3 behind" && got.Value != "never promoted" && want != Red && want != VerdictUnknown {
			t.Errorf("%s value = %q, want the lag", key, got.Value)
		}
		if want != Green && got.Detail == "" {
			t.Errorf("%s is %s with no detail", key, got.Verdict)
		}
	}
	if got := field(t, r, "promote/behind"); got.Value != "3 behind" {
		t.Errorf("promote/behind = %+v, want the 3 commits of lag", got)
	}
	if got := field(t, r, "promote/current"); got.Value != "0 behind" {
		t.Errorf("promote/current = %+v, want no lag", got)
	}
	if got := field(t, r, "promote/diverged"); got.Value != "diverged" || !strings.Contains(got.Detail, "cccc3333") {
		t.Errorf("promote/diverged = %+v, want the diverged value and the commit GitHub is at", got)
	}
	if got := field(t, r, "promote/late"); !strings.Contains(got.Detail, "unpromoted for 6h") {
		t.Errorf("promote/late detail = %q, want the wait", got.Detail)
	}
}

// A release-driven rig's GitHub main advances only when a prod-proven release
// is published, so a green candidate that waits is by design, not a stuck
// promotion. Every failure the record carries still reads as it
// did, so awaiting is never how a failed promotion is read.
func TestPromoteAwaitingRelease(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.promotions = []RigPromotion{
		{Rig: "awaiting", LastPromoted: "aaaa1111", Green: "bbbb2222", Behind: 3, GreenAt: ago(DefaultPromoteWait), ReleaseDriven: true},
		{Rig: "untimed", LastPromoted: "aaaa1111", Green: "bbbb2222", Behind: 3, ReleaseDriven: true},
		{Rig: "at-green", LastPromoted: "aaaa1111", Green: "aaaa1111", ReleaseDriven: true},
		{Rig: "failed", LastPromoted: "aaaa1111", Green: "bbbb2222", Behind: 3, GreenAt: ago(DefaultPromoteWait), ReleaseDriven: true, LastError: "pushing bbbb2222: rejected"},
		{Rig: "diverged", LastPromoted: "aaaa1111", Green: "bbbb2222", ReleaseDriven: true, Diverged: true, DivergedTip: "cccc3333"},
		{Rig: "never", Green: "bbbb2222", GreenAt: ago(time.Hour), ReleaseDriven: true},
		{Rig: "unreadable", ReleaseDriven: true, Err: errors.New("corrupt state")},
		// The same candidate on a rig the green verdict promotes still waits
		// out PromoteWait.
		{Rig: "not-release-driven", LastPromoted: "aaaa1111", Green: "bbbb2222", Behind: 3, GreenAt: ago(DefaultPromoteWait)},
	}
	r := Compute(context.Background(), inputs(f))
	for key, want := range map[string]Verdict{
		"promote/awaiting":           Green,
		"promote/untimed":            Green,
		"promote/at-green":           Green,
		"promote/failed":             Degraded,
		"promote/diverged":           Red,
		"promote/never":              Green,
		"promote/unreadable":         VerdictUnknown,
		"promote/not-release-driven": Degraded,
	} {
		if got := field(t, r, key); got.Verdict != want {
			t.Errorf("%s = %+v, want %s", key, got, want)
		}
	}
	for _, key := range []string{"promote/awaiting", "promote/untimed"} {
		if got := field(t, r, key); got.Value != "3 behind" || got.Detail != "awaiting the next release" {
			t.Errorf("%s = %+v, want `3 behind` and the awaiting detail", key, got)
		}
	}
	if got := field(t, r, "promote/at-green"); got.Value != "0 behind" || got.Detail != "" {
		t.Errorf("promote/at-green = %+v, want no lag and no detail", got)
	}
	if got := field(t, r, "promote/failed"); got.Detail != "pushing bbbb2222: rejected" {
		t.Errorf("promote/failed detail = %q, want the recorded error", got.Detail)
	}
	if got := field(t, r, "promote/never"); got.Tag != New || got.Value != "never promoted" || got.Detail != "awaiting the first release" {
		t.Errorf("promote/never = %+v, want a NEW never-promoted field awaiting the first release", got)
	}
	if got := field(t, r, "promote/not-release-driven"); !strings.Contains(got.Detail, "unpromoted for 6h") {
		t.Errorf("promote/not-release-driven detail = %q, want the wait", got.Detail)
	}
}

// firstPromotionReport is a town whose only promoting rig is p.
func firstPromotionReport(p RigPromotion) Report {
	f := healthy()
	f.promotions = []RigPromotion{p}
	return Compute(context.Background(), inputs(f))
}

// No green commit yet: the first promotion is pending, NEW and green.
func TestPromoteFirstPromotionNoGreenIsNew(t *testing.T) {
	t.Parallel()
	got := field(t, firstPromotionReport(RigPromotion{Rig: "first"}), "promote/first")
	if got.Verdict != Green || got.Tag != New || got.Value != "never promoted" || got.Detail != "awaiting the first green verdict" {
		t.Errorf("promote/first = %+v, want a NEW green never-promoted field awaiting the first green verdict", got)
	}
}

// A fresh green candidate nobody has promoted yet is a pending first promotion.
func TestPromoteFirstPromotionFreshGreenIsNew(t *testing.T) {
	t.Parallel()
	got := field(t, firstPromotionReport(RigPromotion{Rig: "first", Green: "bbbb2222", GreenAt: ago(time.Hour)}), "promote/first")
	if got.Verdict != Green || got.Tag != New || got.Value != "never promoted" || got.Detail != "awaiting the first promotion" {
		t.Errorf("promote/first = %+v, want a NEW green never-promoted field awaiting the first promotion", got)
	}
}

// A release-driven first candidate awaits the first release, never the wait.
func TestPromoteFirstPromotionReleaseDrivenIsNew(t *testing.T) {
	t.Parallel()
	p := RigPromotion{Rig: "first", Green: "bbbb2222", GreenAt: ago(DefaultPromoteWait), ReleaseDriven: true}
	got := field(t, firstPromotionReport(p), "promote/first")
	if got.Verdict != Green || got.Tag != New || got.Value != "never promoted" || got.Detail != "awaiting the first release" {
		t.Errorf("promote/first = %+v, want a NEW green never-promoted field awaiting the first release", got)
	}
}

// Ready accepts a report whose promote field is a pending first promotion.
func TestPromoteFirstPromotionReadyAcceptsIt(t *testing.T) {
	t.Parallel()
	r := firstPromotionReport(RigPromotion{Rig: "first", Green: "bbbb2222", GreenAt: ago(time.Hour)})
	if ok, reason := Ready(r, now, DefaultStaleAfter); !ok {
		t.Errorf("Ready = false (%s), want a pending first promotion to be ready", reason)
	}
}

// A first candidate past PromoteWait degrades, and the detail names the wait.
func TestPromoteFirstPromotionWaitedDegrades(t *testing.T) {
	t.Parallel()
	got := field(t, firstPromotionReport(RigPromotion{Rig: "first", Green: "bbbb2222", GreenAt: ago(DefaultPromoteWait)}), "promote/first")
	if got.Verdict != Degraded || got.Tag != Recorded || got.Detail != "green bbbb2222 unpromoted for 6h; never promoted" {
		t.Errorf("promote/first = %+v, want DEGRADED RECORDED naming the 6h wait and never promoted", got)
	}
}

// A divergence is judged before the first promotion question, so it stays RED.
func TestPromoteFirstPromotionDivergedStaysRed(t *testing.T) {
	t.Parallel()
	p := RigPromotion{Rig: "first", Green: "bbbb2222", GreenAt: ago(time.Hour), Diverged: true, DivergedTip: "cccc3333"}
	if got := field(t, firstPromotionReport(p), "promote/first"); got.Verdict != Red {
		t.Errorf("promote/first = %+v, want RED", got)
	}
}

// A failed read of the promotion record stays UNKNOWN, not a pending promotion.
func TestPromoteFirstPromotionReadErrorStaysUnknown(t *testing.T) {
	t.Parallel()
	p := RigPromotion{Rig: "first", Green: "bbbb2222", GreenAt: ago(time.Hour), Err: errors.New("corrupt state")}
	if got := field(t, firstPromotionReport(p), "promote/first"); got.Verdict != VerdictUnknown {
		t.Errorf("promote/first = %+v, want UNKNOWN", got)
	}
}

// A rig that has promoted but has no green commit is still UNKNOWN.
func TestPromoteFirstPromotionPromotedNoGreenStaysUnknown(t *testing.T) {
	t.Parallel()
	got := field(t, firstPromotionReport(RigPromotion{Rig: "first", LastPromoted: "aaaa1111"}), "promote/first")
	if got.Verdict != VerdictUnknown || got.Detail != "no green verdict recorded" {
		t.Errorf("promote/first = %+v, want UNKNOWN with no green verdict recorded", got)
	}
}

// No verdict time means the wait cannot be judged: UNKNOWN.
func TestPromoteFirstPromotionNoVerdictTimeStaysUnknown(t *testing.T) {
	t.Parallel()
	got := field(t, firstPromotionReport(RigPromotion{Rig: "first", Green: "bbbb2222"}), "promote/first")
	if got.Verdict != VerdictUnknown || !strings.Contains(got.Detail, "no verdict time") {
		t.Errorf("promote/first = %+v, want UNKNOWN for the missing verdict time", got)
	}
}

// A rig that promotes nothing is not listed at all, so a town with no
// promotion grows no field.
func TestPromotionsWithoutARig(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.promotions = nil
	r := Compute(context.Background(), inputs(f))
	for _, fl := range r.Fields {
		if fl.Name == FieldPromote {
			t.Errorf("promote field for a town that promotes nothing: %+v", fl)
		}
	}
	if r.Verdict != Green {
		t.Errorf("verdict = %s, want green", r.Verdict)
	}
}

func TestSeats(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.seats = []Seat{
		{Rig: "gt", Name: "polecat/quiet", Run: true, Sampled: ago(time.Minute), Changed: ago(10 * time.Minute)},
		{Rig: "gt", Name: "polecat/stalled", Run: true, Sampled: ago(time.Minute), Changed: ago(45 * time.Minute)},
		{Rig: "gt", Name: "polecat/dead", Run: true, Sampled: ago(time.Minute), DeadSamples: 2},
		// One dead sample is not a death: the patrol waits for the second,
		// so the seat is still judged on its quiet time.
		{Rig: "gt", Name: "polecat/one-sample", Run: true, Sampled: ago(time.Minute), DeadSamples: 1},
		{Rig: "gt", Name: "polecat/stale", Run: true, Sampled: ago(time.Hour), Changed: ago(time.Hour)},
		{Rig: "gt", Name: "polecat/unsampled", Run: true},
		{Rig: "gt", Name: "polecat/frozen", Frozen: true},
		{Rig: "gt", Name: "polecat/parked"},
	}
	r := Compute(context.Background(), inputs(f))
	for key, want := range map[string]Verdict{
		"seat/gt:polecat/quiet":      Green,
		"seat/gt:polecat/stalled":    Degraded,
		"seat/gt:polecat/dead":       Degraded,
		"seat/gt:polecat/one-sample": Green,
		"seat/gt:polecat/stale":      VerdictUnknown,
		"seat/gt:polecat/unsampled":  VerdictUnknown,
		"seat/gt:polecat/frozen":     Red,
	} {
		if got := field(t, r, key); got.Verdict != want {
			t.Errorf("%s = %+v, want %s", key, got, want)
		}
	}
	for _, fl := range r.Fields {
		if fl.Subject == "polecat/parked" {
			t.Errorf("parked seat listed: %+v", fl)
		}
	}
}

// The health line reports a seat dead at the patrol's configured dead-sample
// count, so an operator who lowers dead_samples to 1 sees the same single
// sample confirm a death that the patrol acts on.
func TestSeatsFollowTheConfiguredDeadThreshold(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.seats = []Seat{{Rig: "gt", Name: "polecat/once", Run: true, Sampled: ago(time.Minute), DeadSamples: 1}}
	in := inputs(f)
	in.Thresholds.DeadSamples = 1
	r := Compute(context.Background(), in)
	if got := field(t, r, "seat/gt:polecat/once"); got.Value != "dead" {
		t.Errorf("seat field = %+v, want dead at the configured threshold of one", got)
	}
}

// seeded is a dispatcher tick that saw ready work, a free seat, and slung it.
func seeded(at time.Time, dispatched int) DispatchTick {
	return DispatchTick{At: at, Candidates: 3, Seats: []DispatchSeat{{Live: 1, Cap: 2}}, Dispatched: dispatched}
}

// The dispatch field is the operator's answer to "is anything filling the free
// seats": a dispatcher the town runs with no hold is red when it is off and
// red when every tick in the window had work and a seat, dispatched none and
// declined none, and quiet when the hold is deliberate or the town has
// nothing to fill. A tick that turned candidates away on purpose, a roster
// nobody can read and a daemon too young to have ticked each read their own
// way rather than as a stall or a healthy town.
func TestDispatch(t *testing.T) {
	t.Parallel()
	idle := DispatchTick{At: ago(2 * time.Minute), Candidates: 0, Seats: []DispatchSeat{{Live: 0, Cap: 2}}}
	full := DispatchTick{At: ago(2 * time.Minute), Candidates: 3, Seats: []DispatchSeat{{Live: 2, Cap: 2}}}
	// declined is a tick that saw work and a free seat and turned every
	// candidate away by one deliberate route.
	declined := func(at time.Time, refused, planning, skipped, failed int) DispatchTick {
		return DispatchTick{At: at, Candidates: 3, Seats: []DispatchSeat{{Live: 1, Cap: 2}},
			Refused: refused, Planning: planning, Skipped: skipped, Failed: failed}
	}
	for _, tc := range []struct {
		name     string
		rec      DispatchRecord
		started  time.Time
		tag      Tag
		verdict  Verdict
		value    string
		detail   string
		linePart string
	}{
		{"off", DispatchRecord{}, ago(time.Hour), Recorded, Red, "off", "spec_dispatch is off", "dispatch=off[R]"},
		{
			"stalled",
			DispatchRecord{Active: true, Ticks: []DispatchTick{seeded(ago(6*time.Minute), 0), seeded(ago(2*time.Minute), 0)}},
			ago(time.Hour), Recorded, Red, "stalled", "none dispatched", "dispatch=stalled[R]",
		},
		{
			"a tick that failed to sling is a stall",
			DispatchRecord{Active: true, Ticks: []DispatchTick{declined(ago(2*time.Minute), 0, 0, 0, 1)}},
			ago(time.Hour), Recorded, Red, "stalled", "none dispatched", "dispatch=stalled[R]",
		},
		{
			"held",
			DispatchRecord{Hold: "operator dispatch hold present (/town/seat-refill.hold); remove it to resume"},
			ago(time.Hour), Recorded, Green, "held", "operator dispatch hold present", "",
		},
		{"idle for want of candidates", DispatchRecord{Active: true, Ticks: []DispatchTick{idle}}, ago(time.Hour), Recorded, Green, "idle", "no candidates", ""},
		{"full roster", DispatchRecord{Active: true, Ticks: []DispatchTick{full}}, ago(time.Hour), Recorded, Green, "full", "every seat at its cap", ""},
		{"a dispatch in the window is not a stall", DispatchRecord{Active: true, Ticks: []DispatchTick{seeded(ago(6*time.Minute), 0), seeded(ago(2*time.Minute), 1)}}, ago(time.Hour), Recorded, Green, "ok", "", ""},
		{"a tick with nothing to do is not a stall", DispatchRecord{Active: true, Ticks: []DispatchTick{seeded(ago(6*time.Minute), 0), idle}}, ago(time.Hour), Recorded, Green, "idle", "no candidates", ""},
		{"a full roster is not a stall", DispatchRecord{Active: true, Ticks: []DispatchTick{seeded(ago(6*time.Minute), 0), full}}, ago(time.Hour), Recorded, Green, "full", "every seat at its cap", ""},
		{
			"a tick that refused every candidate is not a stall",
			DispatchRecord{Active: true, Ticks: []DispatchTick{declined(ago(2*time.Minute), 3, 0, 0, 0)}},
			ago(time.Hour), Recorded, Green, "ok", "", "",
		},
		{
			"a tick that sent every candidate to planning is not a stall",
			DispatchRecord{Active: true, Ticks: []DispatchTick{declined(ago(2*time.Minute), 0, 3, 0, 0)}},
			ago(time.Hour), Recorded, Green, "ok", "", "",
		},
		{
			"a tick that skipped every candidate is not a stall",
			DispatchRecord{Active: true, Ticks: []DispatchTick{declined(ago(2*time.Minute), 0, 0, 3, 0)}},
			ago(time.Hour), Recorded, Green, "ok", "", "",
		},
		{"a hold outranks a stalled dispatcher", DispatchRecord{Active: true, Hold: "town ESTOP active", Ticks: []DispatchTick{seeded(ago(2*time.Minute), 0)}}, ago(time.Hour), Recorded, Green, "held", "", ""},
		{
			"a daemon younger than the window has not ticked yet",
			DispatchRecord{Active: true},
			ago(2 * time.Minute), Recorded, Green, "no ticks", "younger than that", "",
		},
		{
			"ticks older than the window are not judged",
			DispatchRecord{Active: true, Ticks: []DispatchTick{seeded(ago(11*time.Minute), 0)}},
			ago(2 * time.Minute), Recorded, Green, "no ticks", "younger than that", "",
		},
		{
			"an old daemon with no tick is silent",
			DispatchRecord{Active: true},
			ago(30 * time.Minute), Recorded, Red, "silent", "no tick in the last 10m", "dispatch=silent[R]",
		},
		{
			"an unknown daemon start is unknown",
			DispatchRecord{Active: true},
			time.Time{}, Unknown, VerdictUnknown, "?", "start time is unknown", "dispatch[?]",
		},
		{
			"an unreadable roster is unknown, never a full town",
			DispatchRecord{Active: true, Ticks: []DispatchTick{{At: ago(2 * time.Minute), Candidates: 3, RosterUnreadable: true}}},
			ago(time.Hour), Unknown, VerdictUnknown, "?", "could not read", "dispatch[?]",
		},
		{
			// A parked ticker records no tick, so without the reason the field
			// reads the same as a dispatcher that stopped ticking by inaction.
			"a parked dispatcher names what stopped it instead of reading as silent",
			DispatchRecord{Active: true, Parked: "the seat settings could not be read: daemon.json: unexpected end of JSON input"},
			ago(30 * time.Minute), Recorded, Red, "parked", "daemon.json", "dispatch=parked[R]",
		},
		{
			"a parked dispatcher is parked with ticks already in the window",
			DispatchRecord{Active: true, Parked: "the seat settings could not be read: x", Ticks: []DispatchTick{idle}},
			ago(time.Hour), Recorded, Red, "parked", "could not be read", "dispatch=parked[R]",
		},
		{
			"parked does not outrank off: a dispatcher the operator turned off is off",
			DispatchRecord{Parked: "the seat settings could not be read: x"},
			ago(time.Hour), Recorded, Red, "off", "spec_dispatch is off", "dispatch=off[R]",
		},
		{
			"a working dispatcher holding beads out of the queue is degraded, not green",
			DispatchRecord{Active: true, Ticks: []DispatchTick{{At: ago(2 * time.Minute), Candidates: 3, Seats: []DispatchSeat{{Live: 1, Cap: 2}}, Dispatched: 1, LabeledFailed: 2}}},
			ago(time.Hour), Recorded, Degraded, "ok (2 failed)", "labeled spec-dispatch-failed", "dispatch=ok_(2_failed)[R]",
		},
		{
			"a held dispatcher still surfaces the beads it left labeled",
			DispatchRecord{Hold: "town ESTOP active", Ticks: []DispatchTick{{At: ago(2 * time.Minute), Candidates: 3, Seats: []DispatchSeat{{Live: 1, Cap: 2}}, LabeledFailed: 1}}},
			ago(time.Hour), Recorded, Degraded, "held (1 failed)", "labeled spec-dispatch-failed", "dispatch=held_(1_failed)[R]",
		},
		{
			"the count reads on an off dispatcher too: the beads are stuck whether or not the ticker runs",
			DispatchRecord{Active: false, Ticks: []DispatchTick{{At: ago(2 * time.Minute), Candidates: 3, LabeledFailed: 2}}},
			ago(time.Hour), Recorded, Red, "off (2 failed)", "labeled spec-dispatch-failed", "dispatch=off_(2_failed)[R]",
		},
		{
			"the count reads on a stalled dispatcher: a stall does not hide the beads already stuck",
			DispatchRecord{Active: true, Ticks: []DispatchTick{{At: ago(2 * time.Minute), Candidates: 2, Seats: []DispatchSeat{{Live: 1, Cap: 2}}, LabeledFailed: 1}}},
			ago(time.Hour), Recorded, Red, "stalled (1 failed)", "labeled spec-dispatch-failed", "dispatch=stalled_(1_failed)[R]",
		},
		{
			// "silent" means no tick inside the window, and the count comes
			// from the newest tick inside it, so the two cannot combine: a
			// silent field carries no count, and the detail is the only place
			// a stale count could hide — which failedLabelCount refuses to do.
			"a silent dispatcher carries no count: there is no tick in the window to count from",
			DispatchRecord{Active: true, Ticks: []DispatchTick{{At: ago(11 * time.Minute), Candidates: 3, LabeledFailed: 4}}},
			ago(30 * time.Minute), Recorded, Red, "silent", "no tick in the last 10m", "dispatch=silent[R]",
		},
		{
			"an unknown dispatch field keeps its '?' and carries the count in the detail",
			DispatchRecord{Active: true, Ticks: []DispatchTick{{At: ago(2 * time.Minute), Candidates: 3, RosterUnreadable: true, LabeledFailed: 2}}},
			ago(time.Hour), Unknown, VerdictUnknown, "?", "labeled spec-dispatch-failed", "dispatch[?]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := healthy()
			f.dispatch = tc.rec
			f.started = tc.started
			r := Compute(context.Background(), inputs(f))
			got := field(t, r, "dispatch")
			if got.Verdict != tc.verdict || got.Value != tc.value || got.Tag != tc.tag {
				t.Errorf("dispatch = %+v, want %s %q %s", got, tc.verdict, tc.value, tc.tag)
			}
			if !strings.Contains(got.Detail, tc.detail) {
				t.Errorf("dispatch detail = %q, want it to carry %q", got.Detail, tc.detail)
			}
			if tc.linePart == "" {
				if line := Line(r, now, DefaultStaleAfter); strings.Contains(line, "dispatch=") {
					t.Errorf("the line reports an unremarkable dispatcher: %q", line)
				}
				return
			}
			if line := Line(r, now, DefaultStaleAfter); !strings.Contains(line, tc.linePart) {
				t.Errorf("line = %q, want it to carry %q", line, tc.linePart)
			}
		})
	}
}

// The labeled-failed count is the newest tick's, so a label the operator
// cleared comes off the line on the next tick and a count from a tick outside
// the window is not carried forward.
func TestDispatchLabeledFailedCountIsTheNewestTicks(t *testing.T) {
	t.Parallel()
	tick := func(at time.Time, labeled int) DispatchTick {
		return DispatchTick{At: at, Candidates: 3, Seats: []DispatchSeat{{Live: 1, Cap: 2}}, Dispatched: 1, LabeledFailed: labeled}
	}

	f := healthy()
	f.dispatch = DispatchRecord{Active: true, Ticks: []DispatchTick{tick(ago(6*time.Minute), 3), tick(ago(2*time.Minute), 0)}}
	if got := field(t, Compute(context.Background(), inputs(f)), "dispatch"); got.Verdict != Green || got.Value != "ok" {
		t.Errorf("dispatch = %+v, want green ok: the newest tick found none left labeled", got)
	}

	f = healthy()
	f.dispatch = DispatchRecord{Active: true, Ticks: []DispatchTick{tick(ago(11*time.Minute), 3)}}
	if got := field(t, Compute(context.Background(), inputs(f)), "dispatch"); got.Value != "silent" {
		t.Errorf("dispatch = %+v, want silent: a count from outside the window is not carried forward", got)
	}
}

// The host field is the line gt status shows beside the load average, so it
// carries the CPU idle and Dolt core readings the load average cannot.
func TestHostFieldShowsTheReadingsBesideTheLoad(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		load  HostLoad
		value string
	}{
		"the load average comes last": {
			load:  HostLoad{Average: 30, Cores: 24, CPUIdle: float64Ptr(47), DoltCores: float64Ptr(0.384)},
			value: "47% cpu idle · 0.4 dolt cores · load 30 on 24 cores",
		},
		"a host that reported no idle reading keeps the load alone": {
			load:  HostLoad{Average: 30, Cores: 24},
			value: "load 30 on 24 cores",
		},
		"a Dolt reading is named without a load": {
			load:  HostLoad{DoltCores: float64Ptr(2.5)},
			value: "2.5 dolt cores",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.load = tc.load
			got := field(t, Compute(context.Background(), inputs(f)), "host")
			if got.Tag != Live || got.Verdict != Green || got.Value != tc.value {
				t.Errorf("host = %+v, want LIVE green %q", got, tc.value)
			}
		})
	}
}

// A host that reported nothing has no field at all, and the town keeps the
// verdict its other fields reached. An UNKNOWN outranks red, so a field for a
// reading this town could not take would report the whole town unknown
// whenever the probe's answer was the thing worth knowing.
func TestHostThatReportedNothingLeavesTheTownVerdict(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		load    HostLoad
		loadErr error
	}{
		"the host answered none of its probes": {load: HostLoad{}},
		"the host could not be read":           {loadErr: errors.New("sysctl: not found")},
		"no load source is wired":              {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.load, f.loadErr = tc.load, tc.loadErr
			in := inputs(f)
			if name == "no load source is wired" {
				in.Load = nil
			}
			// The exec probe reddens so the town has a verdict the host
			// field could overwrite.
			f.execTax = 79 * time.Millisecond

			r := Compute(context.Background(), in)
			for _, got := range r.Fields {
				if got.Key() == FieldHost {
					t.Fatalf("a host with no reading still claimed a %s field: %+v", FieldHost, got)
				}
			}
			if r.Verdict != Red {
				t.Errorf("town verdict = %s, want the exec-tax field's red", r.Verdict)
			}
		})
	}
}

// The host read runs under the caller's context, not a fresh one: a read that
// samples top for a second must be cancelled by the computation's deadline
// rather than hold the health computation past it.
func TestHostReadRunsUnderTheComputationsContext(t *testing.T) {
	t.Parallel()
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "compute")
	f := healthy()

	Compute(ctx, inputs(f))

	if f.loadCtx == nil || f.loadCtx.Value(key{}) != "compute" {
		t.Errorf("host read ran under %v, want the context Compute was given", f.loadCtx)
	}
}

func float64Ptr(v float64) *float64 { return &v }

func TestShort(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{
		-time.Second:                   "0s",
		850 * time.Millisecond:         "850ms",
		42 * time.Second:               "42s",
		7*time.Minute + 59*time.Second: "7m",
		3 * time.Hour:                  "3h",
		47 * time.Hour:                 "47h",
		72 * time.Hour:                 "3d",
	} {
		if got := Short(d); got != want {
			t.Errorf("Short(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestComputePassesUnknown: PassesUnknown makes the report read the landing
// passes as unknown; the zero value keeps them known, with no pass in flight
// and with some.
func TestComputePassesUnknown(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		passesUnknown bool
		passes        int
		wantKnown     bool
		wantPasses    int
	}{
		{"unknown with no pass in flight", true, 0, false, 0},
		{"known zero by default", false, 0, true, 0},
		{"known three by default", false, 3, true, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in := inputs(healthy())
			in.PassesUnknown = tt.passesUnknown
			in.LandingPasses = tt.passes
			r := Compute(context.Background(), in)
			if r.PassesKnown != tt.wantKnown || r.LandingPasses != tt.wantPasses {
				t.Errorf("passes %d known %v, want %d known %v", r.LandingPasses, r.PassesKnown, tt.wantPasses, tt.wantKnown)
			}
		})
	}
}
