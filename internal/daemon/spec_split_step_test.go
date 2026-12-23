package daemon

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// specSplitTestDaemon builds a daemon whose spec_split step is on or off,
// with a fake clock so the tick's timing is the zero a test can read and a
// locked log, which the tick's goroutine writes while the test reads.
func specSplitTestDaemon(t *testing.T, enabled bool) (*Daemon, *lockedBuffer) {
	t.Helper()
	logged := &lockedBuffer{}
	d := &Daemon{
		config: &Config{TownRoot: t.TempDir()},
		logger: log.New(logged, "", 0),
		clock:  clockwork.NewFakeClockAt(time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)),
	}
	if enabled {
		d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			SpecSplit: &PatrolConfig{Enabled: true},
		}}
	}
	return d, logged
}

// specSplitRunTick drives the heartbeat entry, the production call site, and
// waits for the goroutine it starts.
func specSplitRunTick(t *testing.T, d *Daemon) {
	t.Helper()
	d.specSplitStep()
	within(t, 5*time.Second, "the tick goroutine", d.specSplitCyclesDone())
}

// specSplitTestBead is one candidate the fake reader answers.
func specSplitTestBead(id, assignee string, labels ...string) *beads.Issue {
	return &beads.Issue{ID: id, Assignee: assignee, Labels: labels}
}

// specSplitReadStore answers each List with the next page and records the
// options it read with, so a test drives the production reader of a town.
type specSplitReadStore struct {
	mu    sync.Mutex
	pages [][]*beads.Issue
	errs  map[int]error
	opts  []beads.ListOptions
}

func (s *specSplitReadStore) Show(string) (*beads.Issue, error) {
	return nil, errors.New("the split step reads no bead by id")
}

func (s *specSplitReadStore) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opts = append(s.opts, opts)
	n := len(s.opts)
	if err := s.errs[n]; err != nil {
		return nil, err
	}
	if n > len(s.pages) {
		return nil, nil
	}
	return s.pages[n-1], nil
}

func TestSpecSplitStepTick(t *testing.T) {
	t.Parallel()
	t.Run("the patrols.spec_split key decodes and ships off", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "daemon.json")
		if err := os.WriteFile(path, []byte(`{"patrols":{"spec_split":{"enabled":true}}}`), 0o600); err != nil {
			t.Fatalf("writing the block: %v", err)
		}
		cfg, err := agentconfig.LoadDaemonPatrolConfig(path)
		if err != nil {
			t.Fatalf("loading the block: %v", err)
		}
		if !IsPatrolEnabled(cfg, specSplitPatrol) {
			t.Error("spec_split enabled:true did not enable the step")
		}
		if IsPatrolEnabled(&DaemonPatrolConfig{}, specSplitPatrol) {
			t.Error("spec_split is on with no key, want off")
		}
	})

	t.Run("disabled does nothing", func(t *testing.T) {
		t.Parallel()
		d, logged := specSplitTestDaemon(t, false)
		reads := 0
		var applied []string
		d.specSplitDeps = SpecSplitDeps{
			Candidates: func() ([]*beads.Issue, error) {
				reads++
				return []*beads.Issue{specSplitTestBead("gt-a", "", "split")}, nil
			},
			Apply: func(_, id string) (string, error) {
				applied = append(applied, id)
				return "", nil
			},
		}
		d.specSplitStep()
		if reads != 0 {
			t.Errorf("candidates read %d times with the step off, want 0", reads)
		}
		if len(applied) != 0 {
			t.Errorf("applied %v with the step off, want nothing", applied)
		}
		if logged.String() != "" {
			t.Errorf("logged %q with the step off, want nothing", logged.String())
		}
	})

	t.Run("enabled splits at most two eligible beads", func(t *testing.T) {
		t.Parallel()
		d, logged := specSplitTestDaemon(t, true)
		candidates := []*beads.Issue{
			nil,
			specSplitTestBead("gt-a", "", "split"),
			specSplitTestBead("gt-assigned", "gastown/polecats/x", "split"),
			specSplitTestBead("gt-rework", "", "split", "rework"),
			specSplitTestBead("gt-hold", "", "split", "hold:decision"),
			specSplitTestBead("gt-not-split", ""),
			specSplitTestBead("gt-b", "", "split"),
			specSplitTestBead("gt-c", "", "split"),
		}
		var applied []string
		d.specSplitDeps = SpecSplitDeps{
			Candidates: func() ([]*beads.Issue, error) { return candidates, nil },
			Apply: func(_, id string) (string, error) {
				applied = append(applied, id)
				return "split " + id + " into two pieces\n", nil
			},
		}
		specSplitRunTick(t, d)
		want := []string{"gt-a", "gt-b"}
		if !slices.Equal(applied, want) {
			t.Errorf("applied %v, want %v: two at most, skipping an assigned, reworked, held or unlabeled bead", applied, want)
		}
		if got := logged.String(); !strings.Contains(got, "split 2 bead(s) in 0s") {
			t.Errorf("log = %q, want the fake clock's zero timing for two beads", got)
		}
	})

	t.Run("a refused apply is logged and the tick goes on", func(t *testing.T) {
		t.Parallel()
		d, logged := specSplitTestDaemon(t, true)
		var applied []string
		d.specSplitDeps = SpecSplitDeps{
			Candidates: func() ([]*beads.Issue, error) {
				return []*beads.Issue{
					specSplitTestBead("gt-a", "", "split"),
					specSplitTestBead("gt-b", "", "split"),
				}, nil
			},
			Apply: func(_, id string) (string, error) {
				applied = append(applied, id)
				if id == "gt-a" {
					return "verdict: fails: piece A: lint refused: too big\n", errors.New("exit status 1")
				}
				return "split gt-b into two pieces\n", nil
			},
			Store: func() specSplitManualStore { return &specSplitManualWrites{} },
		}
		specSplitRunTick(t, d)
		if want := []string{"gt-a", "gt-b"}; !slices.Equal(applied, want) {
			t.Errorf("applied %v, want %v", applied, want)
		}
		got := logged.String()
		for _, line := range []string{"gt-a was not split", "lint refused: too big"} {
			if !strings.Contains(got, line) {
				t.Errorf("log = %q, want it to name %q", got, line)
			}
		}
	})

	t.Run("a refusal does not use a split slot", func(t *testing.T) {
		t.Parallel()
		d, logged := specSplitTestDaemon(t, true)
		var applied []string
		d.specSplitDeps = SpecSplitDeps{
			Candidates: func() ([]*beads.Issue, error) {
				return []*beads.Issue{
					specSplitTestBead("gt-r1", "", "split"),
					specSplitTestBead("gt-r2", "", "split"),
					specSplitTestBead("gt-a", "", "split"),
					specSplitTestBead("gt-b", "", "split"),
					specSplitTestBead("gt-c", "", "split"),
				}, nil
			},
			Apply: func(_, id string) (string, error) {
				applied = append(applied, id)
				if strings.HasPrefix(id, "gt-r") {
					return "verdict: fails: piece A: lint refused\n", errors.New("exit status 1")
				}
				return "split " + id + " into two pieces\n", nil
			},
			Store: func() specSplitManualStore { return &specSplitManualWrites{} },
		}
		specSplitRunTick(t, d)
		// gt-c is left for the next tick: the two refusals used two of the
		// four attempts and no split slot, so the two beads behind them split.
		if want := []string{"gt-r1", "gt-r2", "gt-a", "gt-b"}; !slices.Equal(applied, want) {
			t.Errorf("applied %v, want %v", applied, want)
		}
		if got := logged.String(); !strings.Contains(got, "split 2 bead(s)") {
			t.Errorf("log = %q, want two splits reported", got)
		}
	})

	t.Run("one tick starts at most four applies", func(t *testing.T) {
		t.Parallel()
		d, logged := specSplitTestDaemon(t, true)
		var refused []string
		var candidates []*beads.Issue
		for _, id := range []string{"gt-1", "gt-2", "gt-3", "gt-4", "gt-5", "gt-6"} {
			candidates = append(candidates, specSplitTestBead(id, "", "split"))
		}
		d.specSplitDeps = SpecSplitDeps{
			Candidates: func() ([]*beads.Issue, error) { return candidates, nil },
			Apply: func(_, id string) (string, error) {
				refused = append(refused, id)
				return "verdict: fails: piece B: lint refused\n", errors.New("exit status 1")
			},
			Store: func() specSplitManualStore { return &specSplitManualWrites{} },
		}
		specSplitRunTick(t, d)
		if len(refused) != 4 {
			t.Errorf("applied %d beads in one tick, want the cap of 4: %v", len(refused), refused)
		}
		if got := logged.String(); strings.Contains(got, "bead(s)") {
			t.Errorf("log = %q, want no split count when every apply refused", got)
		}
	})

	t.Run("a candidate read error splits nothing", func(t *testing.T) {
		t.Parallel()
		d, logged := specSplitTestDaemon(t, true)
		applied := 0
		d.specSplitDeps = SpecSplitDeps{
			Candidates: func() ([]*beads.Issue, error) { return nil, errors.New("bd is down") },
			Apply: func(_, _ string) (string, error) {
				applied++
				return "", nil
			},
		}
		specSplitRunTick(t, d)
		if applied != 0 {
			t.Errorf("applied %d beads after a failed read, want 0", applied)
		}
		if got := logged.String(); !strings.Contains(got, "bd is down") {
			t.Errorf("log = %q, want it to name the read error", got)
		}
	})

	t.Run("no apply installed splits nothing", func(t *testing.T) {
		t.Parallel()
		d, logged := specSplitTestDaemon(t, true)
		d.specSplitDeps = SpecSplitDeps{
			Candidates: func() ([]*beads.Issue, error) {
				return []*beads.Issue{specSplitTestBead("gt-a", "", "split")}, nil
			},
		}
		specSplitRunTick(t, d)
		if got := logged.String(); !strings.Contains(got, "no apply is installed") {
			t.Errorf("log = %q, want it to name the missing apply", got)
		}
	})

	t.Run("no town root splits nothing", func(t *testing.T) {
		t.Parallel()
		d, logged := specSplitTestDaemon(t, true)
		d.config = nil
		specSplitRunTick(t, d)
		if got := logged.String(); !strings.Contains(got, "no town root") {
			t.Errorf("log = %q, want it to name the missing town root", got)
		}
	})

	t.Run("the production reader lists each rig's open unassigned split beads", func(t *testing.T) {
		t.Parallel()
		d, _ := specSplitTestDaemon(t, true)
		d.knownRigsCache, d.knownRigsCacheValid = []string{"rig-a", "rig-b"}, true
		store := &specSplitReadStore{pages: [][]*beads.Issue{
			{specSplitTestBead("gt-a", "", "split")},
			{specSplitTestBead("gt-b", "", "split")},
		}}
		d.openWorkBeads = func([]string, time.Duration) workBeadReader { return store }
		var applied []string
		d.specSplitDeps = SpecSplitDeps{
			Apply: func(_, id string) (string, error) {
				applied = append(applied, id)
				return "", nil
			},
		}
		specSplitRunTick(t, d)
		if want := []string{"gt-a", "gt-b"}; !slices.Equal(applied, want) {
			t.Errorf("applied %v, want %v from the two rigs' stores", applied, want)
		}
		if len(store.opts) != 2 {
			t.Fatalf("the reader listed %d stores, want one per rig (2)", len(store.opts))
		}
		for i, got := range store.opts {
			if got.Status != "open" || got.Label != specdispatch.SplitLabel || !got.NoAssignee || got.Priority != -1 || got.Limit != 0 {
				t.Errorf("store %d was listed with %+v, want open beads labeled %q with no assignee", i, got, specdispatch.SplitLabel)
			}
		}
	})

	t.Run("a rig store that cannot be read splits nothing", func(t *testing.T) {
		t.Parallel()
		d, logged := specSplitTestDaemon(t, true)
		d.knownRigsCache, d.knownRigsCacheValid = []string{"rig-a", "rig-b"}, true
		store := &specSplitReadStore{
			pages: [][]*beads.Issue{{specSplitTestBead("gt-a", "", "split")}},
			errs:  map[int]error{2: errors.New("bd is down")},
		}
		d.openWorkBeads = func([]string, time.Duration) workBeadReader { return store }
		applied := 0
		d.specSplitDeps = SpecSplitDeps{
			Apply: func(_, _ string) (string, error) {
				applied++
				return "", nil
			},
		}
		specSplitRunTick(t, d)
		if applied != 0 {
			t.Errorf("applied %d beads from a partial town, want 0", applied)
		}
		got := logged.String()
		for _, line := range []string{"cannot read the split-labeled beads", "rig-b", "bd is down"} {
			if !strings.Contains(got, line) {
				t.Errorf("log = %q, want it to name %q", got, line)
			}
		}
	})

	t.Run("the tick runs off the heartbeat and one at a time", func(t *testing.T) {
		t.Parallel()
		d, logged := specSplitTestDaemon(t, true)
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		releaseCtx, cancelRelease := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelRelease()
		var applies atomic.Int32
		d.specSplitDeps = SpecSplitDeps{
			Candidates: func() ([]*beads.Issue, error) {
				return []*beads.Issue{specSplitTestBead("gt-a", "", "split")}, nil
			},
			Apply: func(_, id string) (string, error) {
				applies.Add(1)
				entered <- struct{}{}
				select {
				case <-release:
				case <-releaseCtx.Done():
				}
				return "split gt-a into two pieces\n", nil
			},
		}
		d.specSplitStep()
		within(t, 5*time.Second, "the first apply", entered)
		// A heartbeat while the apply runs starts no second tick.
		d.specSplitStep()
		close(release)
		within(t, 5*time.Second, "the tick goroutine", d.specSplitCyclesDone())
		if got := applies.Load(); got != 1 {
			t.Errorf("the step applied %d beads, want 1: a second tick started while the first was in its apply", got)
		}
		if !strings.Contains(logged.String(), "previous tick is still running") {
			t.Errorf("log = %q, want the line that says the running tick skipped this one", logged.String())
		}
	})
}

// specSplitManualWrites records the writes the refusal mark makes, failing one
// when a test says so, and holds in marked the labels that landed, which the
// fake reader returns on the bead.
type specSplitManualWrites struct {
	labelTries, marked, commentWrites []string
	labelErr, commentErr              error
	labelErrs, commentErrs            []error
}

func (w *specSplitManualWrites) Update(_ string, opts beads.UpdateOptions) error {
	w.labelTries = append(w.labelTries, opts.AddLabels...)
	if len(w.labelErrs) > 0 {
		err := w.labelErrs[0]
		w.labelErrs = w.labelErrs[1:]
		return err
	}
	if w.labelErr != nil {
		return w.labelErr
	}
	w.marked = append(w.marked, opts.AddLabels...)
	return nil
}

func (w *specSplitManualWrites) AddComment(_, text string) error {
	w.commentWrites = append(w.commentWrites, text)
	if len(w.commentErrs) > 0 {
		err := w.commentErrs[0]
		w.commentErrs = w.commentErrs[1:]
		return err
	}
	return w.commentErr
}

func TestSpecSplitStepRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, report             string
		writes                   specSplitManualWrites
		ticks, wantApplies       int
		wantLabels, wantComments int
		wantComment, wantLog     string
	}{
		{"a refused split gets one comment and the label and is not taken again", "verdict: fails: piece A: lint refused: too big\n", specSplitManualWrites{}, 2, 1, 1, 1, "lint refused: too big", "was not split"},
		{"a failed label write is retried as a mark, never as an apply", "verdict: fails: piece B: lint refused\n", specSplitManualWrites{labelErrs: []error{errors.New("bd is down")}}, 2, 1, 2, 1, "piece B: lint refused", "cannot add split-manual"},
		{"a label write that keeps failing leaves no comment and no second apply", "verdict: fails: piece B: lint refused\n", specSplitManualWrites{labelErr: errors.New("bd is down")}, 2, 1, 2, 0, "", "cannot add split-manual"},
		{"a comment write that fails leaves the label", "verdict: fails: piece B: lint refused\n", specSplitManualWrites{commentErr: errors.New("bd is down")}, 1, 1, 1, 1, "", "cannot comment the refusal"},
		{"a comment that fails after the label landed is retried on the next tick, with no second apply", "verdict: fails: piece B: lint refused\n", specSplitManualWrites{commentErrs: []error{errors.New("bd is down")}}, 2, 1, 2, 2, "piece B: lint refused", "cannot comment the refusal"},
		{"a refusal with no report names the apply's error", "", specSplitManualWrites{}, 1, 1, 1, 1, "cannot read bead gt-a", "was not split"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, logged := specSplitTestDaemon(t, true)
			applies := 0
			d.specSplitDeps = SpecSplitDeps{
				Candidates: func() ([]*beads.Issue, error) {
					return []*beads.Issue{specSplitTestBead("gt-a", "", append([]string{"split"}, tc.writes.marked...)...)}, nil
				},
				Apply: func(_, _ string) (string, error) {
					applies++
					return tc.report, errors.New("cannot read bead gt-a")
				},
				Store: func() specSplitManualStore { return &tc.writes },
			}
			for range tc.ticks {
				specSplitRunTick(t, d)
			}
			if applies != tc.wantApplies {
				t.Errorf("applied %d times over %d tick(s), want %d", applies, tc.ticks, tc.wantApplies)
			}
			if len(tc.writes.labelTries) != tc.wantLabels {
				t.Errorf("wrote the label %d times, want %d: %v", len(tc.writes.labelTries), tc.wantLabels, tc.writes.labelTries)
			}
			for _, label := range tc.writes.labelTries {
				if label != specSplitManualLabel {
					t.Errorf("label write = %q, want %q", label, specSplitManualLabel)
				}
			}
			if len(tc.writes.commentWrites) != tc.wantComments {
				t.Errorf("wrote %d comments, want %d: %v", len(tc.writes.commentWrites), tc.wantComments, tc.writes.commentWrites)
			} else if tc.wantComments > 0 && !strings.Contains(tc.writes.commentWrites[0], tc.wantComment) {
				t.Errorf("comment = %q, want it to name %q", tc.writes.commentWrites[0], tc.wantComment)
			}
			if !strings.Contains(logged.String(), tc.wantLog) {
				t.Errorf("log = %q, want it to name %q", logged.String(), tc.wantLog)
			}
		})
	}
}

// With no Store seam installed the step marks a refused bead in the town's bead
// store. The test builds that store and runs nothing on it: no bd is started.
func TestSpecSplitStepDefaultStoreIsTheTownStore(t *testing.T) {
	t.Parallel()
	d, _ := specSplitTestDaemon(t, true)
	if _, ok := d.specSplitStore().(*beads.Beads); !ok {
		t.Errorf("default store is %T, want *beads.Beads", d.specSplitStore())
	}
	d.specSplitDeps.Store = func() specSplitManualStore { return &specSplitManualWrites{} }
	if _, ok := d.specSplitStore().(*specSplitManualWrites); !ok {
		t.Errorf("seamed store is %T, want the Store seam's", d.specSplitStore())
	}
}

// A refusal the read stops returning is forgotten: that prune is what ends the
// entry, so a bead the read brings back is taken on its merits again.
func TestSpecSplitStepRefusedForgetsABeadTheReadNoLongerReturns(t *testing.T) {
	t.Parallel()
	d, _ := specSplitTestDaemon(t, true)
	writes := &specSplitManualWrites{labelErr: errors.New("bd is down")}
	pages := [][]*beads.Issue{
		{specSplitTestBead("gt-a", "", "split")},
		nil,
		{specSplitTestBead("gt-a", "", "split")},
	}
	page, applies := 0, 0
	d.specSplitDeps = SpecSplitDeps{
		Candidates: func() ([]*beads.Issue, error) {
			out := pages[page]
			page++
			return out, nil
		},
		Apply: func(_, _ string) (string, error) {
			applies++
			return "verdict: fails: piece A: lint refused\n", errors.New("exit status 1")
		},
		Store: func() specSplitManualStore { return writes },
	}
	for range pages {
		specSplitRunTick(t, d)
	}
	if applies != 2 {
		t.Errorf("applied %d times over three ticks, want 2: the middle read forgot gt-a", applies)
	}
}

// TestSpecSplitTickRecordsTheLastRun: a tick that read the split-labeled beads
// records spec_split, eligible or not; a failed read, no apply, no config or
// an inactive patrol records nothing.
func TestSpecSplitTickRecordsTheLastRun(t *testing.T) {
	t.Parallel()
	eligible := []*beads.Issue{specSplitTestBead("gt-a", "", "split")}
	for _, tt := range []struct {
		name                         string
		enabled, hasApply, hasConfig bool
		issues                       []*beads.Issue
		readErr                      error
		wantRecord                   bool
	}{
		{"an eligible bead records the last run", true, true, true, eligible, nil, true},
		{"a read with no candidate records the last run", true, true, true, nil, nil, true},
		{"a failed read records nothing", true, true, true, nil, errors.New("bd is down"), false},
		{"no apply installed records nothing", true, false, true, eligible, nil, false},
		{"a nil config records nothing", true, true, false, eligible, nil, false},
		{"an inactive patrol records nothing", false, true, true, eligible, nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _ := specSplitTestDaemon(t, tt.enabled)
			root, now := d.config.TownRoot, d.clk().Now()
			d.specSplitDeps.Candidates = func() ([]*beads.Issue, error) { return tt.issues, tt.readErr }
			if tt.hasApply {
				d.specSplitDeps.Apply = func(_, _ string) (string, error) { return "", nil }
			}
			if !tt.hasConfig {
				d.config = nil
			}
			if tt.enabled {
				d.specSplitTick()
			} else {
				specSplitRunTick(t, d)
			}
			runs, err := ReadPatrolLastRuns(root)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("ReadPatrolLastRuns: %v", err)
			}
			at, ok := runs[specSplitPatrol]
			if ok != tt.wantRecord || ok && !at.Equal(now) {
				t.Fatalf("spec_split recorded = %t at %v, want %t at the clock's %v", ok, at, tt.wantRecord, now)
			}
		})
	}
}

// TestPatrolGuardSpecSplitSurvivesAPanic: a panic at the candidates seam ends
// the tick, not the daemon: it is recorded under patrol:spec_split and the
// running flag clears (gt-5s29no). The seam panics before any bead or store is
// touched, so the bubble sees no I/O.
func TestPatrolGuardSpecSplitSurvivesAPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d, _ := specSplitTestDaemon(t, true)
		var reached atomic.Bool
		d.specSplitDeps.Candidates = func() ([]*beads.Issue, error) {
			reached.Store(true)
			panic("candidates boom")
		}
		d.specSplitDeps.Apply = func(_, _ string) (string, error) { return "", nil }

		d.specSplitStep()
		synctest.Wait()

		if !reached.Load() {
			t.Fatal("the tick never reached the candidates seam")
		}
		if d.specSplitRunning.Load() {
			t.Error("specSplitRunning is still true after the panicking tick ended")
		}
		recs := d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 || recs[0].step != "patrol:spec_split" || recs[0].value != "candidates boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:spec_split record for the candidates panic", recs)
		}
	})
}
