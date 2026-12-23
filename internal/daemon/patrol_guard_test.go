package daemon

import (
	"context"
	"log"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/notify"
)

// alertSenderPanicNotifier's Escalate panics, standing in for a failed send.
type alertSenderPanicNotifier struct{ notify.Notifier }

func (alertSenderPanicNotifier) Escalate(context.Context, notify.Escalation) error {
	panic("send boom")
}

// A panic in an async alert sender is recovered and logged once, naming the key (gt-34q8yd).
func TestPatrolGuardAlertSenders(t *testing.T) {
	t.Parallel()
	t.Run("raiseDoltAlert", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var out lockedBuffer
			raiseDoltAlert(alertSenderPanicNotifier{}, "high", "dolt:crash-loop", "subject", "body", log.New(&out, "", 0).Printf)
			synctest.Wait()
			assertOneAlertSenderPanicLine(t, out.String(), "dolt:crash-loop")
		})
	})
	t.Run("escalateAlert", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var out lockedBuffer
			d := &Daemon{logger: log.New(&out, "", 0), notifier: alertSenderPanicNotifier{}}
			d.escalateAlert("jsonl:remote", "jsonl_git_backup", "message")
			synctest.Wait()
			assertOneAlertSenderPanicLine(t, escalateLogLines(out.String()), "jsonl:remote")
			recs := d.heartbeatPanics.since(time.Time{})
			if len(recs) != 1 || recs[0].step != "patrol:alert_sender" || recs[0].value != "send boom" {
				t.Fatalf("%s: records = %+v, want one patrol:alert_sender record holding the panic", t.Name(), recs)
			}
		})
	})
}

func assertOneAlertSenderPanicLine(t *testing.T, got, key string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], key) || !strings.Contains(lines[0], "send boom") {
		t.Fatalf("%s: log = %q, want one line naming %q and the panic value", t.Name(), got, key)
	}
}

// escalateLogLines keeps the escalate(<source>) lines of a log: the heartbeat
// step line that recording the panic adds is checked through the records.
func escalateLogLines(got string) string {
	var keep []string
	for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if strings.HasPrefix(line, "escalate(") {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n") + "\n"
}

// A panic under the guard is recovered, not re-raised, and recorded once as
// patrol:<name>, which the heartbeat-step-panic collector raises (gt-5s29no).
func TestRecoverPatrolPanicRecordsThePanic(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	d := &Daemon{logger: log.New(&lockedBuffer{}, "", 0), clock: clockwork.NewFakeClockAt(t0)}

	func() {
		defer d.recoverPatrolPanic("probe")
		panic("probe boom")
	}()

	recs := d.heartbeatPanics.since(t0.Add(-time.Hour))
	if len(recs) != 1 || recs[0].step != "patrol:probe" || recs[0].value != "probe boom" {
		t.Fatalf("%s: records = %+v, want one patrol:probe record holding the panic", t.Name(), recs)
	}
	items, err := (&attentionSources{d: d, now: t0}).collectHeartbeatStepPanic(t.Context())
	if err != nil || len(items) != 1 {
		t.Fatalf("%s: items = %+v, err = %v, want one item for the patrol panic", t.Name(), items, err)
	}
	if got, want := items[0].Key, "heartbeat-step-panic:patrol:probe"; got != want {
		t.Errorf("%s: Key = %q, want %q", t.Name(), got, want)
	}
}

// guardIteration recovers each panic and records it under patrol:<name> (gt-u3le78).
func TestGuardIterationRecoversEachPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := &Daemon{logger: log.New(&lockedBuffer{}, "", 0)}
		if d.guardIteration("probe", func() {}) || len(d.heartbeatPanics.since(time.Time{})) != 0 {
			t.Fatalf("%s: normal return reported a panic or recorded one", t.Name())
		}
		for _, v := range []string{"probe boom", "probe again"} {
			if !d.guardIteration("probe", func() { panic(v) }) {
				t.Fatalf("%s: panic %q was not reported as panicked", t.Name(), v)
			}
		}
		synctest.Wait()
		recs := d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 || recs[0].step != "patrol:probe" || recs[0].value != "probe again" {
			t.Fatalf("%s: records = %+v, want one patrol:probe record holding the second panic", t.Name(), recs)
		}
	})
}

// assertPatrolPanicRecorded checks the one recorded panic is patrol:<name> (gt-5s29no).
func assertPatrolPanicRecorded(t *testing.T, d *Daemon, name string) {
	t.Helper()
	recs := d.heartbeatPanics.since(time.Time{})
	if len(recs) != 1 || recs[0].step != "patrol:"+name || recs[0].value != name+" probe boom" {
		t.Fatalf("%s: records = %+v, want one patrol:%s record holding the panic", t.Name(), recs, name)
	}
}
