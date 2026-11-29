package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dispatch"
)

// TestPluginCensusLine: rows log as one line and are removed, an unreadable
// file is named with its path and kept, no file logs nothing, and an
// unremovable one still logs its line once (gt-jgs2hc).
func TestPluginCensusLine(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := beads.WriteCensusSink(dispatch.PluginCensusPath(town, "town-metrics"), []beads.CensusRow{
		{Verb: "comments", Caller: "cmd.metricsHour", Count: 2903},
		{Verb: "list", Caller: "cmd.snapshot", Count: 7},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dispatch.PluginCensusPath(town, "unreadable"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := beads.WriteCensusSink(dispatch.PluginCensusPath(town, "remove-fails"), []beads.CensusRow{
		{Verb: "comments", Caller: "cmd.metricsHour", Count: 5},
	}); err != nil {
		t.Fatal(err)
	}

	for i, tc := range []struct {
		plugin, want, want2 string
		wantLines           int
		kept                bool
		removeErr           error
	}{
		{plugin: "town-metrics", want: "Handler: bd census (plugin town-metrics): total=2910 top: comments@cmd.metricsHour=2903 list@cmd.snapshot=7", wantLines: 1},
		{plugin: "unreadable", want: "unreadable at " + dispatch.PluginCensusPath(town, "unreadable"), wantLines: 1, kept: true},
		{plugin: "missing", wantLines: 0},
		{plugin: "remove-fails", want: "read but not removed", want2: "total=5", wantLines: 2, kept: true, removeErr: errors.New("device busy")},
		{plugin: "remove-fails", want: "total=5", wantLines: 1, kept: true, removeErr: fs.ErrNotExist},
	} {
		t.Run(fmt.Sprintf("%s-%d", tc.plugin, i), func(t *testing.T) {
			var lines []string
			logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
			path := dispatch.PluginCensusPath(town, tc.plugin)
			if tc.removeErr != nil {
				logPluginCensusFile(path, tc.plugin, logf, func(string) error { return tc.removeErr })
			} else {
				logPluginCensus(town, tc.plugin, logf)
			}
			if len(lines) != tc.wantLines {
				t.Fatalf("%s: logged %q, want %d line(s)", tc.plugin, lines, tc.wantLines)
			}
			if tc.want != "" && countContaining(lines, tc.want) != 1 {
				t.Errorf("%s: lines %q do not hold %q once", tc.plugin, lines, tc.want)
			}
			if tc.want2 != "" && countContaining(lines, tc.want2) != 1 {
				t.Errorf("%s: lines %q do not hold %q once", tc.plugin, lines, tc.want2)
			}
			if _, err := os.Stat(path); (err == nil) != tc.kept {
				t.Errorf("%s: kept=%v, want %v", tc.plugin, err == nil, tc.kept)
			}
		})
	}
}
