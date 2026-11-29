package daemon

import (
	"context"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dispatch"
)

// TestPluginCensusHook: the hook built for a town root logs the plugin's
// census line from the file its child wrote and consumes it (gt-ngeejy).
func TestPluginCensusHook(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := beads.WriteCensusSink(dispatch.PluginCensusPath(town, "town-metrics"), []beads.CensusRow{
		{Verb: "comments", Caller: "metricsHour", Count: 2903},
		{Verb: "list", Caller: "snapshot", Count: 7},
	}); err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0)}
	d.pluginCensusHook(town)("town-metrics")
	want := "Handler: bd census (plugin town-metrics): total=2910 top: comments@metricsHour=2903 list@snapshot=7"
	if n := strings.Count(logs.String(), want); n != 1 {
		t.Errorf("logged the census line %d times, want once:\n%s", n, logs.String())
	}
}

// TestPluginCensusHookWiresStartScriptPlugin: the hooks startScriptPlugin
// builds carry the census hook, so a finished run logs and removes the
// child's census file (gt-ngeejy). The fake CLI seam starts no process.
func TestPluginCensusHookWiresStartScriptPlugin(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := beads.WriteCensusSink(dispatch.PluginCensusPath(town, "wire"), []beads.CensusRow{
		{Verb: "list", Caller: "run", Count: 3},
	}); err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0), ctx: context.Background(), execCmd: newFakeCLI(nil).run}
	d.startScriptPlugin(scriptPlugin(t, "wire", "exit 0\n"), &fakeRecorder{})
	d.scripts.wait()
	want := "Handler: bd census (plugin wire): total=3 top: list@run=3"
	if n := strings.Count(logs.String(), want); n != 1 {
		t.Errorf("logged the census line %d times, want once:\n%s", n, logs.String())
	}
	if _, err := os.Stat(dispatch.PluginCensusPath(town, "wire")); !os.IsNotExist(err) {
		t.Errorf("census file still present after the run: %v", err)
	}
}
