package daemon

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

// These tests drive the stale-gc check through the recorder and a temp state
// file: the clock is gcTestNow, the databases come from a fake discovery, and
// no gt subprocess runs. The gate is `go test ./internal/daemon/ -run
// 'Maintenance|Attention|TownHealth'`.

// staleGCTestDaemon is a daemon whose alerts go to a recorder, on a town root
// the caller chooses (so a second daemon on the same root is a restart). The
// check's dispatch runs inline so a test sees its result as soon as the tick
// returns; the tests that pin the hand-off replace it.
func staleGCTestDaemon(t *testing.T, town string) (*Daemon, *notifyfake.Recorder) {
	t.Helper()
	rec := notifyfake.New()
	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: town}, notifier: rec}
	d.maint.dispatch = func(fn func()) { fn() }
	d.maint.gcExternal = func(*Daemon) (bool, string) { return false, "" }
	return d, rec
}

// discoverStaleGCDatabases is the fake discovery: these databases exist.
func discoverStaleGCDatabases(d *Daemon, dbs ...string) {
	d.maint.gcDatabases = func(string) ([]string, error) { return dbs, nil }
}

// tickList is the database list a tick takes, built as runScheduledMaintenance
// builds it: through backupDatabases on the tick's gcExternal answer, once. Each
// call is one tick, so a test that changes the fakes between ticks gets a fresh
// list each time.
func tickList(d *Daemon) func() ([]string, error) {
	external, _ := d.maintenance().gcExternal(d)
	return sync.OnceValues(func() ([]string, error) { return d.backupDatabases(external) })
}

func TestStaleMaintenanceGCs(t *testing.T) {
	t.Parallel()
	now := gcTestNow
	days := func(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }

	cases := []struct {
		name        string
		lastGC      map[string]time.Time
		databases   []string
		wantStale   []string
		wantCurrent []string
	}{
		{
			name:   "a gc inside the window is current",
			lastGC: map[string]time.Time{"gt": days(1)}, databases: []string{"gt"},
			wantCurrent: []string{"gt"},
		},
		{
			name:   "nine days is current",
			lastGC: map[string]time.Time{"gt": days(9)}, databases: []string{"gt"},
			wantCurrent: []string{"gt"},
		},
		{
			name:   "exactly the stale window is stale",
			lastGC: map[string]time.Time{"gt": now.Add(-maintenanceGCStaleAfter)}, databases: []string{"gt"},
			wantStale: []string{"gt"},
		},
		{
			name:   "eleven days is stale",
			lastGC: map[string]time.Time{"gt": days(11)}, databases: []string{"gt"},
			wantStale: []string{"gt"},
		},
		{
			name:   "a database with no gc of its own borrows a stale town's newest",
			lastGC: map[string]time.Time{"hq": days(12)}, databases: []string{"gt"},
			wantStale: []string{"gt"},
		},
		{
			name:   "a database with no gc of its own is current while the town gc's",
			lastGC: map[string]time.Time{"hq": days(2)}, databases: []string{"gt"},
			wantCurrent: []string{"gt"},
		},
		{
			name:   "a town with no gc recorded has no history to judge against",
			lastGC: map[string]time.Time{}, databases: []string{"gt"},
			wantCurrent: []string{"gt"},
		},
		{
			name:   "both readings at once",
			lastGC: map[string]time.Time{"gt": days(12), "hq": days(1)}, databases: []string{"gt", "hq"},
			wantStale: []string{"gt"}, wantCurrent: []string{"hq"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stale, current := staleMaintenanceGCs(now, tc.databases, maintenanceGCState{LastGC: tc.lastGC})
			if !slices.Equal(stale, tc.wantStale) {
				t.Errorf("stale = %v, want %v", stale, tc.wantStale)
			}
			if !slices.Equal(current, tc.wantCurrent) {
				t.Errorf("current = %v, want %v", current, tc.wantCurrent)
			}
		})
	}
}

func TestStaleGCMessageStatesTheReading(t *testing.T) {
	t.Parallel()
	last := gcTestNow.Add(-12 * 24 * time.Hour)

	got := staleGCMessage(gcTestNow, "gt", maintenanceGCState{LastGC: map[string]time.Time{"gt": last}})
	if !strings.Contains(got, "gt has had no completed gc for 12d") {
		t.Errorf("message = %q, want it to name gt and the 12d gap", got)
	}
	if strings.ContainsAny(got, "\r\n") {
		t.Errorf("message = %q; an escalation description is one line", got)
	}

	never := staleGCMessage(gcTestNow, "om", maintenanceGCState{LastGC: map[string]time.Time{"gt": last}})
	if !strings.Contains(never, "om has no completed gc recorded") {
		t.Errorf("message = %q, want the never-gc'd reading", never)
	}
}

// The acceptance: a database past the window raises its key, a stale reading
// raises once, and a completed gc clears it — including in a daemon that never
// raised it, which is what the state file's key set is for.
func TestCheckStaleMaintenanceGCRaisesOneKeyAndClearsItAfterAGc(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d, rec := staleGCTestDaemon(t, town)
	recordRun(t, d, "gt", 11, 100*mib) // stale
	recordRun(t, d, "hq", 1, 100*mib)  // current
	discoverStaleGCDatabases(d, "gt", "hq")

	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))

	esc := rec.Escalations()
	if len(esc) != 1 {
		t.Fatalf("escalations = %+v, want one for the stale database alone", esc)
	}
	got := esc[0].Escalation
	if want := doltGCStaleAlertKey("gt"); got.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", got.Fingerprint, want)
	}
	if got.Severity != maintenanceGCStaleAlertSeverity {
		t.Errorf("severity = %q, want %q", got.Severity, maintenanceGCStaleAlertSeverity)
	}
	if !strings.HasPrefix(got.Description, maintenanceGCAlertSource+": gt ") {
		t.Errorf("description = %q, want it to lead with the source and the database", got.Description)
	}

	// A second tick on the same reading raises nothing more: gt escalate
	// records a repeat, one Dolt write per call.
	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))
	if n := len(rec.Escalations()); n != 1 {
		t.Errorf("escalations after a second tick = %d, want 1", n)
	}
	if n := len(rec.Clears()); n != 0 {
		t.Errorf("clears while the database is stale = %d, want 0", n)
	}

	// The key is on disk, so a restarted daemon still knows it is open.
	st, err := loadMaintenanceGCState(town)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if !st.StaleGCAlerts[doltGCStaleAlertKey("gt")] {
		t.Errorf("state file holds %v, want the raised key", st.StaleGCAlerts)
	}

	// A new process on the same town does not raise it again...
	d2, rec2 := staleGCTestDaemon(t, town)
	discoverStaleGCDatabases(d2, "gt", "hq")
	d2.checkStaleMaintenanceGC(gcTestNow, tickList(d2))
	if n := len(rec2.Escalations()); n != 0 {
		t.Errorf("a restarted daemon re-raised the open key: %+v", rec2.Escalations())
	}

	// ...and clears it once gt's gc completes, which is the evidence the old
	// process never got to see.
	if err := recordMaintenanceGCRun(town, "gt", gcMeasure{total: 633 * mib}, gcMeasure{total: 480 * mib}, gcTestNow); err != nil {
		t.Fatalf("record gc: %v", err)
	}
	d2.checkStaleMaintenanceGC(gcTestNow, tickList(d2))

	clears := rec2.Clears()
	if len(clears) != 1 || !slices.Equal(clears[0].Fingerprints, []string{doltGCStaleAlertKey("gt")}) {
		t.Fatalf("clears = %+v, want one for gt", clears)
	}
	st, err = loadMaintenanceGCState(town)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if st.StaleGCAlerts[doltGCStaleAlertKey("gt")] {
		t.Errorf("state file still holds the cleared key: %v", st.StaleGCAlerts)
	}
	d2.checkStaleMaintenanceGC(gcTestNow, tickList(d2))
	if n := len(rec2.Escalations()); n != 0 {
		t.Errorf("the cleared database raised again: %+v", rec2.Escalations())
	}
}

// A file that parses but holds nothing the daemon writes ({}) is unreadable here
// too: the check raises the one unreadable-state item and judges no database
// (gt-u43s2r).
func TestCheckStaleMaintenanceGCEmptyObjectStateIsTheUnreadableItem(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d, rec := staleGCTestDaemon(t, town)
	discoverStaleGCDatabases(d, "gt", "hq")
	path := maintenanceGCStatePath(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))

	if esc := rec.Escalations(); len(esc) != 1 || esc[0].Escalation.Fingerprint != doltGCStateUnreadableAlertKey {
		t.Fatalf("escalations = %+v, want the one unreadable-state item", esc)
	}
}

func TestCheckStaleMaintenanceGCUnreadableStateIsOneItem(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d, rec := staleGCTestDaemon(t, town)
	discoverStaleGCDatabases(d, "gt", "hq", "om")
	path := maintenanceGCStatePath(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))

	esc := rec.Escalations()
	if len(esc) != 1 {
		t.Fatalf("escalations = %+v, want one item for the unreadable file", esc)
	}
	if got := esc[0].Escalation.Fingerprint; got != doltGCStateUnreadableAlertKey {
		t.Errorf("fingerprint = %q, want %q", got, doltGCStateUnreadableAlertKey)
	}
	// One item, not one per database, and nothing is cleared: no database's
	// age was judged.
	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))
	if n := len(rec.Escalations()); n != 1 {
		t.Errorf("escalations after a second tick = %d, want 1", n)
	}
	if n := len(rec.Clears()); n != 0 {
		t.Errorf("clears while the state file is unreadable = %d, want 0", n)
	}

	// The file reads again: the item closes and no stale key was left behind.
	if err := recordMaintenanceGCRun(town, "gt", gcMeasure{}, gcMeasure{}, gcTestNow); err != nil {
		t.Fatalf("record gc: %v", err)
	}
	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))

	clears := rec.Clears()
	if len(clears) != 1 || !slices.Equal(clears[0].Fingerprints, []string{doltGCStateUnreadableAlertKey}) {
		t.Fatalf("clears = %+v, want one for the unreadable-state item", clears)
	}
	if n := len(rec.Escalations()); n != 1 {
		t.Errorf("escalations = %d, want no stale key raised over the unreadable read", n)
	}
}

// A key whose database is dropped from the data dir has no gc that could ever
// close it, so the tick closes it instead of holding it open forever.
func TestCheckStaleMaintenanceGCClosesAKeyWhoseDatabaseIsDropped(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d, rec := staleGCTestDaemon(t, town)
	recordRun(t, d, "gt", 12, 100*mib)
	recordRun(t, d, "hq", 1, 100*mib)
	discoverStaleGCDatabases(d, "gt", "hq")

	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))
	if n := len(rec.Escalations()); n != 1 {
		t.Fatalf("escalations = %+v, want one for gt", rec.Escalations())
	}

	discoverStaleGCDatabases(d, "hq") // gt's database is gone
	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))

	clears := rec.Clears()
	if len(clears) != 1 || !slices.Equal(clears[0].Fingerprints, []string{doltGCStaleAlertKey("gt")}) {
		t.Fatalf("clears = %+v, want one for the dropped gt", clears)
	}
	st, err := loadMaintenanceGCState(town)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if len(st.StaleGCAlerts) != 0 {
		t.Errorf("state file still holds %v, want no key", st.StaleGCAlerts)
	}
}

// The check rides the existing tick: a stale database is named on the tick that
// runs its gc, and the key closes on the tick after it completed. This is the
// wiring guard for a refactor that drops the call.
func TestScheduledMaintenanceTickCarriesTheStaleGCAlert(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d, rec := staleGCTestDaemon(t, town)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"gt": {633 * mib, 300 * mib}}
	f.shrinkTo = map[string]gcMeasure{"gt": {480 * mib, 307 * mib}}
	recordRun(t, d, "gt", 12, 300*mib)
	d.patrolConfig = gcModeConfig()

	dueCycleTick(t, d)

	esc := rec.Escalations()
	if len(esc) != 1 || esc[0].Escalation.Fingerprint != doltGCStaleAlertKey("gt") {
		t.Fatalf("escalations on the tick = %+v, want one for gt", esc)
	}
	if got := strings.Join(f.gcCalls, ","); got != "gt" {
		t.Errorf("gc calls = %q, want gt", got)
	}

	// The cycle recorded gt's gc, so the tick after it closes the key.
	d.runScheduledMaintenance()

	var staleClears []notifyfake.Call
	for _, c := range rec.Clears() {
		if slices.Equal(c.Fingerprints, []string{doltGCStaleAlertKey("gt")}) {
			staleClears = append(staleClears, c)
		}
	}
	if len(staleClears) != 1 {
		t.Fatalf("clears = %+v, want one for gt after its gc", rec.Clears())
	}
}

// On an external server the tick's stale-gc check lists the server once and
// raises the stale database's key, and the cycle the reconciler starts lists it
// once more for its own list and gc's the stale database: the check's list is
// taken in runScheduledMaintenance and the start's in reconcilerCycleList.
func TestScheduledMaintenanceTickListsServerOnce(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d, rec := staleGCTestDaemon(t, town)
	f := withGCFakes(t, d)
	f.serverDBs = []string{"gt", "hq"}
	d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }
	recordRun(t, d, "gt", 12, 300*mib)
	recordRun(t, d, "hq", 1, 300*mib)
	d.patrolConfig = gcModeConfig()

	dueCycleTick(t, d)

	if f.serverCalls != 2 {
		t.Errorf("the check and the start each list the server once: server listed %d times, want 2", f.serverCalls)
	}
	if esc := rec.Escalations(); len(esc) != 1 || esc[0].Escalation.Fingerprint != doltGCStaleAlertKey("gt") {
		t.Fatalf("escalations on the tick = %+v, want one for the stale gt", esc)
	}
	if !slices.Contains(f.gcCalls, "gt") {
		t.Errorf("gc calls = %v, want the cycle to gc the stale gt", f.gcCalls)
	}
}

// stuckEscalateNotifier is a notifier whose escalations hang, as gt escalate
// does against a slow Dolt, until release is closed. entered gets one value per
// Escalate call that starts.
type stuckEscalateNotifier struct {
	notify.Notifier
	entered chan struct{}
	release chan struct{}
}

func (n *stuckEscalateNotifier) Escalate(ctx context.Context, e notify.Escalation) error {
	n.entered <- struct{}{}
	select {
	case <-n.release:
		return n.Notifier.Escalate(ctx, e)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// The run loop must not wait on the alerts: with escalations that hang, a tick
// over several stale databases returns at once, the delivery carries on off the
// loop, and a tick that arrives while it is still stuck starts nothing beside
// it (gt-3v0sf).
func TestCheckStaleMaintenanceGCDoesNotWaitOnEscalations(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d, rec := staleGCTestDaemon(t, town)
	// The production dispatch, a goroutine, with a count of what it started and
	// a signal for each one that finished. A hang here is caught by the gate's
	// -timeout: the unit tier allows no timers.
	var dispatched atomic.Int32
	finished := make(chan struct{}, 4)
	d.maint.dispatch = func(fn func()) {
		dispatched.Add(1)
		go func() {
			fn()
			finished <- struct{}{}
		}()
	}
	stuck := &stuckEscalateNotifier{Notifier: rec, entered: make(chan struct{}, 16), release: make(chan struct{})}
	d.notifier = stuck
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(stuck.release) }) }
	t.Cleanup(release)
	for _, db := range []string{"gt", "hq", "om"} {
		recordRun(t, d, db, 12, 100*mib)
	}
	discoverStaleGCDatabases(d, "gt", "hq", "om")

	// The tick returns while the first escalation is still stuck: had it waited
	// on the delivery, this call would never come back.
	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))
	<-stuck.entered // The delivery is under way, off this goroutine.

	// Still stuck on the first alert: this tick starts no second delivery.
	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))
	if n := dispatched.Load(); n != 1 {
		t.Errorf("dispatched %d deliveries across two ticks, want 1", n)
	}
	if n := len(stuck.entered); n != 0 {
		t.Errorf("a tick during a stuck delivery started %d more escalation(s), want 0", n)
	}

	release()
	<-finished
	if n := len(rec.Escalations()); n != 3 {
		t.Errorf("escalations = %d, want one per stale database (3)", n)
	}
}

// A raise that fails is not recorded open, so the next tick retries it; one that
// landed is not raised again while it is open.
func TestCheckStaleMaintenanceGCRetriesAFailedRaiseOnALaterTick(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d, rec := staleGCTestDaemon(t, town)
	recordRun(t, d, "gt", 12, 100*mib)
	discoverStaleGCDatabases(d, "gt")

	rec.Fail(notifyfake.KindEscalate, errors.New("dolt is slow"))
	// The retry backoff (1s, then 2s) sleeps on the daemon clock, which is the
	// real one for a Daemon a test built by hand: drive a fake clock through it
	// so the three failed attempts cost no wall time, as the raised state below
	// is what this test is about (gt-2nh54).
	clk := newFixedClock()
	d.clock = clk
	runOnClock(t, clk, time.Second, func() { d.checkStaleMaintenanceGC(gcTestNow, tickList(d)) })
	st, err := loadMaintenanceGCState(town)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if st.StaleGCAlerts[doltGCStaleAlertKey("gt")] {
		t.Fatalf("a raise that failed was recorded open: %v", st.StaleGCAlerts)
	}

	rec.Fail(notifyfake.KindEscalate, nil)
	before := len(rec.Escalations())
	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))
	if got := len(rec.Escalations()) - before; got != 1 {
		t.Fatalf("the next tick raised %d alert(s), want the retry", got)
	}
	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))
	if got := len(rec.Escalations()) - before; got != 1 {
		t.Errorf("an open alert was raised again: %d raises since the retry", got)
	}
}

// On an external server the stale check lists the databases from the server.
func TestCheckStaleMaintenanceGCExternalServer(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d, rec := staleGCTestDaemon(t, town)
	d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }
	d.maint.gcDatabases = func(string) ([]string, error) { return nil, errors.New("no data dir") }
	d.maint.serverDatabases = func(*Daemon) ([]string, error) { return []string{"gt", "hq"}, nil }
	recordRun(t, d, "gt", 11, 100*mib)
	recordRun(t, d, "hq", 1, 100*mib)

	d.checkStaleMaintenanceGC(gcTestNow, tickList(d))

	if esc := rec.Escalations(); len(esc) != 1 || esc[0].Escalation.Fingerprint != doltGCStaleAlertKey("gt") {
		t.Fatalf("escalations = %+v, want one for the stale gt alone", esc)
	}
}

// A list that fails or comes back empty raises and clears nothing, so an open
// key stays open, and the tick logs one line.
func TestCheckStaleMaintenanceGCUnlistableDatabases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		list func(*Daemon) ([]string, error)
		want string
	}{
		{"a failed list", func(*Daemon) ([]string, error) { return nil, errors.New("dolt is unreachable") }, "dolt is unreachable"},
		{"an empty list", func(*Daemon) ([]string, error) { return nil, nil }, "found no databases"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			d, rec := staleGCTestDaemon(t, town)
			d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }
			d.maint.serverDatabases = func(*Daemon) ([]string, error) { return []string{"gt"}, nil }
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			recordRun(t, d, "gt", 11, 100*mib)
			d.checkStaleMaintenanceGC(gcTestNow, tickList(d)) // raises gt's key

			d.maint.serverDatabases = tc.list
			d.checkStaleMaintenanceGC(gcTestNow, tickList(d))

			if esc, clr := len(rec.Escalations()), len(rec.Clears()); esc != 1 || clr != 0 {
				t.Errorf("escalations = %d, clears = %d on the unlistable tick, want 1 and 0", esc, clr)
			}
			st, err := loadMaintenanceGCState(town)
			if err != nil || !st.StaleGCAlerts[doltGCStaleAlertKey("gt")] {
				t.Errorf("open key gone or state unreadable (err %v): %v", err, st.StaleGCAlerts)
			}
			if got := logs.String(); !strings.Contains(got, "scheduled_maintenance: stale-gc check cannot list databases: "+tc.want) {
				t.Errorf("log = %q, want the unlistable line naming %q", got, tc.want)
			}
		})
	}
}
