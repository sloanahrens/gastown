package daemon

import (
	"log"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
)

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

// awaitPatrolFlag polls a trigger's running flag down, bounded so a stuck reset fails.
func awaitPatrolFlag(t *testing.T, running *atomic.Bool) {
	t.Helper()
	for i := 0; running.Load(); i++ {
		if i == 1<<20 {
			t.Fatalf("%s: running flag still set after the pass panicked", t.Name())
		}
		runtime.Gosched()
	}
}

// assertPatrolPanicRecorded checks the one recorded panic is patrol:<name> (gt-5s29no).
func assertPatrolPanicRecorded(t *testing.T, d *Daemon, name string) {
	t.Helper()
	recs := d.heartbeatPanics.since(time.Time{})
	if len(recs) != 1 || recs[0].step != "patrol:"+name || recs[0].value != name+" probe boom" {
		t.Fatalf("%s: records = %+v, want one patrol:%s record holding the panic", t.Name(), recs, name)
	}
}
