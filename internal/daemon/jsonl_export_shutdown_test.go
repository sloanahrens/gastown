package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// errExportKilled is what a dolt child reports once the daemon kills it. The
// cycle decides on the daemon's context, so the test does not depend on it.
var errExportKilled = errors.New("signal: killed")

// TestJSONLExportShutdown: a cycle the daemon's shutdown cancels during its
// exports raises no export alert and clears none, because the exports it
// canceled are not failures of their databases (gt-tlahhv). An export that
// fails with the context live still raises the alert. A canceled cycle also
// records no run, so the restarted daemon backs up at once (gt-bv5wx5); a
// cycle that ran to its end does record one.
func TestJSONLExportShutdown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		failing   map[string]bool
		cancelDB  string
		wantAlert bool
		wantRun   bool
	}{
		{name: "every export canceled", cancelDB: "hq"},
		{name: "one export succeeded, then one canceled", cancelDB: "gt"},
		{name: "an export fails with the context live", failing: map[string]bool{"hq": true}, wantAlert: true, wantRun: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			faults := &partialExportFaults{failing: tc.failing}
			d, rec := partialExportDaemon(t, faults)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d.ctx = ctx

			// The first export to run cancels the daemon's context when it is
			// the database named here, and returns the error a killed dolt child
			// does. Every export after the cancellation fails the same way, as a
			// dolt child started under the canceled context does.
			exports := 0
			export := d.jsonlExportFn
			d.jsonlExportFn = func(db, repo, dataDir string, scrub bool) (int, error) {
				exports++
				if db == tc.cancelDB {
					cancel()
				}
				if ctx.Err() != nil {
					return 0, errExportKilled
				}
				return export(db, repo, dataDir, scrub)
			}

			d.syncJsonlGitBackup()

			if exports != 2 {
				t.Fatalf("the cycle ran %d export(s), want both databases attempted", exports)
			}
			if got := d.jsonlGitBackupRun.last(); got.IsZero() == tc.wantRun {
				t.Errorf("jsonlGitBackupRun.last() = %v, want a recorded run = %v", got, tc.wantRun)
			}
			if tc.wantAlert {
				open := rec.OpenEscalations(alertKeyJSONLExport)
				if len(open) != 1 {
					t.Fatalf("open %s escalations = %+v, want one", alertKeyJSONLExport, open)
				}
				listed, _ := exportAlertFailures(t, open[0].Reason)
				if !slices.Equal(listed, []string{"hq"}) {
					t.Errorf("escalation reason = %q lists %v as failing, want [hq]", open[0].Reason, listed)
				}
				return
			}
			for _, c := range rec.Escalations() {
				if c.Escalation.Fingerprint == alertKeyJSONLExport {
					t.Errorf("a cycle stopped by shutdown raised %s: %q", alertKeyJSONLExport, c.Escalation.Reason)
				}
			}
			for _, c := range rec.Clears() {
				if slices.Contains(c.Fingerprints, alertKeyJSONLExport) {
					t.Errorf("a cycle stopped by shutdown cleared %s (reason %q)", alertKeyJSONLExport, c.Reason)
				}
			}
		})
	}
}
