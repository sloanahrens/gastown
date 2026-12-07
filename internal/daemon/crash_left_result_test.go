package daemon

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/session"
)

// TestCrashSkipsASeatThatLeftAResult covers gt-epmgy4's skip and every crash row.
func TestCrashSkipsASeatThatLeftAResult(t *testing.T) {
	t.Parallel()
	const sessionName = "myr-mycat"
	tests := []struct {
		name       string
		record     bool  // the registry holds a record for the session
		unreadable bool  // the record exists but cannot be parsed
		present    bool  // the probe's answer
		probeErr   error // the probe's error
		wantSkip   bool  // the seat is left to patrol_scan
		wantDeaths int
		wantLogs   []string
	}{
		{"result_left_in_the_sandbox", true, false, true, nil, true, 0, []string{"Skipping crash detection for myr/mycat: it ended and left a result in its sandbox's outbox for patrol_scan to apply"}},
		// The probe answers present, but with no record there is no sandbox to ask.
		{"no_sandbox_record", false, false, true, nil, false, 1, []string{"CRASH DETECTED"}},
		{"unreadable_sandbox_record", true, true, true, nil, false, 1, []string{"CRASH DETECTED"}},
		{"no_result_in_the_sandbox", true, false, false, nil, false, 1, []string{"CRASH DETECTED"}},
		{"probe_fails", true, false, false, errors.New("probe boom"), false, 1, []string{"CRASH DETECTED", "probe boom"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			if tt.record {
				if err := session.WriteSandboxRecord(townRoot, session.SandboxRecord{Session: sessionName, Rig: "myr", Polecat: "mycat", Gateway: "gw1"}); err != nil {
					t.Fatal(err)
				}
			}
			if tt.unreadable {
				path := filepath.Join(session.SandboxRegistryDir(townRoot), sessionName+".json")
				if err := os.WriteFile(path, []byte("{not a record"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			bd := hookedWorkBD(t, "gt-xyz", time.Hour)
			var logBuf strings.Builder
			d := &Daemon{
				config:           &Config{TownRoot: townRoot},
				logger:           log.New(&logBuf, "", 0),
				tmux:             newFakeTmux(newFixedClock()),
				notifier:         notifyfake.New(),
				openWorkBeads:    bd.open,
				execCmd:          bd.run,
				prefixRegistryFn: myrPrefixes,
				sandboxOutboxResultPresent: func(gateway, name string) (bool, error) {
					assert.Equal(t, "gw1", gateway)
					assert.Equal(t, sessionName, name)
					return tt.present, tt.probeErr
				},
			}

			d.checkPolecatHealth("myr", "mycat")

			logs := logBuf.String()
			for _, want := range tt.wantLogs {
				assert.Contains(t, logs, want)
			}
			assert.Equal(t, !tt.wantSkip, strings.Contains(logs, "CRASH DETECTED"))
			d.deathsMu.Lock()
			deaths := len(d.recentDeaths)
			d.deathsMu.Unlock()
			assert.Equal(t, tt.wantDeaths, deaths)
		})
	}
}
