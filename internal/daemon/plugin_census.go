package daemon

import (
	"errors"
	"io/fs"
	"os"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dispatch"
)

// logPluginCensus logs one census line from the file a plugin's child wrote and
// removes it so no later run counts those calls (gt-jgs2hc); a file holding no
// calls is removed without a line. A missing file logs nothing; an unreadable
// one is named with its path and kept; one read but not removed is named, and
// its line is still logged once. The plugin runner calls it once a run ends
// (gt-2cbj58).
func logPluginCensus(townRoot, plugin string, logf func(format string, args ...any)) {
	logPluginCensusFile(dispatch.PluginCensusPath(townRoot, plugin), plugin, logf, os.Remove)
}

// logPluginCensusFile takes the path and remover so a test drives a file it
// reads but cannot remove.
func logPluginCensusFile(path, plugin string, logf func(format string, args ...any), remove func(string) error) {
	rows, err := beads.ReadCensusSink(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		logf("Handler: bd census (plugin %s): unreadable at %s: %v", plugin, path, err)
		return
	}
	if total := beads.CensusRowsTotal(rows); total > 0 {
		logf("Handler: bd census (plugin %s): total=%d %s", plugin, total, beads.CensusTopRows(rows))
	}
	if err := remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		logf("Handler: bd census (plugin %s): read but not removed: %s: %v", plugin, path, err)
	}
}
