package daemon

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltsquash"
)

// squashStanding is a recovery that found a swap standing, its branch kept.
func squashStanding() *doltsquash.Recovery {
	return &doltsquash.Recovery{State: doltsquash.RecoverySwappedKept, Kept: []string{"main-pre-squash"}}
}

// squashRecoverAs is the recovery seam answering rec for every database.
func squashRecoverAs(rec *doltsquash.Recovery) func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
	return func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
		return rec, nil
	}
}

// squashCheckAt runs one daily check at now.
func squashCheckAt(t *testing.T, d *Daemon, now time.Time) {
	step, err := d.squashStep()
	if err != nil || step == nil {
		t.Fatalf("building the squash step: %v", err)
	}
	d.runSquashCheck(step, now)
}

// squashRecordOf is gt's run record as the state file holds it.
func squashRecordOf(t *testing.T, townRoot string) squashRunRecord {
	st, err := loadMaintenanceGCState(townRoot)
	if err != nil {
		t.Fatalf("reading the state: %v", err)
	}
	return st.Squash["gt"]
}

// TestSquashSwapStampsTheRunFinish: a swapped run stamps its finish; the rest do not.
func TestSquashSwapStampsTheRunFinish(t *testing.T) {
	t.Parallel()
	ran := doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}
	swapped := ran
	swapped.Swap.SwappedTip = "0123456"
	cases := map[string]struct {
		res  doltsquash.RunResult
		want time.Time
	}{
		"a run that swapped stamps its finish":   {swapped, squashTestNow},
		"a run that did not swap stamps nothing": {ran, time.Time{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			calls := 0
			scriptSquashRun(d, &calls, tc.res, nil)

			d.runScheduledMaintenance()

			if rec := squashRecordOf(t, d.config.TownRoot); calls != 1 || !rec.LastRun.Equal(squashTestNow) || !rec.SwappedAt.Equal(tc.want) {
				t.Errorf("the check started %d runs and recorded %+v, want one run stamped %v", calls, rec, tc.want)
			}
		})
	}
}

// TestSquashRecordKeepsTheSwapTime: a later run keeps the stored swap time.
func TestSquashRecordKeepsTheSwapTime(t *testing.T) {
	t.Parallel()
	root, swapped, later := t.TempDir(), squashTestNow.Add(-2*time.Hour), squashTestNow.Add(-time.Hour)
	if err := recordSquashRun(root, "gt", squashTestNow.Add(-3*time.Hour), squashOutcomeCompleted); err != nil {
		t.Fatalf("recording the first run: %v", err)
	}
	if err := setSquashSwappedAt(root, "gt", swapped); err != nil {
		t.Fatalf("stamping the swap: %v", err)
	}
	if err := recordSquashRun(root, "gt", later, squashOutcomeFailed); err != nil {
		t.Fatalf("recording the later run: %v", err)
	}
	if rec := squashRecordOf(t, root); !rec.SwappedAt.Equal(swapped) || !rec.LastRun.Equal(later) || rec.Outcome != squashOutcomeFailed {
		t.Errorf("the later run left %+v, want start %v, outcome %q and swap time %v", rec, later, squashOutcomeFailed, swapped)
	}
}

// TestSquashCheckStampsAStandingSwap: a standing swap is stamped once; no record refuses.
func TestSquashCheckStampsAStandingSwap(t *testing.T) {
	t.Parallel()
	t.Run("stamped once and kept by the next check", func(t *testing.T) {
		t.Parallel()
		d, _, _ := squashDueDaemon(t)
		// An hour-old run keeps the 24-hour gate shut, so no check starts a run.
		if err := recordSquashRun(d.config.TownRoot, "gt", squashTestNow.Add(-time.Hour), squashOutcomeCompleted); err != nil {
			t.Fatalf("recording the last run: %v", err)
		}
		d.maint.squashRecover = squashRecoverAs(squashStanding())

		squashCheckAt(t, d, squashTestNow)
		squashCheckAt(t, d, squashTestNow.Add(time.Hour))

		if got := squashRecordOf(t, d.config.TownRoot).SwappedAt; !got.Equal(squashTestNow) {
			t.Errorf("the standing swap is stamped %v after two checks, want the first %v", got, squashTestNow)
		}
	})

	t.Run("no run record is refused and stamps nothing", func(t *testing.T) {
		t.Parallel()
		d, _, logs := squashDueDaemon(t)
		d.maint.squashRecover = squashRecoverAs(squashStanding())

		squashCheckAt(t, d, squashTestNow)

		if rec := squashRecordOf(t, d.config.TownRoot); !rec.SwappedAt.IsZero() || !rec.LastRun.IsZero() || !strings.Contains(logs.String(), "has no run record") {
			t.Errorf("a database with no run record was given %+v, log %q", rec, logs.String())
		}
	})
}

// TestSquashCheckClearsOrKeepsTheSwapTime: a stale stamp clears; no change, no write.
func TestSquashCheckClearsOrKeepsTheSwapTime(t *testing.T) {
	t.Parallel()
	const stamped = `, "swapped_at": "2026-11-16T10:00:00Z"`
	notComplete := &doltsquash.Recovery{State: doltsquash.RecoveryFirstRename, Dropped: []string{"compact-work"}}
	cases := map[string]struct {
		extra string // the swapped_at field the hand-written record holds, if any
		rec   *doltsquash.Recovery
		keep  bool // the check writes nothing, so the file's bytes stand
	}{
		"no recovery clears the stamp":            {extra: stamped},
		"an incomplete recovery clears the stamp": {extra: stamped, rec: notComplete},
		"a standing stamp is kept, bytes and all": {extra: stamped, rec: squashStanding(), keep: true},
		"no swap and no stamp writes nothing":     {keep: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			// Written by hand, not by the daemon, so any rewrite changes the bytes.
			data := []byte(`{"last_gc": {}, "squash": {"gt": {"last_run": "2026-11-16T11:00:00Z", "outcome": "completed"` + tc.extra + `}}}`)
			path := writeSquashStateFile(t, d.config.TownRoot, data)
			d.maint.squashRecover = squashRecoverAs(tc.rec)

			squashCheckAt(t, d, squashTestNow)

			if tc.keep {
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
					t.Errorf("the check rewrote the state file: %q, err %v, want %q", got, err, data)
				}
			} else if rec := squashRecordOf(t, d.config.TownRoot); !rec.SwappedAt.IsZero() {
				t.Errorf("the swap no longer stands but kept its time %v, want it cleared", rec.SwappedAt)
			}
		})
	}
}

// TestSquashStampWarnsWhenAWriteFails: an unwritable stamp logs a WARNING. The
// state path is made a directory, so the state file is refused.
func TestSquashStampWarnsWhenAWriteFails(t *testing.T) {
	t.Parallel()
	blockState := func(t *testing.T, d *Daemon) {
		path := maintenanceGCStatePath(d.config.TownRoot)
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]func(t *testing.T, d *Daemon){
		"the run's stamp": func(t *testing.T, d *Daemon) {
			d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
				blockState(t, d)
				return doltsquash.RunResult{Swap: doltsquash.SwapResult{SwappedTip: "0123456"}}, nil
			}
		},
		"the check's stamp": func(t *testing.T, d *Daemon) {
			if err := recordSquashRun(d.config.TownRoot, "gt", squashTestNow.Add(-time.Hour), squashOutcomeCompleted); err != nil {
				t.Fatalf("recording the last run: %v", err)
			}
			d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
				blockState(t, d)
				return squashStanding(), nil
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, logs := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			setup(t, d)

			d.runScheduledMaintenance()

			if want := "cannot stamp the swap's time in " + maintenanceGCStateFileName; !strings.Contains(logs.String(), want) {
				t.Errorf("the failed stamp logged no WARNING holding %q: %q", want, logs.String())
			}
		})
	}
}
