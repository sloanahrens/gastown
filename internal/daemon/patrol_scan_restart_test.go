package daemon

import (
	"bytes"
	"errors"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// restartFailureOutput is what a failed `gt session restart` writes: the
// child's own error line, then the usage block cobra prints after it. The
// block's last line is a flag description, and a daemon that kept only the
// last line logged that instead of the cause (gt-6hhp8).
const restartFailureOutput = `Starting session for gastown/goose...
Error: starting session: pushing polecat branch: refused: non-fast-forward
Usage:
  gt session restart <rig>/<polecat> [flags]

Flags:
  -f, --force                  Force immediate shutdown
      --requested-by string   Caller performing an automated restart (e.g. "daemon/patrol-scan"); recorded in the town log wake line
`

// A failed restart's error carries the child's own reason, not the tail of
// the usage block that follows it in the child's output (gt-6hhp8).
func TestPatrolScanRestartReportsTheChildsErrorLine(t *testing.T) {
	t.Parallel()
	gt := newFakeCLI(cliBySub(map[string]cliReply{
		"session restart": {code: 1, stderr: restartFailureOutput},
	}))
	d := &Daemon{
		logger:  discardLogger,
		config:  &Config{TownRoot: t.TempDir()},
		gtPath:  "gt",
		execCmd: gt.run,
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			PatrolScan: &PatrolScanConfig{Enabled: true, Rigs: []string{"gastown"}},
		}},
	}

	err := d.restartPolecatSession(supervisor.SeatFor("gastown", constants.RolePolecat, "goose"))
	if err == nil {
		t.Fatal("restart of a gt that exited non-zero = success, want its error")
	}
	msg := err.Error()
	const want = "gt session restart gastown/goose: exit status 1: starting session: pushing polecat branch: refused: non-fast-forward"
	if !strings.HasSuffix(msg, want) {
		t.Errorf("restart error = %q, want it to end %q", msg, want)
	}
	for _, usage := range []string{"Usage:", "--requested-by", "Force immediate shutdown"} {
		if strings.Contains(msg, usage) {
			t.Errorf("restart error carries usage text %q: %q", usage, msg)
		}
	}
}

// A child whose error spans lines, as a refused push does, has every line in
// the log line, joined with " | ", and not the usage block after them
// (gt-0361s2).
func TestPatrolScanRestartJoinsEveryLineOfTheChildsError(t *testing.T) {
	t.Parallel()
	const output = `Starting session for gastown/toast...
Error: preparing openshell session for toast: pushing polecat/toast/gt-3lvcjz.4 to forgejo: git push: To http://forgejo:3000/alice/gastown.git
 ! [rejected]        polecat/toast/gt-3lvcjz.4 -> polecat/toast/gt-3lvcjz.4 (non-fast-forward)
error: failed to push some refs to 'http://forgejo:3000/alice/gastown.git'
Usage:
  gt session restart <rig>/<polecat> [flags]
`
	gt := newFakeCLI(cliBySub(map[string]cliReply{
		"session restart": {code: 1, stderr: output},
	}))
	d := &Daemon{
		logger:  discardLogger,
		config:  &Config{TownRoot: t.TempDir()},
		gtPath:  "gt",
		execCmd: gt.run,
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			PatrolScan: &PatrolScanConfig{Enabled: true, Rigs: []string{"gastown"}},
		}},
	}

	err := d.restartPolecatSession(supervisor.SeatFor("gastown", constants.RolePolecat, "toast"))
	if err == nil {
		t.Fatal("restart of a gt that exited non-zero = success, want its error")
	}
	const want = "preparing openshell session for toast: pushing polecat/toast/gt-3lvcjz.4 to forgejo: git push: " +
		"To http://forgejo:3000/alice/gastown.git | " +
		"! [rejected]        polecat/toast/gt-3lvcjz.4 -> polecat/toast/gt-3lvcjz.4 (non-fast-forward) | " +
		"error: failed to push some refs to 'http://forgejo:3000/alice/gastown.git'"
	if !strings.HasSuffix(err.Error(), want) {
		t.Errorf("restart error = %q, want it to end %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "Usage:") {
		t.Errorf("restart error carries the usage block: %q", err.Error())
	}
}

// The error is its paragraph: the lines after a blank line are not the cause,
// so a child that prints a tail after its error without a usage block has only
// the error's own lines logged (gt-0361s2).
func TestPatrolScanRestartStopsTheErrorAtItsBlankLine(t *testing.T) {
	t.Parallel()
	const output = `Error: starting session: pushing polecat branch: refused: non-fast-forward

goroutine 1 [running]:
main.trailing()
	/tmp/trailing.go:12 +0x1d
`
	gt := newFakeCLI(cliBySub(map[string]cliReply{
		"session restart": {code: 1, stderr: output},
	}))
	d := &Daemon{
		logger:  discardLogger,
		config:  &Config{TownRoot: t.TempDir()},
		gtPath:  "gt",
		execCmd: gt.run,
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			PatrolScan: &PatrolScanConfig{Enabled: true, Rigs: []string{"gastown"}},
		}},
	}

	err := d.restartPolecatSession(supervisor.SeatFor("gastown", constants.RolePolecat, "toast"))
	if err == nil {
		t.Fatal("restart of a gt that exited non-zero = success, want its error")
	}
	const want = "exit status 1: starting session: pushing polecat branch: refused: non-fast-forward"
	if !strings.HasSuffix(err.Error(), want) {
		t.Errorf("restart error = %q, want it to end %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "goroutine") {
		t.Errorf("restart error carries the output after the blank line: %q", err.Error())
	}
}

// A seat whose restart fails with the same cause on two consecutive patrol
// scans raises one escalation naming the seat and the cause, keeps it to one
// however many scans follow, and clears it when a restart succeeds (gt-6hhp8).
func TestPatrolScanRestartEscalatesASeatThatKeepsFailing(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	rec := notifyfake.New()

	failure := errors.New("restarting gastown/goose: gt session restart gastown/goose: exit status 1: " +
		"starting session: pushing polecat branch: refused: non-fast-forward")
	var stillFailing error = failure
	d := &Daemon{
		logger:           discardLogger,
		config:           &Config{TownRoot: town},
		notifier:         rec,
		prefixRegistryFn: rigPrefixes("gastown"),
	}
	d.supervisor = supervisor.New(supervisor.Options{
		TownRoot: town,
		Budget:   10,
		Prefixes: rigPrefixes("gastown")(),
		Restart:  func(supervisor.Seat) error { return stillFailing },
		Logf:     func(string, ...any) {},
	})
	h := &patrolScanHost{d: d}
	const key = "patrol-restart:gastown/goose"

	// One failure is not a streak: the seat may simply recover.
	if err := h.Restart("gastown", "goose", "patrol scan: dead"); err == nil {
		t.Fatal("restart answered success, want the executor's failure")
	}
	if got := rec.Escalations(); len(got) != 0 {
		t.Fatalf("escalations after one failed restart = %+v, want none", got)
	}

	// The same cause on the next scan is escalated, once.
	if err := h.Restart("gastown", "goose", "patrol scan: dead"); err == nil {
		t.Fatal("second restart answered success, want the executor's failure")
	}
	got := rec.Escalations()
	if len(got) != 1 {
		t.Fatalf("escalations = %+v, want one", got)
	}
	if fp := got[0].Escalation.Fingerprint; fp != key {
		t.Errorf("escalation fingerprint = %q, want %q", fp, key)
	}
	if reason := got[0].Escalation.Reason; !strings.Contains(reason, "gastown/goose") ||
		!strings.Contains(reason, "refused: non-fast-forward") {
		t.Errorf("escalation reason = %q, want the seat and the cause named", reason)
	}
	// The run the alert describes has two scans, and the text says so.
	if reason := got[0].Escalation.Reason; !strings.Contains(reason, "on 2 consecutive scans") {
		t.Errorf("escalation reason = %q, want it to name 2 consecutive scans", reason)
	}

	// A third consecutive failure reports the same condition: one escalation,
	// not a new one per scan.
	if err := h.Restart("gastown", "goose", "patrol scan: dead"); err == nil {
		t.Fatal("third restart answered success, want the executor's failure")
	}
	if n := len(rec.Escalations()); n != 1 {
		t.Errorf("escalations after three failed restarts = %d, want 1", n)
	}

	// A restart that succeeds clears it.
	stillFailing = nil
	if err := h.Restart("gastown", "goose", "patrol scan: dead"); err != nil {
		t.Fatalf("restart answered %v, want success", err)
	}
	cleared := slices.ContainsFunc(rec.Clears(), func(c notifyfake.Call) bool {
		return slices.Contains(c.Fingerprints, key)
	})
	if !cleared {
		t.Errorf("clears = %+v, want one naming %q", rec.Clears(), key)
	}
}

// A failure whose cause changes starts a new streak: the second scan with the
// new cause is what escalates, and the cause it names is the new one.
func TestPatrolScanRestartEscalatesOnlyARepeatedCause(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	rec := notifyfake.New()

	first := errors.New("restarting gastown/goose: gt session restart gastown/goose: exit status 1: push refused")
	second := errors.New("restarting gastown/goose: gt session restart gastown/goose: exit status 1: tmux server gone")
	var stillFailing error
	d := &Daemon{
		logger:           discardLogger,
		config:           &Config{TownRoot: town},
		notifier:         rec,
		prefixRegistryFn: rigPrefixes("gastown"),
	}
	d.supervisor = supervisor.New(supervisor.Options{
		TownRoot: town,
		Budget:   10,
		Prefixes: rigPrefixes("gastown")(),
		Restart:  func(supervisor.Seat) error { return stillFailing },
		Logf:     func(string, ...any) {},
	})
	h := &patrolScanHost{d: d}

	stillFailing = first
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	stillFailing = second
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	if got := rec.Escalations(); len(got) != 0 {
		t.Fatalf("two different causes escalated after one scan each: %+v", got)
	}
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	got := rec.Escalations()
	if len(got) != 1 {
		t.Fatalf("escalations = %+v, want one for the repeated cause", got)
	}
	if reason := got[0].Escalation.Reason; !strings.Contains(reason, "tmux server gone") {
		t.Errorf("escalation reason = %q, want the repeated cause", reason)
	}
}

// newPatrolRestartDaemon builds a daemon whose supervisor runs restart in
// place of the real executor, with the restart budget set by the test.
func newPatrolRestartDaemon(t *testing.T, budget int, restart func(supervisor.Seat) error) (*Daemon, *notifyfake.Recorder) {
	t.Helper()
	rec := notifyfake.New()
	return newPatrolRestartDaemonOn(t, rec, budget, restart), rec
}

// newPatrolRestartDaemonOn is newPatrolRestartDaemon delivering into an
// existing recorder: a test that restarts the daemon runs the new process
// against the same town, where the escalations it inherits were filed.
func newPatrolRestartDaemonOn(t *testing.T, rec *notifyfake.Recorder, budget int, restart func(supervisor.Seat) error) *Daemon {
	t.Helper()
	town := t.TempDir()
	d := &Daemon{
		logger:           discardLogger,
		config:           &Config{TownRoot: town},
		notifier:         rec,
		prefixRegistryFn: rigPrefixes("gastown"),
	}
	d.supervisor = supervisor.New(supervisor.Options{
		TownRoot: town,
		Budget:   budget,
		Prefixes: rigPrefixes("gastown")(),
		Restart:  restart,
		Logf:     func(string, ...any) {},
	})
	return d
}

// A patrol restart leaves the seat's recorded agent where it was: the restart
// carries the seat's identity forward, so the executor that starts the session
// finds the agent the seat was slung on, and the intent record names the same
// agent once the executor has run (gt-gl6o0v).
//
// The production executor is `gt session restart`, a subprocess a unit test
// cannot run. Its start reads the agent from this same record
// (restartPolecatOnSlungAgent, pinned in internal/cmd), so the executor here
// reads the record at the point the start would. This pins the restart's
// record write; it does not reproduce the reported "–" after a restart, which
// was not seen in the record.
func TestPatrolScanRestartKeepsTheSeatsAgent(t *testing.T) {
	t.Parallel()
	var d *Daemon
	ran := 0
	seenByExecutor := ""
	d, _ = newPatrolRestartDaemon(t, 10, func(s supervisor.Seat) error {
		ran++
		rec, err := intent.Read(d.config.TownRoot, supervisor.IntentSeat(s))
		if err != nil {
			return err
		}
		seenByExecutor = rec.Agent
		return nil
	})
	seat := supervisor.IntentSeat(supervisor.SeatIn(d.prefixRegistry(), "gastown", constants.RolePolecat, "nux"))
	if err := intent.MarkSlung(d.config.TownRoot, seat, "claude-haiku", "gt sling", time.Now()); err != nil {
		t.Fatalf("MarkSlung: %v", err)
	}

	h := &patrolScanHost{d: d}
	if err := h.Restart("gastown", "nux", "dead"); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if ran != 1 {
		t.Fatalf("the restart executor ran %d times, want 1", ran)
	}
	if seenByExecutor != "claude-haiku" {
		t.Errorf("the executor that starts the session read agent %q, want claude-haiku", seenByExecutor)
	}
	rec, err := intent.Read(d.config.TownRoot, seat)
	if err != nil {
		t.Fatalf("reading the seat record: %v", err)
	}
	if rec.Agent != "claude-haiku" {
		t.Errorf("the restart left the seat's agent %q, want claude-haiku", rec.Agent)
	}
}

// patrolRestartEscalations returns the escalations filed under a seat's
// patrol-restart key, so a supervisor's own escalations do not count.
func patrolRestartEscalations(rec *notifyfake.Recorder, key string) []notifyfake.Call {
	var got []notifyfake.Call
	for _, c := range rec.Escalations() {
		if c.Escalation.Fingerprint == key {
			got = append(got, c)
		}
	}
	return got
}

// A restart whose child printed no "Error:" line still logs the reason the
// child gave: the last line before its usage block, or its last line when no
// usage block follows (gt-6hhp8).
func TestPatrolScanRestartFallsBackToTheChildsOwnLine(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		stderr string
		want   string
	}{
		{
			name:   "line before the usage block",
			stderr: "Starting session for gastown/goose...\nUsage:\n  gt session restart <rig>/<polecat> [flags]\n\nFlags:\n  -f, --force   Force immediate shutdown\n",
			want:   "Starting session for gastown/goose...",
		},
		{
			name:   "no usage block: the last line",
			stderr: "starting tmux\npush refused by the remote\n",
			want:   "push refused by the remote",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gt := newFakeCLI(cliBySub(map[string]cliReply{
				"session restart": {code: 1, stderr: tc.stderr},
			}))
			d := &Daemon{
				logger:  discardLogger,
				config:  &Config{TownRoot: t.TempDir()},
				gtPath:  "gt",
				execCmd: gt.run,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					PatrolScan: &PatrolScanConfig{Enabled: true, Rigs: []string{"gastown"}},
				}},
			}
			err := d.restartPolecatSession(supervisor.SeatFor("gastown", constants.RolePolecat, "goose"))
			if err == nil {
				t.Fatal("restart of a gt that exited non-zero = success, want its error")
			}
			if want := "exit status 1: " + tc.want; !strings.HasSuffix(err.Error(), want) {
				t.Errorf("restart error = %q, want it to end %q", err.Error(), want)
			}
		})
	}
}

// A refusal is not a failed attempt: it neither escalates the seat nor
// counts toward a run, and the supervisor's own refusal escalates under its
// own key (gt-6hhp8).
func TestPatrolScanRestartRefusalDoesNotEscalate(t *testing.T) {
	t.Parallel()
	failure := errors.New("restarting gastown/goose: exit status 1: push refused")
	// Budget 1: the first failed attempt spends it, so the next restart is
	// refused by the supervisor.
	d, rec := newPatrolRestartDaemon(t, 1, func(supervisor.Seat) error { return failure })
	h := &patrolScanHost{d: d}
	const key = "patrol-restart:gastown/goose"

	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	err := h.Restart("gastown", "goose", "patrol scan: dead")
	if !errors.Is(err, supervisor.ErrRefused) {
		t.Fatalf("second restart = %v, want the supervisor's refusal", err)
	}
	if got := patrolRestartEscalations(rec, key); len(got) != 0 {
		t.Errorf("refusal escalated the seat under %q: %+v", key, got)
	}
}

// A run counts consecutive scans, not attempts: a seat that fails once, is
// not restarted on a later scan, and fails once more with the same cause is
// not escalated, while the same cause on two consecutive scans is (gt-6hhp8).
func TestPatrolScanRestartQuietScanBreaksTheRun(t *testing.T) {
	t.Parallel()
	failure := errors.New("restarting gastown/goose: exit status 1: push refused")
	const key = "patrol-restart:gastown/goose"

	t.Run("a scan with no restart of the seat", func(t *testing.T) {
		t.Parallel()
		d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return failure })
		h := &patrolScanHost{d: d}
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		d.endPatrolRestartScan("gastown")
		d.endPatrolRestartScan("gastown") // the seat recovered: not restarted
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		d.endPatrolRestartScan("gastown")
		if got := patrolRestartEscalations(rec, key); len(got) != 0 {
			t.Fatalf("failures on scans 1 and 3 escalated: %+v", got)
		}
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		if got := patrolRestartEscalations(rec, key); len(got) != 1 {
			t.Errorf("failures on consecutive scans 3 and 4 escalations = %d, want 1", len(got))
		}
	})

	t.Run("another rig's scan leaves the run", func(t *testing.T) {
		t.Parallel()
		d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return failure })
		h := &patrolScanHost{d: d}
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		d.endPatrolRestartScan("gastown")
		d.endPatrolRestartScan("otherrig") // a scan of a rig that does not hold the seat
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		if got := patrolRestartEscalations(rec, key); len(got) != 1 {
			t.Errorf("escalations = %d, want 1: a scan of another rig broke the run", len(got))
		}
	})
}

// A seat the scan finds waiting for its dead samples is still down, so a scan
// that did not restart it keeps its run: the failure two scans later is the
// second consecutive failed scan and escalates (gt-p6ykpu). Any other finding
// keeps no run, and a waiting seat with no run starts none.
func TestPatrolScanRestartWaitingScanKeepsTheRun(t *testing.T) {
	t.Parallel()
	failure := errors.New("restarting gastown/goose: exit status 1: push refused")
	const key = "patrol-restart:gastown/goose"
	waiting := func(kind, subject string) patrolscan.Report {
		return patrolscan.Report{Rig: "gastown", Findings: []patrolscan.Finding{{
			Kind: kind, Subject: subject, Outcome: patrolscan.OutcomeWaiting,
		}}}
	}

	t.Run("a waiting scan for the seat keeps its run", func(t *testing.T) {
		t.Parallel()
		d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return failure })
		h := &patrolScanHost{d: d}
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		d.endPatrolRestartScan("gastown")
		d.holdPatrolRestartRuns("gastown", waiting("seat", "goose"))
		d.endPatrolRestartScan("gastown")
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		got := patrolRestartEscalations(rec, key)
		if len(got) != 1 {
			t.Fatalf("escalations = %d, want 1: a waiting scan broke the run", len(got))
		}
		if reason := got[0].Escalation.Reason; !strings.Contains(reason, "on 2 consecutive scans") {
			t.Errorf("escalation reason = %q, want it to name two consecutive scans", reason)
		}
	})

	t.Run("a waiting finding for another seat keeps no run", func(t *testing.T) {
		t.Parallel()
		d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return failure })
		h := &patrolScanHost{d: d}
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		d.endPatrolRestartScan("gastown")
		d.holdPatrolRestartRuns("gastown", waiting("seat", "heron"))
		d.endPatrolRestartScan("gastown")
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		if got := patrolRestartEscalations(rec, key); len(got) != 0 {
			t.Fatalf("a waiting finding for heron escalated goose: %+v", got)
		}
	})

	t.Run("a waiting finding that is not a seat keeps no run", func(t *testing.T) {
		t.Parallel()
		d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return failure })
		h := &patrolScanHost{d: d}
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		d.endPatrolRestartScan("gastown")
		d.holdPatrolRestartRuns("gastown", waiting("molecule", "goose"))
		d.endPatrolRestartScan("gastown")
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		if got := patrolRestartEscalations(rec, key); len(got) != 0 {
			t.Fatalf("a molecule finding named goose escalated it: %+v", got)
		}
	})

	t.Run("a waiting seat with no run starts none", func(t *testing.T) {
		t.Parallel()
		d, _ := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return failure })
		h := &patrolScanHost{d: d}
		d.holdPatrolRestartRuns("gastown", waiting("seat", "goose"))
		if _, ok := d.patrolRestartFails[key]; ok {
			t.Fatalf("a waiting finding started a run for goose")
		}
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		if got := d.patrolRestartFails[key].scans; got != 1 {
			t.Errorf("the first failure after a waiting scan is a run of %d scans, want 1", got)
		}
	})
}

// A restart the sandbox refused for a diverged branch opens the escalation on
// its first failed scan, naming the seat, the branch and both heads: a second
// scan may never come, and the seat cannot land until someone reads the heads.
// Any other cause still waits for its second scan (gt-mqxa26).
func TestPatrolRestartDivergedEscalatesOnFirstScan(t *testing.T) {
	t.Parallel()
	const key = "patrol-restart:gastown/goose"
	diverged := &session.BranchDivergedError{
		Branch: "gt-pyh5p6", Local: "92c60530", Remote: "7ef1e3fa", MergeBase: "e573d406",
		LocalOnly: 1, RemoteOnly: 17, Refusal: errors.New(" ! [rejected]"),
	}

	t.Run("a diverged branch escalates on the first failed scan", func(t *testing.T) {
		t.Parallel()
		// The failure travels the production path: the child prints the
		// divergence, and the executor the supervisor runs reads that text.
		output := "Error: preparing session for goose: pushing polecat/goose/gt-pyh5p6: " +
			diverged.Error() + "\nUsage:\n  gt session restart <rig>/<polecat> [flags]\n"
		var d *Daemon
		d, rec := newPatrolRestartDaemon(t, 10, func(s supervisor.Seat) error { return d.restartPolecatSession(s) })
		d.gtPath = "gt"
		d.execCmd = newFakeCLI(cliBySub(map[string]cliReply{
			"session restart": {code: 1, stderr: output},
		})).run
		d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			PatrolScan: &PatrolScanConfig{Enabled: true, Rigs: []string{"gastown"}},
		}}
		h := &patrolScanHost{d: d}
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		got := patrolRestartEscalations(rec, key)
		if len(got) != 1 {
			t.Fatalf("escalations after one failed scan = %d, want 1", len(got))
		}
		for _, want := range []string{"gastown/goose", "gt-pyh5p6", "local 92c60530", "origin 7ef1e3fa"} {
			if !strings.Contains(got[0].Escalation.Reason, want) {
				t.Errorf("escalation = %q, want it to name %q", got[0].Escalation.Reason, want)
			}
		}
		// One failed scan is not a run, so the alert does not describe one.
		if reason := got[0].Escalation.Reason; strings.Contains(reason, "consecutive") {
			t.Errorf("escalation = %q, want no run of scans named after one", reason)
		}
	})

	t.Run("another cause escalates on its second scan", func(t *testing.T) {
		t.Parallel()
		failure := errors.New("restarting gastown/goose: exit status 1: push refused")
		d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return failure })
		h := &patrolScanHost{d: d}
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		if got := patrolRestartEscalations(rec, key); len(got) != 0 {
			t.Fatalf("escalations after one failed scan = %d, want 0", len(got))
		}
		_ = h.Restart("gastown", "goose", "patrol scan: dead")
		got := patrolRestartEscalations(rec, key)
		if len(got) != 1 {
			t.Errorf("escalations after two failed scans = %d, want 1", len(got))
		}
	})
}

// A failed restart of a seat resumed on its closed escalation is counted per
// bead, in a row (gt-wia9ff).
func TestPatrolRestartEscalatedFailuresCountInARow(t *testing.T) {
	t.Parallel()
	d, _ := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return nil })
	h := &patrolScanHost{d: d}

	for want := 1; want <= 3; want++ {
		if got := h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "push refused"); got != want {
			t.Fatalf("failure %d of gt-pyh5p6 counted %d, want %d", want, got, want)
		}
	}
	if got := h.EscalatedRestartFailed("gastown", "goose", "gt-other", "push refused"); got != 1 {
		t.Errorf("first failure of another bead of the seat counted %d, want 1", got)
	}
}

// The third failure in a row raises one alert naming the seat and the last
// failure. The fourth and fifth raise nothing more (gt-wia9ff).
func TestPatrolRestartEscalatedThirdFailureAlertsOnce(t *testing.T) {
	t.Parallel()
	const alertKey = "patrol-restart-escalated:gastown/goose"
	d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return nil })
	h := &patrolScanHost{d: d}

	h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "first cause")
	h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "second cause")
	if got := patrolRestartEscalations(rec, alertKey); len(got) != 0 {
		t.Fatalf("alerts after two failures = %d, want 0", len(got))
	}
	h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "third cause")
	got := patrolRestartEscalations(rec, alertKey)
	if len(got) != 1 {
		t.Fatalf("alerts after the third failure = %d, want 1", len(got))
	}
	for _, want := range []string{"gastown/goose", "could not resume the seat on its closed escalation", "3 restarts in a row failed", "the last failure: third cause"} {
		if !strings.Contains(got[0].Escalation.Reason, want) {
			t.Errorf("escalation = %q, want it to contain %q", got[0].Escalation.Reason, want)
		}
	}
	h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "fourth cause")
	h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "fifth cause")
	if got := patrolRestartEscalations(rec, alertKey); len(got) != 1 {
		t.Errorf("alerts after the fifth failure = %d, want 1", len(got))
	}
}

// A raise the town refuses is logged with the seat, bead and error, and the
// next failure raises again, since only a raise that lands sets the flag
// (gt-wia9ff).
func TestPatrolRestartEscalatedRefusedRaiseIsLoggedAndRaisedAgain(t *testing.T) {
	t.Parallel()
	const alertKey = "patrol-restart-escalated:gastown/goose"
	d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return nil })
	var logs bytes.Buffer
	d.logger = log.New(&logs, "", 0)
	h := &patrolScanHost{d: d}
	refused := errors.New("gt escalate: exit status 1")

	h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "first cause")
	h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "second cause")
	rec.Fail(notifyfake.KindEscalate, refused)
	h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "third cause")
	rec.Fail(notifyfake.KindEscalate, nil)
	for _, want := range []string{"gastown/goose", "gt-pyh5p6", refused.Error()} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log = %q, want it to name %q", logs.String(), want)
		}
	}

	h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "fourth cause")
	got := patrolRestartEscalations(rec, alertKey)
	if len(got) != 2 || got[1].Err != nil {
		t.Errorf("alert attempts = %d, want the refused third and a raised fourth: %+v", len(got), got)
	}
}

// A successful restart clears the seat's escalated-restart alert and every
// count of the seat, but not the count of another seat whose name starts with
// the same letters (gt-wia9ff).
func TestPatrolRestartEscalatedSuccessClearsTheRun(t *testing.T) {
	t.Parallel()
	const alertKey = "patrol-restart-escalated:gastown/goose"
	d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return nil })
	h := &patrolScanHost{d: d}

	for range 3 {
		h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "push refused")
	}
	h.EscalatedRestartFailed("gastown", "goose", "gt-other", "push refused")
	h.EscalatedRestartFailed("gastown", "goose", "gt-other", "push refused")
	h.EscalatedRestartFailed("gastown", "goose2", "gt-pyh5p6", "push refused")
	h.EscalatedRestartFailed("gastown", "goose2", "gt-pyh5p6", "push refused")
	if got := rec.OpenEscalations(alertKey); len(got) != 1 {
		t.Fatalf("open escalations under %q before the success = %d, want 1", alertKey, len(got))
	}

	d.notePatrolRestart("gastown", "goose", nil)
	if got := rec.OpenEscalations(alertKey); len(got) != 0 {
		t.Errorf("open escalations under %q after the success = %+v, want none", alertKey, got)
	}
	if got := h.EscalatedRestartFailed("gastown", "goose", "gt-pyh5p6", "push refused"); got != 1 {
		t.Errorf("failure after the success counted %d, want 1", got)
	}
	if got := h.EscalatedRestartFailed("gastown", "goose", "gt-other", "push refused"); got != 1 {
		t.Errorf("failure of another bead after the success counted %d, want 1", got)
	}
	if got := h.EscalatedRestartFailed("gastown", "goose2", "gt-pyh5p6", "push refused"); got != 3 {
		t.Errorf("failure of seat goose2 after goose succeeded counted %d, want 3", got)
	}
}

// The patrol reads a restart failure as a divergence only when the child
// printed the shape session.BranchDivergedError renders: a ref after the word
// "branch", then the marker. A failure that merely mentions the marker waits
// for its second scan like any other cause (gt-qoqxzi).
func TestPatrolScanRestartReadsOnlyTheRenderedDivergence(t *testing.T) {
	t.Parallel()
	diverged := &session.BranchDivergedError{
		Branch: "polecat/goose/gt-pyh5p6", Local: "aaa", Remote: "bbb", MergeBase: "mmm",
		LocalOnly: 1, RemoteOnly: 2, Refusal: errors.New(" ! [rejected]"),
	}
	cases := []struct {
		name  string
		child string
		want  bool
	}{
		{
			name:  "the rendered divergence",
			child: "preparing session for goose: pushing polecat/goose/gt-pyh5p6: " + diverged.Error(),
			want:  true,
		},
		{
			name:  "the marker with no branch before it",
			child: "the remote said diverged from origin: retry later",
			want:  false,
		},
		{
			name:  "the marker after another word",
			child: "the subbranch polecat/goose/gt-pyh5p6 diverged from origin: local aaa",
			want:  false,
		},
		{
			name:  "a ref against origin/HEAD",
			child: "branch polecat/goose/gt-pyh5p6 diverged from origin/HEAD",
			want:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				logger: discardLogger,
				config: &Config{TownRoot: t.TempDir()},
				gtPath: "gt",
				execCmd: newFakeCLI(cliBySub(map[string]cliReply{
					"session restart": {code: 1, stderr: "Error: " + tc.child + "\n"},
				})).run,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					PatrolScan: &PatrolScanConfig{Enabled: true, Rigs: []string{"gastown"}},
				}},
			}
			err := d.restartPolecatSession(supervisor.SeatFor("gastown", constants.RolePolecat, "goose"))
			var got *patrolRestartDiverged
			if isDiverged := errors.As(err, &got); isDiverged != tc.want {
				t.Errorf("restart error = %v, read as a divergence = %v, want %v", err, isDiverged, tc.want)
			}
		})
	}
}

// A patrol-restart alert is filed in the town, not in the daemon, so the
// daemon that restarts the seat may not be the one that raised it: the alert
// raised before a daemon restart must still be cleared by the successful
// restart that follows (gt-eu4ij).
func TestPatrolScanRestartClearsAnAlertRaisedBeforeADaemonRestart(t *testing.T) {
	t.Parallel()
	failure := errors.New("restarting gastown/goose: exit status 1: push refused")
	const key = "patrol-restart:gastown/goose"

	rec := notifyfake.New()
	before := newPatrolRestartDaemonOn(t, rec, 10, func(supervisor.Seat) error { return failure })
	h := &patrolScanHost{d: before}
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	if got := rec.OpenEscalations(key); len(got) != 1 {
		t.Fatalf("open escalations under %q before the daemon restart = %+v, want one", key, got)
	}

	// The daemon restarts, and the new process holds no memory of the alert
	// its predecessor raised. Its restart succeeds.
	after := newPatrolRestartDaemonOn(t, rec, 10, func(supervisor.Seat) error { return nil })
	if err := (&patrolScanHost{d: after}).Restart("gastown", "goose", "patrol scan: dead"); err != nil {
		t.Fatalf("restart answered %v, want success", err)
	}
	if got := rec.OpenEscalations(key); len(got) != 0 {
		t.Errorf("open escalations under %q after the new daemon's successful restart = %+v, want none", key, got)
	}
}

// A successful restart with no alert open under the seat's key closes nothing
// but that key, files no escalation and reports no error, so a restart can
// clear without first asking whether an alert exists (gt-eu4ij).
func TestPatrolScanRestartSuccessWithNoAlertOpenClearsOnlyItsKey(t *testing.T) {
	t.Parallel()
	const key = "patrol-restart:gastown/goose"
	d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return nil })

	if err := (&patrolScanHost{d: d}).Restart("gastown", "goose", "patrol scan: dead"); err != nil {
		t.Fatalf("restart answered %v, want success", err)
	}
	if got := rec.Escalations(); len(got) != 0 {
		t.Errorf("escalations = %+v, want none", got)
	}
	if got := rec.OpenEscalations(key); len(got) != 0 {
		t.Errorf("open escalations under %q = %+v, want none", key, got)
	}
	for _, c := range rec.Clears() {
		if fp := c.Fingerprints; len(fp) != 1 || fp[0] != key {
			t.Errorf("clear named %v, want only %q", fp, key)
		}
	}
}

// Once this process has cleared a seat's alert, a later successful restart
// with no failure in between has nothing to close, so it does not ask the
// town again: a seat restarted every scan costs no clear per restart (gt-7tz5f).
func TestPatrolScanRestartSteadySuccessAsksTheTownNoClear(t *testing.T) {
	t.Parallel()
	d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return nil })
	h := &patrolScanHost{d: d}

	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	first := len(rec.Clears())
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	if got := len(rec.Clears()); got != first {
		t.Errorf("clears after two more successes = %d, want %d: a steady success asked the town again", got, first)
	}
}

// A failure after a clean run can raise an alert this process owns, so the
// next successful restart clears it (gt-7tz5f).
func TestPatrolScanRestartClearsAnAlertRaisedAfterACleanRun(t *testing.T) {
	t.Parallel()
	failure := errors.New("restarting gastown/goose: exit status 1: push refused")
	var restart error
	d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return restart })
	h := &patrolScanHost{d: d}
	const key = "patrol-restart:gastown/goose"

	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	restart = failure
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	d.endPatrolRestartScan("gastown")
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	if got := rec.OpenEscalations(key); len(got) != 1 {
		t.Fatalf("open escalations under %q = %+v, want one", key, got)
	}

	restart = nil
	if err := h.Restart("gastown", "goose", "patrol scan: dead"); err != nil {
		t.Fatalf("restart answered %v, want success", err)
	}
	if got := rec.OpenEscalations(key); len(got) != 0 {
		t.Errorf("open escalations under %q after the recovery = %+v, want none", key, got)
	}
}

// A clear the town refuses leaves the alert open, so the next successful
// restart tries the clear again instead of trusting the refused one (gt-7tz5f).
func TestPatrolScanRestartRetriesARefusedClear(t *testing.T) {
	t.Parallel()
	failure := errors.New("restarting gastown/goose: exit status 1: push refused")
	var restart error = failure
	d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return restart })
	h := &patrolScanHost{d: d}
	const key = "patrol-restart:gastown/goose"

	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	d.endPatrolRestartScan("gastown")
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	if got := rec.OpenEscalations(key); len(got) != 1 {
		t.Fatalf("open escalations under %q = %+v, want one", key, got)
	}

	restart = nil
	rec.Fail(notifyfake.KindClear, errors.New("gt escalate clear: exit status 1"))
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	rec.Fail(notifyfake.KindClear, nil)
	if got := rec.OpenEscalations(key); len(got) != 1 {
		t.Fatalf("open escalations under %q after the refused clear = %+v, want one", key, got)
	}

	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	if got := rec.OpenEscalations(key); len(got) != 0 {
		t.Errorf("open escalations under %q after the retried clear = %+v, want none", key, got)
	}
}

// An escalation stays open through a quiet scan, and the restart that
// succeeds afterwards clears it (gt-6hhp8).
func TestPatrolScanRestartClearsAnAlertAfterAQuietScan(t *testing.T) {
	t.Parallel()
	failure := errors.New("restarting gastown/goose: exit status 1: push refused")
	var stillFailing error = failure
	d, rec := newPatrolRestartDaemon(t, 10, func(supervisor.Seat) error { return stillFailing })
	h := &patrolScanHost{d: d}
	const key = "patrol-restart:gastown/goose"

	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	d.endPatrolRestartScan("gastown")
	_ = h.Restart("gastown", "goose", "patrol scan: dead")
	if got := patrolRestartEscalations(rec, key); len(got) != 1 {
		t.Fatalf("escalations = %d, want 1", len(got))
	}
	d.endPatrolRestartScan("gastown")
	d.endPatrolRestartScan("gastown") // quiet: the run is broken, the alert is not

	stillFailing = nil
	if err := h.Restart("gastown", "goose", "patrol scan: dead"); err != nil {
		t.Fatalf("restart answered %v, want success", err)
	}
	cleared := slices.ContainsFunc(rec.Clears(), func(c notifyfake.Call) bool {
		return slices.Contains(c.Fingerprints, key)
	})
	if !cleared {
		t.Errorf("clears = %+v, want one naming %q", rec.Clears(), key)
	}
}
