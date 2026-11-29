package daemon

import (
	"bytes"
	"log"
	"testing"

	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

// parkRememberDaemon is a Daemon on root whose escalations are recorded and
// whose log is captured.
func parkRememberDaemon(t *testing.T, root string) (*Daemon, *notifyfake.Recorder, *bytes.Buffer) {
	t.Helper()
	rec, logs := notifyfake.New(), &bytes.Buffer{}
	return &Daemon{config: &Config{TownRoot: root}, notifier: rec, logger: log.New(logs, "", 0)}, rec, logs
}

// TestReconcilerParkRememberWritten: a written park remembers nothing and
// escalates nothing (gt-pqzv4x).
func TestReconcilerParkRememberWritten(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seedDutyRecord(t, root, parkDutiesAt)
	d, rec, _ := parkRememberDaemon(t, root)

	d.parkOrRemember([]string{"backup", "gc:gt"}, parkDutiesAt, "cycle failed")

	if d.unrecordedDuty("backup") || d.unrecordedDuty("gc:gt") {
		t.Fatalf("a written park remembered a duty")
	}
	if got := rec.Escalations(); len(got) != 0 {
		t.Errorf("escalations = %+v, want none", got)
	}
}

// TestReconcilerParkRememberWriteFails: a park that cannot be written
// remembers the duties, logs the error and escalates once (gt-pqzv4x).
func TestReconcilerParkRememberWriteFails(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seedDutyRecord(t, root, parkDutiesAt)
	d, rec, logs := parkRememberDaemon(t, root)

	d.parkOrRemember([]string{"no-such", "backup"}, parkDutiesAt, "cycle failed")

	if !d.unrecordedDuty("no-such") || !d.unrecordedDuty("backup") {
		t.Fatalf("failed park remembered no-such=%v backup=%v, want both",
			d.unrecordedDuty("no-such"), d.unrecordedDuty("backup"))
	}
	if !bytes.Contains(logs.Bytes(), []byte("park duty no-such")) {
		t.Errorf("log = %q, want the park error", logs.String())
	}
	if got := rec.Escalations(); len(got) != 1 || got[0].Escalation.Fingerprint != "duty-failed:unrecorded" {
		t.Fatalf("escalations = %+v, want one keyed duty-failed:unrecorded", got)
	}
}
