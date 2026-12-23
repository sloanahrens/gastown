package daemon

import (
	"bytes"
	"log"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// TestReconcilerWiringTickerUsesTheInterval: newReconcilerTicker asks its seam
// for one ticker at the interval the patrol config names, and returns the
// seam's channel, that same interval, and its stop func (gt-n9gpxa, gt-1l4szw).
func TestReconcilerWiringTickerUsesTheInterval(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		patrol *DaemonPatrolConfig
		want   time.Duration
	}{
		{"no config reads the default interval", nil, config.DefaultReconcilerInterval},
		{
			"the configured interval is used",
			&DaemonPatrolConfig{Patrols: &PatrolsConfig{
				Reconciler: &config.ReconcilerConfig{Interval: "10m"},
			}},
			10 * time.Minute,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ticks := make(chan time.Time)
			stops := 0
			var asked []time.Duration
			d := &Daemon{patrolConfig: tt.patrol}
			d.reconcilerTickerFn = func(interval time.Duration) (<-chan time.Time, func()) {
				asked = append(asked, interval)
				return ticks, func() { stops++ }
			}

			channel, interval, stop := d.newReconcilerTicker()

			if channel != ticks {
				t.Errorf("newReconcilerTicker returned %v, want the seam's channel", channel)
			}
			if len(asked) != 1 {
				t.Fatalf("the seam was asked for a ticker %d times, want one", len(asked))
			}
			if asked[0] != tt.want {
				t.Errorf("the seam was asked for %v, want %v", asked[0], tt.want)
			}
			if interval != asked[0] {
				t.Errorf("newReconcilerTicker returned interval %v, want the %v the seam was asked for", interval, asked[0])
			}
			if stop == nil {
				t.Fatal("newReconcilerTicker returned no stop func")
			}
			stop()
			if stops != 1 {
				t.Errorf("the stop func ran %d times, want the ticker stopped once", stops)
			}
		})
	}
}

// TestReconcilerWiringTickerWithoutASeam: with no seam the ticker is a real one,
// so the caller always gets a channel and a stop func to release it (gt-n9gpxa).
func TestReconcilerWiringTickerWithoutASeam(t *testing.T) {
	t.Parallel()

	d := &Daemon{logger: discardLogger, patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		Reconciler: &config.ReconcilerConfig{Enabled: true},
	}}}
	channel, _, stop := d.newReconcilerTicker()
	if channel == nil || stop == nil {
		t.Fatal("newReconcilerTicker with no seam returned no ticker")
	}
	stop()
}

// TestIsPatrolEnabledReconciler: the reconciler is opt-in, so a nil config, an
// absent block and a disabled block all leave the patrol off, and only
// enabled: true turns it on (gt-ferh81). Dropping the reconciler case from
// IsPatrolEnabled turns the first three rows red.
func TestIsPatrolEnabledReconciler(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  *DaemonPatrolConfig
		want bool
	}{
		{"a nil config leaves the patrol off", nil, false},
		{"an absent block leaves the patrol off", &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}, false},
		{"a block with enabled false leaves the patrol off", &DaemonPatrolConfig{Patrols: &PatrolsConfig{Reconciler: &config.ReconcilerConfig{Enabled: false}}}, false},
		{"a block with enabled true turns the patrol on", &DaemonPatrolConfig{Patrols: &PatrolsConfig{Reconciler: &config.ReconcilerConfig{Enabled: true}}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsPatrolEnabled(tt.cfg, "reconciler"); got != tt.want {
				t.Errorf("IsPatrolEnabled(%+v, reconciler) = %v, want %v", tt.cfg, got, tt.want)
			}
		})
	}
}

// TestReconcilerWiringStartRunsOnePass: startReconcilerTicker makes the patrol's
// ticker whether or not the patrol is on, and an enabled start runs one pass
// after the start line and before it returns. Enabled logs the start line at the
// interval the seam was asked for and then the pass's own line, and returns the
// seam's channel and a stop that stops the ticker once. A disabled patrol or a
// daemon with no reconciler block still gets the seam's ticker, but logs nothing
// and runs no pass, so a reload that switches the patrol on runs from the next
// tick (gt-ykyuuc, gt-j0gpz4, gt-cqm51k, gt-ferh81, gt-9866my). The pass judges
// at time.Now() and hands d.ctx on, so the fixture is built at time.Now() and the
// test sets d.ctx.
func TestReconcilerWiringStartRunsOnePass(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		disabled bool
		noBlock  bool
	}{
		{"an active patrol logs the start line, runs one pass and gets the seam's ticker", false, false},
		{"a disabled patrol logs nothing, runs no pass and still gets the seam's ticker", true, false},
		{"a daemon with no reconciler block logs nothing, runs no pass and still gets the seam's ticker", false, true},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ticks := make(chan time.Time)
			stops := 0
			var asked []time.Duration
			var logs bytes.Buffer
			d := liveDaemon(t, time.Now())
			d.ctx = t.Context()
			d.logger = log.New(&logs, "", 0)
			d.patrolConfig.Patrols.Reconciler = &config.ReconcilerConfig{Enabled: true, Interval: "10m"}
			if tt.disabled {
				d.disabledPatrols = map[string]bool{"reconciler": true}
			}
			if tt.noBlock {
				d.patrolConfig.Patrols.Reconciler = nil
			}
			d.reconcilerTickerFn = func(interval time.Duration) (<-chan time.Time, func()) {
				asked = append(asked, interval)
				return ticks, func() { stops++ }
			}

			channel, stop := d.startReconcilerTicker()

			if tt.disabled || tt.noBlock {
				if channel != ticks || stop == nil {
					t.Errorf("startReconcilerTicker with the patrol off returned channel %v and stop %t, want the seam's ticker", channel, stop != nil)
				}
				if len(asked) != 1 {
					t.Errorf("the seam was asked for a ticker %d times with the patrol off, want one", len(asked))
				}
				if logs.Len() != 0 {
					t.Errorf("startReconcilerTicker with the patrol off logged %q, want nothing", logs.String())
				}
				return
			}
			if channel != ticks {
				t.Errorf("startReconcilerTicker returned %v, want the seam's channel", channel)
			}
			if len(asked) != 1 {
				t.Fatalf("the seam was asked for a ticker %d times, want one", len(asked))
			}
			// The fixture dates each duty's result from the now passed in, so
			// the pass finds them inside their limits and logs only its mode
			// line, after the start line.
			want := "Reconciler ticker started (interval 10m0s)\nreconciler: pass (shadow)\n"
			if got := logs.String(); got != want {
				t.Errorf("startReconcilerTicker logged %q, want %q", got, want)
			}
			if asked[0] != 10*time.Minute {
				t.Errorf("the seam was asked for %v, want 10m0s", asked[0])
			}
			if stop == nil {
				t.Fatal("startReconcilerTicker returned no stop func")
			}
			stop()
			if stops != 1 {
				t.Errorf("the stop func ran %d times, want the ticker stopped once", stops)
			}
		})
	}
}

// TestReconcilerWiringOffStartRunsNoCycle: an off reconciler at start runs no pass,
// reads no duty state and starts no cycle with a duty due. The control subtest
// shows the same fixture dispatches one cycle when on (gt-aniko6).
func TestReconcilerWiringOffStartRunsNoCycle(t *testing.T) {
	t.Parallel()
	dueDaemon := func(t *testing.T) (*Daemon, *bytes.Buffer) {
		d := liveDaemon(t, time.Now())
		d.ctx = t.Context()
		logs := new(bytes.Buffer)
		d.logger = log.New(logs, "", 0)
		d.patrolConfig.Patrols.Reconciler.Shadow = new(bool) // a live pass
		d.patrolConfig.Patrols.Reconciler.BackupLimit = "1h" // the backup is overdue
		d.reconcilerTickerFn = func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} }
		return d, logs
	}
	t.Run("due fixture control", func(t *testing.T) {
		t.Parallel()
		d, _ := dueDaemon(t)
		stubPassSeams(t, d, 1)
		d.runReconciler()
		if backup := dutyObservation(t, d.dutyObservations(), "backup"); backup.Verdict != reconcile.VerdictOverdue {
			t.Errorf("backup verdict = %q, want overdue", backup.Verdict)
		}
	})
	t.Run("off at start", func(t *testing.T) {
		t.Parallel()
		d, logs := dueDaemon(t)
		d.disabledPatrols = map[string]bool{"reconciler": true}
		stubPassSeams(t, d, 0)
		d.startReconcilerTicker()
		if got := logs.String(); got != "" {
			t.Errorf("startReconcilerTicker with the patrol off logged %q, want nothing", got)
		}
		if got := d.dutyObservations(); len(got) != 0 {
			t.Errorf("dutyObservations after an off start = %+v, want none", got)
		}
	})
}
