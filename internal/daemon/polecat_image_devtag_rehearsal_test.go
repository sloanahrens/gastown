package daemon

import (
	"strings"
	"testing"
)

// TestPolecatImageDevTagSkippedInARehearsal: a rehearsal daemon touches no registry,
// moves no tag and files no escalation; without the marker the CI image is copied.
func TestPolecatImageDevTagSkippedInARehearsal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, log string
		rehearsal bool
	}{{"rehearsal", "dev tag step skipped", true}, {"not a rehearsal", "copied from", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ci, sandbox := newDevTagRegistryAt(devTagCIRepo), newDevTagRegistry()
			ci.addImage(devTagRevision, devTagRunningCommit)
			sandbox.addImage("dev", devTagOldCommit)
			d, n, logs := devTagSplitDaemon(t, ci, sandbox)
			d.config.SkipBuildCheckout = row.rehearsal

			d.publishPolecatDevTag()

			ciGets, ciPuts := ci.requests()
			sandboxGets, sandboxPuts := sandbox.requests()
			touched := len(ciGets)+len(ciPuts)+len(sandboxGets)+len(sandboxPuts) > 0
			if touched == row.rehearsal || containsString(sandboxPuts, "dev") == row.rehearsal || len(n.got()) != 0 || !strings.Contains(logs.String(), row.log) {
				t.Fatalf("rehearsal=%v: registries touched=%v, dev PUT=%v, escalations=%+v, log=%q", row.rehearsal, touched, containsString(sandboxPuts, "dev"), n.got(), logs.String())
			}
		})
	}
}
