package daemon

import (
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/omlessons"
)

// With people_eater, reconciler and om_lessons off at start, each helper still
// makes the patrol's ticker, so a reload that switches the patrol on runs it
// from the next tick (gt-9866my). Each row uses the production ticker, with no
// seam, and stops the channel's ticker without waiting on it.
func TestPatrolTickerGroup8(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		off    *PatrolsConfig
		start  func(*Daemon) (<-chan time.Time, func())
	}{
		{"people_eater", &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: false}}, (*Daemon).startPeopleEaterTicker},
		{"reconciler", &PatrolsConfig{Reconciler: &agentconfig.ReconcilerConfig{Enabled: false}}, (*Daemon).startReconcilerTicker},
		{"om_lessons", &PatrolsConfig{OmLessons: &agentconfig.OmLessonsConfig{Enabled: false}}, (*Daemon).startOmLessonsTicker},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				logger:       discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: row.off},
			}
			if d.isPatrolActive(row.patrol) {
				t.Fatalf("%s is on in the config, so the row does not start it off", row.patrol)
			}
			ticks, stop := row.start(d)
			if ticks == nil || stop == nil {
				t.Fatalf("the %s helper made no ticker with the patrol off", row.patrol)
			}
			stop()
		})
	}
}

// A reload to on logs the next-tick line and runs the patrol; off stops it; on again runs it (gt-lxw0mc).
func TestPatrolTickerReloadGroup8(t *testing.T) {
	t.Parallel()
	t.Run("people_eater", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const onLine = "patrol people_eater is switched on by this reload: its ticker exists, so it runs from the next tick"
			token := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token, []byte("tok-test-0000\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			requests := 0
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: discardLogger, notifier: notifyfake.New()}
			d.peopleEaterHTTP = &http.Client{Transport: peopleEaterTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"month":"2026-12","committed_micros":1,"soft_micros":4,"hard_micros":8}`)), Request: r}, nil
			})}
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: on, TokenFile: token, URL: "http://people-eater.test"}}}
			}
			// The trigger reads no last run or interval, so every tick while on is due: no clock advance.
			tick := func(want int, when string) {
				d.onPeopleEaterBeat()
				synctest.Wait()
				if requests != want {
					t.Errorf("%s: %d requests reached the endpoint, want %d", when, requests, want)
				}
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			tick(0, "a tick while off")
			if out := reload(cfg(true)); !strings.Contains(out, onLine) {
				t.Error("reload to on logged no people_eater next-tick line")
			}
			// Each tick that runs reads the status and the weekly report, two requests.
			tick(2, "a tick after the reload to on")
			reload(cfg(false))
			tick(2, "a tick after the reload to off")
			reload(cfg(true))
			tick(4, "a tick after the reload on again")
		})
	})

	t.Run("reconciler", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const onLine = "patrol reconciler is switched on by this reload: its ticker exists, so it runs from the next tick"
			// The fixture reads fresh at the bubble's clock, and its scheduled_maintenance block keeps every duty ok, so no pass dispatches a cycle.
			d := liveDaemon(t, time.Now())
			stubPassSeams(t, d, 0)
			sm := d.patrolConfig.Patrols.ScheduledMaintenance
			live := false // Shadow nil reads true, so a row that wants a live pass sets it false
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					Reconciler:           &agentconfig.ReconcilerConfig{Enabled: on, Shadow: &live},
					ScheduledMaintenance: sm,
				}}
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			// Pass lines also go to passes, so the count reads them apart from the reload lines.
			passes := &lockedBuffer{}
			d.logger = log.New(io.MultiWriter(d.logger.Writer(), passes), "", 0)
			// runReconciler reads no last run before it passes, only isPatrolActive, so every tick while on is due: no clock advance.
			tick := func(want int, when string) {
				d.runReconciler()
				synctest.Wait()
				if got := strings.Count(passes.String(), "reconciler: pass (live)"); got != want {
					t.Errorf("%s: %d passes ran, want %d", when, got, want)
				}
			}
			tick(0, "a tick while off")
			if out := reload(cfg(true)); !strings.Contains(out, onLine) {
				t.Error("reload to on logged no reconciler next-tick line")
			}
			tick(1, "a tick after the reload to on")
			reload(cfg(false))
			tick(1, "a tick after the reload to off")
			reload(cfg(true))
			tick(2, "a tick after the reload on again")
		})
	})

	t.Run("om_lessons", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const onLine = "patrol om_lessons is switched on by this reload: its ticker exists, so it runs from the next tick"
			d := omLessonsTestDaemon(t, io.Discard)
			passes := 0
			d.omLessonsRun = func(context.Context, time.Time) ([]omlessons.Proposal, error) {
				passes++
				return nil, nil
			}
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{OmLessons: &agentconfig.OmLessonsConfig{Enabled: on}}}
			}
			// triggerOmLessons reads only the patrol's own gate and the clock, never the persisted last run, so every trigger while on is due: no clock advance.
			tick := func(want int, when string) {
				d.triggerOmLessons()
				synctest.Wait()
				if passes != want {
					t.Errorf("%s: %d passes ran, want %d", when, passes, want)
				}
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			tick(0, "a tick while off")
			if out := reload(cfg(true)); !strings.Contains(out, onLine) {
				t.Error("reload to on logged no om_lessons next-tick line")
			}
			tick(1, "a tick after the reload to on")
			reload(cfg(false))
			tick(1, "a tick after the reload to off")
			reload(cfg(true))
			tick(2, "a tick after the reload on again")
		})
	})
}
