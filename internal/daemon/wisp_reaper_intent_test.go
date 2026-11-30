package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// TestAgentBeadRetireDaemonSweepReadsTheTownIntentRecords: the daemon hands the
// reaper the town root it was configured with, so an intent record that cannot
// be read fails the database's reap. Were the town root not fed through, the
// reaper would read no records and report no error (gt-arefvq).
func TestAgentBeadRetireDaemonSweepReadsTheTownIntentRecords(t *testing.T) {
	t.Parallel()
	p := newTrackerPass(t, trackerPassRoutes)
	agents := filepath.Join(p.d.config.TownRoot, ".runtime", "agents")
	if err := os.MkdirAll(agents, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agents, "witness.json"), []byte(`{"work_bead":`), 0o644); err != nil {
		t.Fatal(err)
	}
	p.d.reaperOpenDBFn = func(string, time.Duration, time.Duration) (*beadsql.DB, error) {
		return openEmptySweepDB(t), nil
	}

	p.d.reapWispsInline(&WispReaperConfig{Databases: []string{"beads_db"}, DryRun: true}, 0, 0, 0, p.cycle)

	if logs := p.log.String(); !strings.Contains(logs, "reap error: read intent records: malformed intent record") {
		t.Errorf("log = %q, want the reap error the unreadable intent record causes, not any other reap failure", logs)
	}
}

// TestAgentBeadRetireDaemonSweepRefusesNoTownRoot: a daemon sweep with no town
// root cannot read the seats' intent records, so it refuses before the sweep
// rather than run without their protection (gt-arefvq).
func TestAgentBeadRetireDaemonSweepRefusesNoTownRoot(t *testing.T) {
	t.Parallel()
	p := newTrackerPass(t, trackerPassRoutes)
	p.d.config.TownRoot = ""

	p.d.reapWispsInline(&WispReaperConfig{Databases: []string{"beads_db"}}, 0, 0, 0, p.cycle)

	if s := p.scanStep(t); s.result != dogStepFailed || s.reason != "no town root" {
		t.Errorf("scan step = %+v, want it failed for the missing town root", s)
	}
	if logs := p.log.String(); !strings.Contains(logs, "refusing the sweep: no town root") {
		t.Errorf("log = %q, want the refusal to name the missing town root", logs)
	}
}
