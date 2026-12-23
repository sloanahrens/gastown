package daemon

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// With each of jsonl_git_backup, town_state_backup and wisp_reaper off at start,
// startTickerGroup1 still makes its ticker, so a reload that switches the patrol
// on runs it from the next tick (gt-gd7bhe). Each row reads only its own channel
// and waits on none of them.
func TestPatrolTickerGroup1(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup1Chans) <-chan time.Time
	}{
		{"jsonl_git_backup", func(c startTickerGroup1Chans) <-chan time.Time { return c.jsonlGitBackup }},
		{"town_state_backup", func(c startTickerGroup1Chans) <-chan time.Time { return c.townStateBackup }},
		{"wisp_reaper", func(c startTickerGroup1Chans) <-chan time.Time { return c.wispReaper }},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			// Every patrol is off: the config has no section for any of them and
			// container_off is empty.
			d := &Daemon{
				logger:       discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{}},
			}
			chans, stop := d.startTickerGroup1(d.patrol())
			defer stop()
			if row.pick(chans) == nil {
				t.Fatalf("startTickerGroup1 made no %s ticker with the patrol off", row.patrol)
			}
		})
	}
}

// A reload that switches one of the three patrols on logs the next-tick line and
// the next tick reaches its effect; a reload back to off leaves the next tick with
// no effect (gt-u2gmz1). Each daemon is built as its TestTickWhileOffT1 row builds it.
func TestPatrolTickerReloadGroup1(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol  string
		daemon  func(t *testing.T) (*Daemon, *int) // the daemon and a count of its effect
		section func(on bool) *PatrolsConfig
		trigger func(*Daemon)
		once    bool // a tick reaches the effect exactly once
	}{
		{"jsonl_git_backup", func(t *testing.T) (*Daemon, *int) {
			d, _ := backupTestDaemon(t)
			if err := os.MkdirAll(filepath.Join(d.config.TownRoot, ".dolt-data"), 0o755); err != nil {
				t.Fatal(err)
			}
			exports := new(int)
			d.jsonlExportFn = func(string, string, string, bool) (int, error) {
				*exports++
				return 0, errors.New("export skipped by the test")
			}
			return d, exports
		}, func(on bool) *PatrolsConfig {
			return &PatrolsConfig{JsonlGitBackup: &JsonlGitBackupConfig{Enabled: on, Databases: []string{"hq"}}}
		},
			(*Daemon).triggerJsonlGitBackup, true},
		{"town_state_backup", func(t *testing.T) (*Daemon, *int) {
			d, _, _ := townStateDaemon(t)
			reads := new(int)
			d.townStateFS = func(string) fs.FS { *reads++; return fstest.MapFS{} }
			return d, reads
		}, func(on bool) *PatrolsConfig {
			return &PatrolsConfig{TownStateBackup: &TownStateBackupConfig{Enabled: on}}
		},
			(*Daemon).triggerTownStateBackup, true},
		{"wisp_reaper", func(t *testing.T) (*Daemon, *int) {
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: discardLogger, dogFeedFn: noFeed}
			opened := new(int)
			d.reaperOpenDBFn = func(string, time.Duration, time.Duration) (*beadsql.DB, error) {
				*opened++
				return nil, errors.New("open skipped by the test")
			}
			return d, opened
		}, func(on bool) *PatrolsConfig {
			return &PatrolsConfig{WispReaper: &WispReaperConfig{Enabled: on, Databases: []string{"beads_db"}}}
		},
			(*Daemon).triggerWispReaper, false}, // the purge step reopens the database, so it is reached, not reached once
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d, effects := row.daemon(t)
				d.patrolConfig = &DaemonPatrolConfig{Patrols: row.section(false)}
				logs := &lockedBuffer{}
				d.logger = log.New(logs, "", 0)
				var next *DaemonPatrolConfig
				d.seams.readPatrolConfig = func(string) (*DaemonPatrolConfig, error) { return next, nil }
				settings := filepath.Join(d.config.TownRoot, "settings", "config.json")
				reload := func(on bool) string { // the stamp reads the bytes, so the file follows the config
					before := len(logs.String())
					next = &DaemonPatrolConfig{Patrols: row.section(on)}
					writeReloadSettings(t, settings, next)
					patrolConfigStep(t)(d)
					return logs.String()[before:]
				}

				if out := reload(true); !strings.Contains(out, "patrol "+row.patrol+" is switched on by this reload: its ticker exists, so it runs from the next tick") {
					t.Errorf("reload to on logged %q, want the %s next-tick line", out, row.patrol)
				}
				row.trigger(d)
				synctest.Wait()
				if *effects == 0 || row.once && *effects != 1 {
					t.Fatalf("a tick after the reload to on reached the %s effect %d time(s)", row.patrol, *effects)
				}

				// Advance the fake clock past every default interval (15m, 1h, 1h), so the off tick is due and an empty effect cannot mean "not due".
				time.Sleep(2 * time.Hour) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock only; there is no wall-clock wait

				before := *effects
				reload(false)
				row.trigger(d)
				synctest.Wait()
				if *effects != before {
					t.Errorf("a tick after the reload to off reached the %s effect %d more time(s), want none", row.patrol, *effects-before)
				}

				// The clock is still past every default interval, so a tick after the reload back to on is due and must reach the effect again.
				reload(true)
				row.trigger(d)
				synctest.Wait()
				if *effects <= before {
					t.Errorf("a tick after the reload back to on must reach the %s effect again (effects %d, want more than %d)", row.patrol, *effects, before)
				}
			})
		})
	}
}
