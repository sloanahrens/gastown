package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltsquash"
	"github.com/steveyegge/gastown/internal/lock"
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

// TestSquashCheckStampsAStandingSwap: a standing swap is stamped once; with no run record the stamp writes the record.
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

	t.Run("no run record is written and a later check keeps the time", func(t *testing.T) {
		t.Parallel()
		d, _, _ := squashDueDaemon(t)
		d.maint.squashRecover = squashRecoverAs(squashStanding())

		squashCheckAt(t, d, squashTestNow)

		rec := squashRecordOf(t, d.config.TownRoot)
		if !rec.LastRun.Equal(squashTestNow) || rec.Outcome != squashOutcomeRecovered || !rec.SwappedAt.Equal(squashTestNow) {
			t.Fatalf("a database with no run record was given %+v, want last run and swap time %v and outcome %q", rec, squashTestNow, squashOutcomeRecovered)
		}
		squashCheckAt(t, d, squashTestNow.Add(time.Hour))
		if got := squashRecordOf(t, d.config.TownRoot); !got.LastRun.Equal(rec.LastRun) || got.Outcome != rec.Outcome || !got.SwappedAt.Equal(rec.SwappedAt) {
			t.Errorf("the second check changed the record to %+v, want %+v kept", got, rec)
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

// TestSquashRetainSeamDefaultUsesTheRunMarkerAndPeriod is the bead's first box:
// the default retention seam runs RetainOnly under the town's run marker and
// settings.Retain as the period.
func TestSquashRetainSeamDefaultUsesTheRunMarkerAndPeriod(t *testing.T) {
	t.Parallel()
	swappedAt := squashTestNow.Add(-2 * time.Hour)
	t.Run("a held run marker refuses the check", func(t *testing.T) {
		t.Parallel()
		d, server, _, _ := squashTickDaemon(t, squashEnabled())
		path := squashMarkerPath(d.config.TownRoot)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		release, ok, err := lock.FlockTryAcquire(path)
		if err != nil || !ok {
			t.Fatalf("taking the run marker: ok=%v err=%v", ok, err)
		}
		defer release()
		got, err := d.maintenance().squashRetain(context.Background(), d, "gt", squashTestNow, swappedAt,
			&agentconfig.SquashSettings{MaxRuntime: time.Minute, Retain: time.Hour})
		if !errors.Is(err, doltsquash.ErrRunMarkerHeld) || len(server.queries) != 0 {
			t.Fatalf("the retention under a held run marker returned (%+v, %v) with statements %q, want ErrRunMarkerHeld and none", got, err, server.queries)
		}
	})
	t.Run("the configured period reaches the due test", func(t *testing.T) {
		t.Parallel()
		d, server, _, _ := squashTickDaemon(t, squashEnabled())
		const retain = 3 * time.Hour
		got, err := d.maintenance().squashRetain(context.Background(), d, "gt", squashTestNow, swappedAt,
			&agentconfig.SquashSettings{MaxRuntime: time.Minute, Retain: retain})
		wantUntil := swappedAt.Add(retain).UTC().Format(time.RFC3339)
		if err != nil || got.Due || !strings.Contains(got.Reason, wantUntil) || len(server.queries) != 0 {
			t.Fatalf("the retention returned (%+v, %v) with statements %q, want a hold until %s and none", got, err, server.queries, wantUntil)
		}
	})
}

// TestSquashRetainRunsUnderBothGuards: a held gc flag or doltMaintMu refuses the
// retention with the run's error and calls no seam; both guards are free after
// every call, succeeded or failed.
func TestSquashRetainRunsUnderBothGuards(t *testing.T) {
	t.Parallel()
	failed := errors.New("doltsquash: the retention: read failed")
	cases := map[string]struct {
		holdFlag, holdMutex bool
		seamErr, wantErr    error
		wantCalls           int
	}{
		"a held gc flag":       {holdFlag: true, wantErr: errSquashGCRunning},
		"a held doltMaintMu":   {holdMutex: true, wantErr: errSquashDoltTaskInFlight},
		"a finished retention": {wantCalls: 1},
		"a failed retention":   {seamErr: failed, wantErr: failed, wantCalls: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			calls, holder := 0, ""
			d.maint.squashRetain = func(context.Context, *Daemon, string, time.Time, time.Time, *agentconfig.SquashSettings) (doltsquash.RetainResult, error) {
				calls++
				holder, _ = d.maintenanceFlagHolder.Load().(string)
				return doltsquash.RetainResult{}, tc.seamErr
			}
			d.maintenanceGCRunning.Store(tc.holdFlag)
			if tc.holdMutex {
				d.doltMaintMu.Lock()
			}

			_, err := d.retainSquashDatabaseExclusive(context.Background(), "gt", squashTestNow, squashTestNow.Add(-2*time.Hour), &agentconfig.SquashSettings{MaxRuntime: time.Minute, Retain: time.Hour})
			if !errors.Is(err, tc.wantErr) || calls != tc.wantCalls || (calls == 1 && holder != "squash retention of gt") {
				t.Fatalf("returned %v after %d seam call(s) holding %q, want %v after %d holding the retention", err, calls, holder, tc.wantErr, tc.wantCalls)
			}
			// A refused call must not free the test's own holds.
			if tc.holdFlag && !d.maintenanceGCRunning.Load() {
				t.Fatal("the call released the gc flag it did not take")
			}
			d.maintenanceGCRunning.Store(false)
			if tc.holdMutex {
				if d.doltMaintMu.TryLock() {
					d.doltMaintMu.Unlock()
					t.Fatal("the call released the test's doltMaintMu hold")
				}
				d.doltMaintMu.Unlock()
			}

			if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
				t.Fatal("the call left the maintenance gc flag held")
			}
			d.maintenanceGCRunning.Store(false)
			assertSquashMaintMuFree(t, d)
		})
	}
}

// TestSquashCheckRunsRetentionWhenDue: a standing swap whose recorded time is
// at least settings.Retain old runs the retention with that time before the
// readings and Decide, logs its reason, and clears the time when the branches
// dropped; a younger swap calls nothing, and an error keeps the time and leaves
// the check undecided (gt-fuuwk0).
func TestSquashCheckRunsRetentionWhenDue(t *testing.T) {
	t.Parallel()
	const retain = 48 * time.Hour
	kept := "kept both branches: commit c1: table issues hashes a on main and b on main-pre-squash"
	dropped := "dropped main-pre-squash and compact-base: 3 commit pairs matched"
	retainErr := errors.New("doltsquash: the retention: read failed")
	cases := map[string]struct {
		swappedAt     time.Time
		res           doltsquash.RetainResult
		err           error
		blockState    bool
		wantCalls     int
		wantSwappedAt time.Time
		wantUndecided bool
	}{
		"not due":                    {swappedAt: squashTestNow.Add(-retain + time.Hour), wantSwappedAt: squashTestNow.Add(-retain + time.Hour)},
		"due":                        {swappedAt: squashTestNow.Add(-retain), res: doltsquash.RetainResult{Due: true, Reason: kept}, wantCalls: 1, wantSwappedAt: squashTestNow.Add(-retain)},
		"dropped":                    {swappedAt: squashTestNow.Add(-retain - time.Hour), res: doltsquash.RetainResult{Due: true, Dropped: true, Reason: dropped}, wantCalls: 1},
		"cannot clear the swap time": {swappedAt: squashTestNow.Add(-retain - time.Hour), res: doltsquash.RetainResult{Due: true, Dropped: true, Reason: dropped}, blockState: true, wantCalls: 1, wantUndecided: true},
		"error":                      {swappedAt: squashTestNow.Add(-retain - time.Hour), err: retainErr, wantCalls: 1, wantSwappedAt: squashTestNow.Add(-retain - time.Hour), wantUndecided: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, logs := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			// A run an hour ago shuts the 24-hour gate, so only retention runs.
			if err := recordSquashRun(d.config.TownRoot, "gt", squashTestNow.Add(-time.Hour), squashOutcomeCompleted); err != nil {
				t.Fatalf("recording the last run: %v", err)
			}
			if err := setSquashSwappedAt(d.config.TownRoot, "gt", tc.swappedAt); err != nil {
				t.Fatalf("stamping the swap: %v", err)
			}
			d.maint.squashRecover = squashRecoverAs(squashStanding())
			calls, gotSwappedAt := 0, time.Time{}
			d.maint.squashRetain = func(_ context.Context, _ *Daemon, _ string, _ time.Time, swappedAt time.Time, _ *agentconfig.SquashSettings) (doltsquash.RetainResult, error) {
				calls++
				gotSwappedAt = swappedAt
				if tc.blockState {
					path := maintenanceGCStatePath(d.config.TownRoot)
					os.RemoveAll(path)
					if err := os.MkdirAll(path, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				return tc.res, tc.err
			}

			d.runScheduledMaintenance()

			got := logs.String()
			if calls != tc.wantCalls || (calls > 0 && !gotSwappedAt.Equal(tc.swappedAt)) {
				t.Errorf("the retention ran %d time(s) with swap time %v, want %d with %v", calls, gotSwappedAt, tc.wantCalls, tc.swappedAt)
			}
			if !tc.blockState {
				if rec := squashRecordOf(t, d.config.TownRoot); !rec.SwappedAt.Equal(tc.wantSwappedAt) {
					t.Errorf("the recorded swap time is %v, want %v", rec.SwappedAt, tc.wantSwappedAt)
				}
			} else if !strings.Contains(got, "cannot clear the swap's time in "+maintenanceGCStateFileName) {
				t.Errorf("the failed clear logged no WARNING: %q", got)
			}
			if tc.err != nil {
				if !strings.Contains(got, tc.err.Error()) {
					t.Errorf("the retention error is not logged: %q", got)
				}
			} else if tc.wantCalls > 0 && !strings.Contains(got, tc.res.Reason) {
				t.Errorf("the retention reason %q is not logged: %q", tc.res.Reason, got)
			}
			if tc.wantCalls == 0 && strings.Contains(got, "retention:") {
				t.Errorf("a younger swap logged retention: %q", got)
			}
			undecided := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval).due
			if undecided != tc.wantUndecided {
				t.Errorf("the check is due again after the retry delay %t, want %t", undecided, tc.wantUndecided)
			}
		})
	}
}

// TestSquashRetainSeamRefusals is the bead's second box and the nil-settings
// guard: nil settings opens no connection, and an open failure returns an error
// naming the database; neither sends a statement.
func TestSquashRetainSeamRefusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		settings   *agentconfig.SquashSettings
		wantOpened int
	}{
		"nil settings":        {nil, 0},
		"unopened connection": {&agentconfig.SquashSettings{MaxRuntime: time.Minute, Retain: time.Hour}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, server, _, _ := squashTickDaemon(t, squashEnabled())
			opened := 0
			d.maint.squashOpenDB = func(string) (*sql.DB, error) {
				opened++
				return nil, errors.New("the connection did not open")
			}
			got, err := d.maintenance().squashRetain(context.Background(), d, "gt", squashTestNow, squashTestNow.Add(-2*time.Hour), tc.settings)
			if err == nil || !strings.Contains(err.Error(), "gt") || got != (doltsquash.RetainResult{}) {
				t.Fatalf("the retention returned (%+v, %v), want an error naming gt and the zero result", got, err)
			}
			if opened != tc.wantOpened || len(server.queries) != 0 {
				t.Errorf("the refused retention opened %d connections (want %d) and sent %q, want no statement", opened, tc.wantOpened, server.queries)
			}
		})
	}
}

// TestSquashRetainRaisesOneItem: a retention that cannot drop the branches
// raises one item naming the database, and a held guard or marker raises none,
// because it only waits for the next check. An unreadable update Job list raises
// one and an active Job none; each row's job is what the real hold reads, and the
// seam returns the row's result in place of the retention.
func TestSquashRetainRaisesOneItem(t *testing.T) {
	t.Parallel()
	mismatch := &doltsquash.RetentionMismatch{Commit: "c1", Table: "issues", Main: "a", Retained: "b"}
	cases := map[string]struct {
		res  doltsquash.RetainResult
		err  error
		job  updateJobClient // the update Job list the hold reads; nil reads none
		want string          // the item's first line; empty when the row raises none
	}{
		"a mismatch raises one item": {
			res:  doltsquash.RetainResult{Due: true, Compared: 1, Mismatch: mismatch},
			want: "gt: the retention check kept both branches: commit c1: table issues hashes a on main and b on main-pre-squash",
		},
		"an unexpected error raises one item": {
			err:  errors.New("doltsquash: the retention: read failed"),
			want: "gt: the retention failed: doltsquash: the retention: read failed",
		},
		"an unreadable Job list raises one item": {
			job:  &fakeUpdateJob{listErr: errors.New("kubectl get jobs exited 1")},
			want: "gt: the retention failed: the update Jobs cannot be read: kubectl get jobs exited 1; not starting a maintenance cycle",
		},
		"an active Job raises none":      {job: &fakeUpdateJob{active: []string{"gt-update-abc"}}},
		"a held gc flag raises none":     {err: errSquashGCRunning},
		"a held doltMaintMu raises none": {err: errSquashDoltTaskInFlight},
		"a held run marker raises none":  {err: doltsquash.ErrRunMarkerHeld},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, escalations := squashItemDaemon(t)
			// A run an hour ago shuts the 24-hour gate, and a swap three days old is past
			// the 48-hour retention, so only the retention runs.
			if err := recordSquashRun(d.config.TownRoot, "gt", squashTestNow.Add(-time.Hour), squashOutcomeCompleted); err != nil {
				t.Fatalf("recording the last run: %v", err)
			}
			if err := setSquashSwappedAt(d.config.TownRoot, "gt", squashTestNow.Add(-72*time.Hour)); err != nil {
				t.Fatalf("stamping the swap: %v", err)
			}
			d.maint.squashRecover = squashRecoverAs(squashStanding())
			d.maint.squashRetain = func(context.Context, *Daemon, string, time.Time, time.Time, *agentconfig.SquashSettings) (doltsquash.RetainResult, error) {
				return tc.res, tc.err
			}
			d.updateJob = tc.job

			d.runScheduledMaintenance()

			wantItems := 0
			if tc.want != "" {
				wantItems = 1
			}
			if got := len(*escalations); got != wantItems {
				t.Fatalf("the retention raised %d items, want %d: %v", got, wantItems, *escalations)
			}
			if tc.want != "" && !strings.HasPrefix((*escalations)[0], "squash|"+tc.want+"\n") {
				t.Errorf("the item does not open with %q: %q", tc.want, (*escalations)[0])
			}
		})
	}
}
