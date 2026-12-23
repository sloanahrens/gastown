package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/townhealth"
)

func TestSpecDispatchDefaultsOn(t *testing.T) {
	t.Parallel()
	if !IsPatrolEnabled(nil, "spec_dispatch") {
		t.Error("spec_dispatch must be on with no config")
	}
	if !IsPatrolEnabled(&DaemonPatrolConfig{Patrols: &PatrolsConfig{}}, "spec_dispatch") {
		t.Error("spec_dispatch must be on with no spec_dispatch entry")
	}
	off := &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{Enabled: boolPtr(false)}}}
	if IsPatrolEnabled(off, "spec_dispatch") {
		t.Error("spec_dispatch enabled:false must be off")
	}
	on := &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{Enabled: boolPtr(true)}}}
	if !IsPatrolEnabled(on, "spec_dispatch") {
		t.Error("spec_dispatch enabled:true must be on")
	}
}

func TestSpecDispatchInterval(t *testing.T) {
	t.Parallel()
	if got := specDispatchInterval(nil); got != 60*time.Second {
		t.Errorf("default = %v", got)
	}
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{IntervalStr: "90s"}}}
	if got := specDispatchInterval(cfg); got != 90*time.Second {
		t.Errorf("configured = %v", got)
	}
	cfg.Patrols.SpecDispatch.IntervalStr = "bogus"
	if got := specDispatchInterval(cfg); got != 60*time.Second {
		t.Errorf("bad interval = %v", got)
	}
}

func TestFormatSpecDispatchReport(t *testing.T) {
	t.Parallel()
	out := []byte("  ✓ Work attached to p\n{\n  \"template\": \"built-in\",\n  \"roster\": \"claude-sonnet 1/2, deepseek-flash 2/2\",\n  \"candidates\": 3,\n" +
		"  \"dispatched\": [{\"bead\": \"gt-a\", \"line\": \"gt-a: slung to gastown/p on claude-sonnet (hooked seat 2/2)\"}],\n" +
		"  \"refused\": [{\"bead\": \"gt-b\", \"line\": \"gt-b: spec lint refused: ## Gate: section missing\"}],\n" +
		"  \"planning\": null, \"skipped\": [{\"bead\": \"gt-c\", \"line\": \"x\"}], \"failed\": null\n}\n")
	lines := (&Daemon{}).formatSpecDispatchReport(out)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"tick: 3 candidate(s), roster claude-sonnet 1/2, deepseek-flash 2/2, 1 dispatched, 1 refused, 0 planning, 1 skipped, 0 failed, 0 held by the failed label",
		"dispatched: gt-a: slung to gastown/p",
		"refused: gt-b: spec lint refused: ## Gate",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	// The tick line carries the beads the spec-dispatch-failed label is
	// holding out of the queue: a tick that dispatched nothing but left two
	// beads stuck must say so in the daemon log, not only in the health field
	// (om, gt-q6zoo attempt 1).
	if got := (&Daemon{}).formatSpecDispatchReport(wireOut(`{"candidates": 3, "labeled_failed": 2}`)); !strings.Contains(got[0], "2 held by the failed label") {
		t.Errorf("tick line = %q, want it to carry the 2 beads held by the label", got[0])
	}
	if got := (&Daemon{}).formatSpecDispatchReport(wireOut(`{"notices":["gastown: ignoring stale revert: revert of gt-cul has been building for 31m"]}`)); len(got) != 2 || got[1] != "note: gastown: ignoring stale revert: revert of gt-cul has been building for 31m" {
		t.Errorf("notices = %v", got)
	}
	if got := (&Daemon{}).formatSpecDispatchReport(wireOut(`{"hold":"town ESTOP active"}`)); len(got) != 1 || got[0] != "held: town ESTOP active" {
		t.Errorf("hold = %v", got)
	}
	if got := (&Daemon{}).formatSpecDispatchReport([]byte("garbage")); !strings.Contains(got[0], "unparseable") {
		t.Errorf("garbage = %v", got)
	}
}

// An urgent bead dispatched through an overlap logs its bypass on its own line
// and the tick line counts it, so the dashboard shows the hold the priority
// answered (gt-iydx1).
func TestFormatSpecDispatchReportLogsOverlapBypass(t *testing.T) {
	t.Parallel()
	out := wireOut(`{"candidates": 1,
		"dispatched": [{"bead": "gt-u", "line": "gt-u: slung to gastown/p"}],
		"bypassed": [{"bead": "gt-u", "line": "gt-u: overlap hold bypassed for P0 (would be held by gt-t61ft held by gastown/polecats/capable)"}]}`)
	lines := (&Daemon{}).formatSpecDispatchReport(out)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(lines[0], "1 overlap hold bypassed") {
		t.Errorf("tick line %q does not count the bypass", lines[0])
	}
	if !strings.Contains(joined, "bypassed: gt-u: overlap hold bypassed for P0") {
		t.Errorf("bypass line missing from:\n%s", joined)
	}
	if strings.Contains(joined, "deferred: gt-u") {
		t.Errorf("a bypassed sling was logged as deferred:\n%s", joined)
	}
}

// The tick line names every skipped bead with its reason after the counts, so
// the feed says why a candidate did not dispatch instead of only how many
// stayed ready (gt-gzav5).
func TestFormatSpecDispatchReportNamesSkippedBeads(t *testing.T) {
	t.Parallel()
	out := wireOut(`{"candidates": 4, "skipped": [
		{"bead": "gt-a", "line": "gt-a: unshaped: ## Goal, acceptance"},
		{"bead": "gt-b", "line": "gt-b: no seat: claude-sonnet 2/2 live"},
		{"bead": "gt-c", "line": "gt-c: clean, per-tick limit 1 reached"},
		{"bead": "gt-d", "line": "gt-d: held: open child gt-e"}
	]}`)
	lines := (&Daemon{}).formatSpecDispatchReport(out)
	tick := lines[0]
	for _, want := range []string{
		"4 skipped",
		"gt-a (unshaped: ## Goal, acceptance)",
		"gt-b (no seat: claude-sonnet 2/2 live)",
		"gt-c (clean, per-tick limit 1 reached)",
		"gt-d (held: open child gt-e)",
	} {
		if !strings.Contains(tick, want) {
			t.Errorf("tick line %q missing %q", tick, want)
		}
	}
}

// The skipped list is capped: at most specDispatchSkipCap beads are named and
// the rest are counted, so one tick with a long board still logs one line
// (gt-gzav5).
func TestFormatSpecDispatchReportCapsSkippedBeads(t *testing.T) {
	t.Parallel()
	out := wireOut(`{"candidates": 8, "skipped": [
		{"bead": "gt-a", "line": "gt-a: no seat: full"},
		{"bead": "gt-b", "line": "gt-b: no seat: full"},
		{"bead": "gt-c", "line": "gt-c: no seat: full"},
		{"bead": "gt-d", "line": "gt-d: no seat: full"},
		{"bead": "gt-e", "line": "gt-e: no seat: full"},
		{"bead": "gt-f", "line": "gt-f: no seat: full"},
		{"bead": "gt-g", "line": "gt-g: no seat: full"},
		{"bead": "gt-h", "line": "gt-h: no seat: full"}
	]}`)
	tick := (&Daemon{}).formatSpecDispatchReport(out)[0]
	for _, want := range []string{"gt-f (no seat: full)", " +2 more"} {
		if !strings.Contains(tick, want) {
			t.Errorf("tick line %q missing %q", tick, want)
		}
	}
	for _, beyond := range []string{"gt-g (", "gt-h ("} {
		if strings.Contains(tick, beyond) {
			t.Errorf("tick line %q names %q past the cap of %d", tick, beyond, specDispatchSkipCap)
		}
	}
}

// A sling-stage deferral past the tick line's cap is still logged with its bead
// and reason: the tick line names six skips and counts the rest as "+N more",
// which said neither which bead was deferred nor why (gt-gi3f9, gt-4wcqd).
func TestFormatSpecDispatchReportLogsDeferralsOutsideTheCap(t *testing.T) {
	t.Parallel()
	out := wireOut(`{"candidates": 8,
		"skipped": [
			{"bead": "gt-a", "line": "gt-a: no seat: full"},
			{"bead": "gt-b", "line": "gt-b: no seat: full"},
			{"bead": "gt-c", "line": "gt-c: no seat: full"},
			{"bead": "gt-d", "line": "gt-d: no seat: full"},
			{"bead": "gt-e", "line": "gt-e: no seat: full"},
			{"bead": "gt-f", "line": "gt-f: no seat: full"},
			{"bead": "gt-g", "line": "gt-g: no seat: full"},
			{"bead": "gt-h", "line": "gt-h: sling deferred, content overlap holds it (work in flight): shares TestX"}
		],
		"deferred": [
			{"bead": "gt-h", "line": "gt-h: sling deferred, content overlap holds it (work in flight): shares TestX"}
		],
		"failed": [
			{"bead": "gt-z", "line": "gt-z: dispatch failed, left unassigned: Error 1213 after 4 attempts; excluded from the queue until label x is cleared"}
		]}`)
	lines := (&Daemon{}).formatSpecDispatchReport(out)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"deferred: gt-h: sling deferred, content overlap holds it (work in flight): shares TestX",
		"failed: gt-z: dispatch failed, left unassigned: Error 1213 after 4 attempts",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	// The tick line is unchanged: it still caps its skip list and counts the
	// tail, so the deferral is not named there, only on its own line.
	tick := lines[0]
	if !strings.Contains(tick, " +2 more") {
		t.Errorf("tick line %q lost its cap count", tick)
	}
	if strings.Contains(tick, "gt-h (") {
		t.Errorf("tick line %q names gt-h; the cap and its count must be unchanged", tick)
	}
	if n := strings.Count(joined, "deferred: gt-h:"); n != 1 {
		t.Errorf("deferral logged %d times, want once", n)
	}
}

// A sling that fails after its retries reaches the daemon log as one 'failed:'
// line naming the bead and the reason, and no 'deferred:' line: the tick line
// carries only the count, so that line is how an operator sees what the failed
// label is holding (gt-4wcqd).
func TestSpecDispatchTickLogsAFailedSling(t *testing.T) {
	t.Parallel()
	const report = `{"candidates": 1, "failed": [
		{"bead": "gt-z", "line": "gt-z: dispatch failed, left unassigned: Error 1213 after 4 attempts; excluded from the queue until label x is cleared"}
	]}`
	fake := newFakeCLI(func([]string) cliReply { return cliReply{stdout: string(wireOut(report))} })
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)

	d.runSpecDispatch()

	got := lines()
	if n := countContaining(got, "spec_dispatch: failed: gt-z", "Error 1213 after 4 attempts"); n != 1 {
		t.Errorf("failed lines = %d, want one naming the bead and the reason: %v", n, got)
	}
	if n := countContaining(got, "deferred:"); n != 0 {
		t.Errorf("deferred lines = %d, want none: a failed sling is not a deferral: %v", n, got)
	}
}

// A sling the daemon refuses at hand-off is not also reported as started: the
// tick wrote its 'dispatched ... started in the background' line when it handed
// the job over, and the daemon's refusal came after it (gt-z0ra6l).
func TestSpecDispatchRefusedSlingIsNotLoggedDispatched(t *testing.T) {
	t.Parallel()

	// The drain has stopped the sling set, so the pending job is refused with
	// the shutdown as its reason: only the 'sling not started' line is left.
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		fake := newFakeCLI(func([]string) cliReply {
			return cliReply{stdout: string(wireOut(plannedTick(slingJob("gt-a", "claude-sonnet"))))}
		})
		logger, lines := lineLogger()
		d := specDispatchFake(t, fake, logger)
		d.specSlings.stop()

		d.runSpecDispatch()

		got := lines()
		if n := countContaining(got, "gt-a: sling not started: the daemon is shutting down"); n != 1 {
			t.Errorf("not-started lines = %d, want one naming the shutdown: %v", n, got)
		}
		if n := countContaining(got, "dispatched: gt-a:", "started in the background"); n != 0 {
			t.Errorf("dispatched lines = %d, want none for the refused sling: %v", n, got)
		}
	})

	// A job the daemon enqueues is a sling it started, so the tick's line stands.
	t.Run("enqueued", func(t *testing.T) {
		t.Parallel()
		fake := newFakeCLI(func(args []string) cliReply {
			if len(args) > 1 && args[1] == "sling" {
				return cliReply{stdout: string(wireOut(`{"dispatched":[{"bead":"gt-a","line":"gt-a: slung to gastown/p on claude-sonnet"}]}`))}
			}
			return cliReply{stdout: string(wireOut(plannedTick(slingJob("gt-a", "claude-sonnet"))))}
		})
		logger, lines := lineLogger()
		d := specDispatchFake(t, fake, logger)

		d.runSpecDispatch()
		waitSlings(t, d)

		if n := countContaining(lines(), "dispatched: gt-a:", "started in the background"); n != 1 {
			t.Errorf("dispatched lines = %d, want the tick's line for the enqueued sling: %v", n, lines())
		}
	})
}

// A dry run decides without slinging: the daemon asks the tick for --dry-run,
// reads the beads it would sling as next, and logs neither a 'deferred:' nor a
// 'failed:' line, because it takes those from the report's deferred and failed
// lists and a dry run has none (gt-4wcqd).
func TestSpecDispatchDryRunDecidesWithoutSlinging(t *testing.T) {
	t.Parallel()
	const report = `{"candidates": 2,
		"dispatched": [{"bead": "gt-a", "line": "gt-a: would sling to gastown on claude-sonnet (free seat)"}],
		"skipped": [{"bead": "gt-b", "line": "gt-b: no seat: claude-sonnet 1/1 live"}]}`
	fake := newFakeCLI(func([]string) cliReply { return cliReply{stdout: string(wireOut(report))} })
	logger, _ := lineLogger()
	d := specDispatchFake(t, fake, logger)

	left, err := d.overseerReportLeft()
	if err != nil {
		t.Fatalf("overseerReportLeft: %v", err)
	}
	if got := fake.argvs("spec", "dispatch"); len(got) != 1 || !slices.Contains(got[0], "--dry-run") {
		t.Errorf("dry run argv = %v, want one tick asking for --dry-run", got)
	}
	if len(left.Next) != 2 || left.Next[0].Bead != "gt-a" || len(left.Held) != 0 {
		t.Errorf("LEFT next = %+v held = %+v, want gt-a and the seatless gt-b next, nothing held", left.Next, left.Held)
	}
	joined := strings.Join((&Daemon{}).formatSpecDispatchReport(wireOut(report)), "\n")
	for _, unwanted := range []string{"deferred:", "failed:"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("dry-run report logs %q:\n%s", unwanted, joined)
		}
	}
}

// An unshaped bead stays ready and is held again every tick, so its warning
// lands once — naming the missing headings — and the next tick's tick line
// still names it without a second warning (gt-gzav5).
func TestFormatSpecDispatchReportWarnsOnceAboutUnshaped(t *testing.T) {
	t.Parallel()
	out := wireOut(`{"candidates": 2, "skipped": [
		{"bead": "gt-a", "line": "gt-a: unshaped: ## Gate, ## Size"},
		{"bead": "gt-b", "line": "gt-b: no seat: claude-sonnet 2/2 live"}
	]}`)
	d := &Daemon{}

	first := d.formatSpecDispatchReport(out)
	if !warnsAbout(first, "gt-a", "unshaped: ## Gate, ## Size") {
		t.Errorf("first tick = %v, want one warning naming gt-a's missing headings", first)
	}
	for _, line := range first {
		if strings.Contains(line, "gt-b") && strings.HasPrefix(line, "warning:") {
			t.Errorf("a bead skipped for a reason other than shape warned: %q", line)
		}
	}

	second := d.formatSpecDispatchReport(out)
	if !strings.Contains(second[0], "gt-a (unshaped: ## Gate, ## Size)") {
		t.Errorf("second tick = %q, want the skip still named on the tick line", second[0])
	}
	for _, line := range second {
		if strings.HasPrefix(line, "warning:") {
			t.Errorf("second tick warned again: %v", second)
		}
	}
}

// warnsAbout reports whether lines carry one warning for bead that names
// reason.
func warnsAbout(lines []string, bead, reason string) bool {
	want := "warning: " + bead + " " + reason
	for _, line := range lines {
		if line == want {
			return true
		}
	}
	return false
}

func TestDispatchRosterSeats(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		roster         string
		want           []townhealth.DispatchSeat
		wantUnreadable bool
	}{
		{"claude-sonnet 1/2, deepseek-flash 2/2", []townhealth.DispatchSeat{{Live: 1, Cap: 2}, {Live: 2, Cap: 2}}, false},
		{"claude-sonnet 0/1", []townhealth.DispatchSeat{{Live: 0, Cap: 1}}, false},
		// A seat carrying the dead-hooked breakdown Picture renders still reads
		// as its count (gt-tldj4).
		{"claude-sonnet 1/2, deepseek-flash 3/3 (1 dead-hooked)", []townhealth.DispatchSeat{{Live: 1, Cap: 2}, {Live: 3, Cap: 3}}, false},
		// The in-flight term Picture adds is part of the note, not a seat
		// (gt-la4r78).
		{"sbx-haiku 11/9 (8 live + 2 in flight (may double count) + 1 with no session), claude-sonnet 0/2", []townhealth.DispatchSeat{{Live: 11, Cap: 9}, {Live: 0, Cap: 2}}, false},
		// A seat whose parts do not add up carries a note of commas inside its
		// parentheses; it still reads as its count (gt-lwu9an).
		{"deepseek-flash 2/2 (counts do not add up: 0 in flight, 3 with no session, 2 counted), claude-sonnet 0/2", []townhealth.DispatchSeat{{Live: 2, Cap: 2}, {Live: 0, Cap: 2}}, false},
		// A seat carrying two parenthetical notes, a dead-hooked count and a
		// closed window, still reads as its count (gt-rredd).
		{"claude-haiku 1/1, deepseek-flash 1/1 (1 dead-hooked) (closed until 08:00)", []townhealth.DispatchSeat{{Live: 1, Cap: 1}, {Live: 1, Cap: 1}}, false},
		// A comma inside a note does not split the seat it belongs to.
		{"deepseek-flash 1/1 (closed 20:00-08:00, 1 dead-hooked)", []townhealth.DispatchSeat{{Live: 1, Cap: 1}}, false},
		{"deepseek-flash 1/1 (closed 20:00-08:00, 1 dead-hooked), claude-sonnet 0/2 (closed until 08:00)", []townhealth.DispatchSeat{{Live: 1, Cap: 1}, {Live: 0, Cap: 2}}, false},
		{"no seats", nil, false},
		// The town-total segment caps the town, not a seat: a full town's
		// roster reads as its seats only, so no free seat is counted (gt-penmy).
		{"claude-sonnet 2/2, total 2/10", []townhealth.DispatchSeat{{Live: 2, Cap: 2}}, false},
		{"claude-sonnet 2/2, deepseek-flash 1/2, total 3/10", []townhealth.DispatchSeat{{Live: 2, Cap: 2}, {Live: 1, Cap: 2}}, false},
		// Picture says "no seats" for none, so a lone "total" segment is a seat
		// named total, as is one anywhere but last (gt-38gsb).
		{"total 2/10", []townhealth.DispatchSeat{{Live: 2, Cap: 10}}, false},
		{"total 1/2, claude-sonnet 2/2, total 3/10", []townhealth.DispatchSeat{{Live: 1, Cap: 2}, {Live: 2, Cap: 2}}, false},
		// A last "total" segment counting fewer live than the seats before it
		// cannot be the town's total, so it is a seat.
		{"claude-sonnet 2/2, total 1/3", []townhealth.DispatchSeat{{Live: 2, Cap: 2}, {Live: 1, Cap: 3}}, false},
		// The total's live count may exceed the seats' (a polecat on an agent no
		// seat names), and an idle town's total is zero against zero.
		{"claude-sonnet 1/2, total 3/10", []townhealth.DispatchSeat{{Live: 1, Cap: 2}}, false},
		{"claude-sonnet 0/2, total 0/10", []townhealth.DispatchSeat{{Live: 0, Cap: 2}}, false},
		// Picture appends a total only under a positive cap, so a last segment
		// with a zero cap is a seat.
		{"claude-sonnet 2/2, total 2/0", []townhealth.DispatchSeat{{Live: 2, Cap: 2}, {Live: 2, Cap: 0}}, false},
		// Known limit: a seat named total that sorts last with live at or above
		// the seats' sum cannot be told from the total, and is read as the total.
		{"claude-sonnet 1/2, total 1/3", []townhealth.DispatchSeat{{Live: 1, Cap: 2}}, false},
		// A last segment shaped like the total but malformed is unreadable.
		{"claude-sonnet 2/2, total", nil, true},
		{"claude-sonnet 2/2, total x/10", nil, true},
		// A total above its cap carries the held seats Picture appends, as a
		// seat carries its breakdown; the note is not the count, and its commas
		// sit inside its parentheses (gt-5y87fp).
		{"claude-sonnet 9/8, total 10/8 (held: gastown/a:session, gastown/b:claim)", []townhealth.DispatchSeat{{Live: 9, Cap: 8}}, false},
		// Only the held-seat note is stripped from a total. Any other
		// parenthetical, or text after the note, leaves the total unreadable
		// (gt-n2x6cl).
		{"claude-sonnet 2/2, total 2/10 (extra)", nil, true},
		{"claude-sonnet 9/8, total 10/8 (held: gastown/a:session) (extra)", nil, true},
		{"claude-sonnet 9/8, total 10/8 (held: gastown/a:session", nil, true},
		// The note is stripped only as Picture spells it, with its leading
		// space and no parenthesis inside; a total sharing either edge reads
		// unreadable (gt-3kp2t8).
		{"claude-sonnet 9/8, total 10/8(held: a:b)", nil, true},
		{"claude-sonnet 9/8, total 10/8 (held: a:b)) (held: c:d)", nil, true},
		{"claude-sonnet 9/8, total 10/8 (held: a:b) x)", nil, true},
		// The tick appends the pool reconciliation's notes after "; ". The notes
		// are not seats, and their commas sit outside any parentheses, so they
		// are cut before the seats are split (gt-nsbeg9).
		{"claude-sonnet 1/2; uncounted sandboxes: gt-a:WORKING, gt-b:idle-clean", []townhealth.DispatchSeat{{Live: 1, Cap: 2}}, false},
		{"claude-sonnet 1/2, total 1/3; counted without a sandbox: gt-a:NEEDS_RECOVERY", []townhealth.DispatchSeat{{Live: 1, Cap: 2}}, false},
		{"no seats; sandbox listing unavailable", nil, false},
		// A roster the daemon cannot read in full must not read as a full
		// town, so each unreadable shape is reported rather than dropped
		// (gt-xiw7o).
		{"", nil, true},
		{"claude-sonnet 1/2, junk", nil, true},
		{"claude-sonnet x/2", nil, true},
		// A seat whose only text is notes has no count to read (gt-rredd).
		{"(1 dead-hooked) (closed until 08:00)", nil, true},
		{"deepseek-flash (1 dead-hooked) (closed until 08:00)", nil, true},
	} {
		got, unreadable := dispatchRosterSeats(tc.roster)
		if !reflect.DeepEqual(got, tc.want) || unreadable != tc.wantUnreadable {
			t.Errorf("dispatchRosterSeats(%q) = %+v, %v, want %+v, %v", tc.roster, got, unreadable, tc.want, tc.wantUnreadable)
		}
	}
}

// The daemon keeps the ticker's recent decisions for townhealth's dispatch
// field: what each tick saw, the roster it decided against, and what it slung
// (gt-xiw7o).
func TestRecordDispatchTickRecordsTheDecision(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d := &Daemon{}
	d.recordDispatchTick(tickReport(t, `{"roster": "claude-sonnet 1/2, deepseek-flash 2/2", "candidates": 4, "dispatched": [{"line": "gt-a"}]}`), at)

	got := d.dispatchTickRecords()
	want := []townhealth.DispatchTick{{
		At:         at,
		Candidates: 4,
		Seats:      []townhealth.DispatchSeat{{Live: 1, Cap: 2}, {Live: 2, Cap: 2}},
		Dispatched: 1,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("recorded %+v, want %+v", got, want)
	}
}

// The recorded tick carries the decisions that tell a stalled dispatcher from
// one that turned its candidates away on purpose, and an unreadable roster
// from a full town (gt-xiw7o).
func TestRecordDispatchTickRecordsTheDeclines(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d := &Daemon{}
	d.recordDispatchTick(tickReport(t, `{"roster": "claude-sonnet 1/2", "candidates": 4, "dispatched": null,
		"refused": [{"line": "gt-a"}], "planning": [{"line": "gt-b"}],
		"skipped": [{"line": "gt-c"}], "failed": [{"line": "gt-d"}]}`), at)

	got := d.dispatchTickRecords()
	want := []townhealth.DispatchTick{{
		At:         at,
		Candidates: 4,
		Seats:      []townhealth.DispatchSeat{{Live: 1, Cap: 2}},
		Refused:    1, Planning: 1, Skipped: 1, Failed: 1,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("recorded %+v, want %+v", got, want)
	}
}

// The recorded tick carries the count of ready beads the spec-dispatch-failed
// label is holding out of the queue, which the health field puts in front of
// the operator (gt-q6zoo).
func TestRecordDispatchTickRecordsTheLabeledFailures(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d := &Daemon{}
	d.recordDispatchTick(tickReport(t, `{"roster": "claude-sonnet 1/2", "candidates": 4, "labeled_failed": 3}`), at)

	got := d.dispatchTickRecords()
	if len(got) != 1 || got[0].LabeledFailed != 3 {
		t.Errorf("recorded %+v, want one tick with 3 ready beads held by the label", got)
	}
}

// A tick whose roster the daemon cannot read is recorded unreadable, not as a
// town with every seat taken (gt-xiw7o).
func TestRecordDispatchTickRecordsAnUnreadableRoster(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d := &Daemon{}
	d.recordDispatchTick(tickReport(t, `{"roster": "", "candidates": 0, "dispatched": null}`), at)

	got := d.dispatchTickRecords()
	if len(got) != 1 || !got[0].RosterUnreadable {
		t.Errorf("recorded %+v, want one tick with an unreadable roster", got)
	}
}

// The history is bounded: the daemon keeps the newest dispatchTickHistory
// ticks, which is far more than the health window can reach (gt-xiw7o).
func TestRecordDispatchTickKeepsTheNewestHistory(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d := &Daemon{}
	report := tickReport(t, `{"roster": "claude-sonnet 1/2", "candidates": 1}`)
	for i := 0; i < dispatchTickHistory+5; i++ {
		d.recordDispatchTick(report, at.Add(time.Duration(i)*time.Second))
	}

	got := d.dispatchTickRecords()
	if len(got) != dispatchTickHistory {
		t.Fatalf("kept %d ticks, want %d", len(got), dispatchTickHistory)
	}
	if want := at.Add(5 * time.Second); !got[0].At.Equal(want) {
		t.Errorf("oldest kept = %v, want %v (the records before it dropped)", got[0].At, want)
	}
}

func TestTriggerSpecDispatchSingleFlight(t *testing.T) {
	t.Parallel()
	d := &Daemon{logger: log.New(io.Discard, "", 0)}
	d.specDispatchRunning.Store(true)
	if d.triggerSpecDispatch() {
		t.Fatal("a second tick started while one was running")
	}
	d.specDispatchRunning.Store(false)
	// No config: the tick returns without shelling out.
	if !d.triggerSpecDispatch() {
		t.Fatal("tick did not start")
	}
	d.specDispatchCycles.Wait()
	if d.specDispatchRunning.Load() {
		t.Fatal("guard not released")
	}
}

// gt-cbaoy: while an upgrade restart waits for the tick in flight, no new tick
// starts; one that started would outlast the wait and be cut by the restart.
func TestTriggerSpecDispatchDefersWhileARestartIsPending(t *testing.T) {
	t.Parallel()
	d := &Daemon{logger: log.New(io.Discard, "", 0)}
	d.landingHolds.hold(landingHoldUpgradeRestart)
	if d.triggerSpecDispatch() {
		t.Fatal("a tick started while an upgrade restart is pending")
	}
	if d.specDispatchRunning.Load() {
		t.Fatal("a deferred tick left its single-flight guard set")
	}
	d.landingHolds.release(landingHoldUpgradeRestart)
	if !d.triggerSpecDispatch() {
		t.Fatal("tick did not start once the restart was no longer pending")
	}
	d.specDispatchCycles.Wait()
}

// gt-32j1y: a tick's start belongs to that tick alone. A skipped tick leaves the
// running tick's start in place, and a finished tick clears its own.
func TestTriggerSpecDispatchPublishesAndClearsItsClock(t *testing.T) {
	t.Parallel()
	d := &Daemon{logger: log.New(io.Discard, "", 0)}
	running := &specDispatchTickRun{started: time.Unix(100, 0)}
	d.specDispatchRunning.Store(true)
	d.specDispatchTick.Store(running)
	if d.triggerSpecDispatch() {
		t.Fatal("a second tick started while one was running")
	}
	if got := d.specDispatchTick.Load(); got != running {
		t.Fatalf("the skipped tick replaced the running tick's start: %+v", got)
	}

	d.specDispatchRunning.Store(false)
	d.specDispatchTick.Store(nil)
	if !d.triggerSpecDispatch() {
		t.Fatal("tick did not start")
	}
	d.specDispatchCycles.Wait()
	if got := d.specDispatchTick.Load(); got != nil {
		t.Fatalf("the tick's start outlived the tick: %+v", got)
	}
}

// gt-85jcfi: a panic in the tick's goroutine is recovered and recorded under
// patrol:spec_dispatch, and the running flag clears, so the daemon survives it.
// The census seam panics before the tick execs anything.
func TestPatrolGuardSpecDispatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := &Daemon{
			config:       &Config{TownRoot: t.TempDir()},
			ctx:          context.Background(),
			logger:       log.New(io.Discard, "", 0),
			patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{Enabled: boolPtr(true)}}},
		}
		d.specCensusRemove = func(string) error { panic("census boom") }

		if !d.triggerSpecDispatch() {
			t.Fatal("triggerSpecDispatch started no tick")
		}
		synctest.Wait()

		if d.specDispatchRunning.Load() {
			t.Error("specDispatchRunning is still true after the panicking tick ended")
		}
		recs := d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 || recs[0].step != "patrol:spec_dispatch" || recs[0].value != "census boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:spec_dispatch record for the census panic", recs)
		}
	})
}

// gt-32j1y: the deferral follows the flag checkUpgradeRestart sets, not one a
// test poked: while a restart the check marked pending is held by other work,
// no tick starts to outlast it.
func TestTriggerSpecDispatchDefersForTheRestartCheckPending(t *testing.T) {
	t.Parallel()
	d := upgradeTestDaemon(t)
	d.logger = log.New(io.Discard, "", 0)
	captureEscalations(d)
	withOwnCommit(d, "aaa")
	fakeHistory(t, d, "aaa", "bbb")
	writeMarker(t, d, restartPendingMarker{Commit: "bbb", Repo: upgradeRepo})
	// A post-land run holds the restart and lets the check mark it pending.
	d.postLandRuns.Add(1)
	if d.checkUpgradeRestart(time.Now()) {
		t.Fatal("restarted under a post-land run")
	}
	if !d.upgradeRestartDrains() {
		t.Fatal("the restart check did not mark the restart pending")
	}
	if d.triggerSpecDispatch() {
		t.Fatal("a tick started while the restart check had a restart pending")
	}
	if d.specDispatchRunning.Load() {
		t.Fatal("a deferred tick left its single-flight guard set")
	}
}

// A dispatcher parked by the operator hold file starts no tick: the tick
// would decide nothing, and its in-flight flag is a daemonWorkHolds entry, so
// a parked tick made the daemon read as busy for the catch-up backup's quiet
// check (gt-y6ovz).
func TestTriggerSpecDispatchParkedTicksNothing(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeOperatorHold(t, townRoot)
	fake := newFakeCLI(nil)
	logger, lines := lineLogger()
	d := &Daemon{
		config:       &Config{TownRoot: townRoot},
		ctx:          context.Background(),
		logger:       logger,
		execCmd:      fake.run,
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{Enabled: boolPtr(true)}}},
	}

	for i := 0; i < 3; i++ {
		if d.triggerSpecDispatch() {
			t.Fatal("a parked dispatcher started a tick")
		}
	}
	if calls := fake.argvs("spec", "dispatch"); len(calls) != 0 {
		t.Errorf("a parked dispatcher shelled out: %v", calls)
	}
	if !d.daemonWorkIdle() {
		t.Error("a parked dispatcher reads as daemon work in flight")
	}
	if n := countContaining(lines(), "spec_dispatch: not ticking:"); n != 1 {
		t.Errorf("park line count = %d, want one for the hold, not one per tick", n)
	}

	// Lifting the hold resumes the ticker, and the next tick leaves no hold
	// behind it.
	if err := os.Remove(dispatch.HoldFilePath(townRoot)); err != nil {
		t.Fatal(err)
	}
	if !d.triggerSpecDispatch() {
		t.Fatal("the ticker did not resume after the hold lifted")
	}
	d.specDispatchCycles.Wait()
	if !d.daemonWorkIdle() {
		t.Error("the daemon is not idle after the resumed tick")
	}
	if n := countContaining(lines(), "operator dispatch hold lifted"); n != 1 {
		t.Errorf("lift line count = %d, want one", n)
	}
}

func TestTriggerSpecDispatchWhileOff(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "off with an operator hold", true: "on with no hold"}[enabled], func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				townRoot := t.TempDir()
				if !enabled {
					writeOperatorHold(t, townRoot)
				}
				fake := newFakeCLI(nil)
				logger, lines := lineLogger()
				d := &Daemon{config: &Config{TownRoot: townRoot}, ctx: context.Background(), logger: logger, execCmd: fake.run,
					patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{Enabled: boolPtr(enabled)}}}}
				started := d.triggerSpecDispatch()
				synctest.Wait()
				if seats := d.specSeats.stamps != ""; started != enabled || seats != enabled {
					t.Errorf("started a tick = %v, read the seats = %v; want both %v", started, seats, enabled)
				}
				if !enabled && (d.specDispatchHeldAt.Load() != nil || countContaining(lines(), "spec_dispatch:") != 0) {
					t.Error("a switched-off patrol recorded specDispatchHeldAt or logged under the hold")
				}
			})
		})
	}
}

// gt-icmdq: the idle streak counts consecutive ticks that each observed the
// town. A tick that never ran under the operator hold, one that failed, and one
// whose report cannot be read each observed nothing, so the run ends there and
// the next idle tick counts from one instead of completing a streak the ticker
// never kept.
func TestSpecDispatchEndsTheIdleStreakWhenNoTickIsObserved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		hold      bool
		reply     cliReply
		wantStart bool
	}{
		{"the town hold", true, cliReply{}, false},
		{"a held report", false, cliReply{stdout: `{"hold": "operator dispatch hold present"}`}, true},
		{"a failed tick", false, cliReply{code: 1, stderr: "boom"}, true},
		{"an unreadable report", false, cliReply{stdout: "garbage"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			if tc.hold {
				writeOperatorHold(t, townRoot)
			}
			fake := newFakeCLI(func([]string) cliReply { return tc.reply })
			d := &Daemon{
				config:       &Config{TownRoot: townRoot},
				ctx:          context.Background(),
				logger:       log.New(io.Discard, "", 0),
				execCmd:      fake.run,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{Enabled: boolPtr(true)}}},
			}
			idle := idleTick(overlapLine)
			at := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
			for i := 0; i < attentionDispatchIdleTicks-1; i++ {
				d.dispatchIdle.Observe(idle, at.Add(time.Duration(i)*time.Minute))
			}
			if started := d.triggerSpecDispatch(); started != tc.wantStart {
				t.Fatalf("tick started = %v, want %v", started, tc.wantStart)
			}
			d.specDispatchCycles.Wait()

			if got := d.dispatchIdle.Status().Streak; got != 0 {
				t.Fatalf("Streak = %d after a tick that observed nothing, want 0", got)
			}
			// The next idle tick counts from one, a minute on and so inside the
			// ticker's own cadence: four idle ticks, the tick that observed
			// nothing and one more must not raise the five-tick item.
			d.dispatchIdle.Observe(idle, at.Add(4*time.Minute))
			if got := d.dispatchIdle.Status().Streak; got != 1 {
				t.Fatalf("Streak = %d after one idle tick on, want 1", got)
			}
		})
	}
}

// gt-icmdq: a seat picture that will not parse starts no tick, so the run of
// idle ticks ends there rather than resuming across the ticks that never ran.
func TestSpecDispatchSeatsUnreadableEndsTheIdleStreak(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeSpecSeatTown(t, root, specSeatPool("claude-sonnet", 2))
	d, _, _ := specSeatDaemon(t, root)
	writeSpecSeatBody(t, root, `{"type": "town-settings", "version": 1, "polecat_pool": {"seats":`)

	idle := idleTick(overlapLine)
	at := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	for i := 0; i < attentionDispatchIdleTicks-1; i++ {
		d.dispatchIdle.Observe(idle, at.Add(time.Duration(i)*time.Minute))
	}
	if specSeatTick(d) {
		t.Fatal("the ticker ticked on a seat file that does not parse")
	}
	if got := d.dispatchIdle.Status().Streak; got != 0 {
		t.Fatalf("Streak = %d after a tick the seat file stopped, want 0", got)
	}
}

// The tick line states how many pool beads' design and notes the tick showed
// and how many the daemon's cache answered, and how many the per-tick limit
// left unread; a tick that kept no cache adds nothing (gt-l0vlf).
func TestSpecDispatchTickLineStatesDetailReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		out  string
		want string
	}{
		{"warm", `{"candidates": 2, "details_fetched": 0, "details_cached": 180}`, "; design/notes: 0 fetched, 180 cached"},
		{"cold", `{"candidates": 2, "details_fetched": 40, "details_cached": 0, "details_unread": 140}`, "; design/notes: 40 fetched, 0 cached, 140 unread"},
		{"none", `{"candidates": 2}`, ""},
	} {
		lines := (&Daemon{}).formatSpecDispatchReport(wireOut(tc.out))
		got := lines[0]
		if tc.want == "" {
			if strings.Contains(got, "design/notes") {
				t.Errorf("%s: tick line %q names design/notes reads though the tick kept no cache", tc.name, got)
			}
			continue
		}
		if !strings.HasSuffix(got, tc.want) {
			t.Errorf("%s: tick line %q does not end %q", tc.name, got, tc.want)
		}
	}
}

// A candidate the tick skips because a blocking dependency is unresolved
// reaches the tick line the operator reads, naming the blocker and the status
// the read gave it (gt-ndad8).
func TestSpecDispatchTickLineNamesABlockedSkip(t *testing.T) {
	t.Parallel()
	out := `{"roster": "claude-sonnet 1/2", "candidates": 1, "dispatched": [], "refused": [], "planning": [],` +
		`"skipped": [{"bead": "gt-ndad8", "line": "gt-ndad8: blocked by gt-frtad (deferred)"}], "failed": []}`
	lines := (&Daemon{}).formatSpecDispatchReport(wireOut(out))
	if len(lines) == 0 {
		t.Fatal("a tick with one blocked candidate logged nothing")
	}
	if want := "skipped: gt-ndad8 (blocked by gt-frtad (deferred))"; !strings.Contains(lines[0], want) {
		t.Errorf("tick line %q does not name %q", lines[0], want)
	}
}

// The tick the daemon starts names the daemon to the cache it keeps between
// ticks, so a restarted daemon starts it empty (gt-l0vlf).
func TestSpecDispatchCommandNamesTheCacheOwner(t *testing.T) {
	t.Parallel()
	gt := newFakeCLI(nil)
	d := &Daemon{ctx: t.Context(), config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), gtPath: "gt", execCmd: gt.run}
	_, _ = d.runSpecDispatchCommand(time.Minute)
	calls := gt.recorded()
	if len(calls) != 1 {
		t.Fatalf("recorded %d gt calls, want 1", len(calls))
	}
	want := dispatch.SpecDetailOwnerEnv + "=" + specDetailOwner
	for _, kv := range calls[0].env {
		if kv == want {
			return
		}
	}
	t.Errorf("tick env lacks %q", want)
}

// The bound is the one-sling bound plus an allowance for each sling past the
// first, so a tick slinging three beads gets more time than one slinging one,
// and never a zero bound (gt-bbfpr).
func TestSpecDispatchBoundScalesWithMaxPerTick(t *testing.T) {
	t.Parallel()
	const timeout = 5 * time.Minute
	one := specDispatchBound(timeout, 1)
	if one != timeout {
		t.Errorf("bound for one sling = %v, want %v", one, timeout)
	}
	if got := specDispatchBound(timeout, 0); got != one {
		t.Errorf("bound for max_per_tick 0 = %v, want the one-sling bound %v", got, one)
	}
	three := specDispatchBound(timeout, 3)
	if three <= one {
		t.Errorf("bound for 3 slings = %v, want more than the bound for 1 (%v)", three, one)
	}
	if want := timeout + 2*specDispatchSlingAllowance; three != want {
		t.Errorf("bound for 3 slings = %v, want %v", three, want)
	}
}

// The tick's bound reads max_per_tick from the patrol block the tick reads, and
// an absent block counts as one sling (gt-bbfpr).
func TestSpecDispatchMaxPerTickReadsThePatrolBlock(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	d := &Daemon{config: &Config{TownRoot: townRoot}}
	if got, err := d.specDispatchMaxPerTick(); err != nil || got != 1 {
		t.Errorf("no patrol block: max_per_tick = %d, err %v, want 1", got, err)
	}
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{MaxPerTick: 3}}}
	if err := SavePatrolConfig(townRoot, cfg); err != nil {
		t.Fatal(err)
	}
	if got, err := d.specDispatchMaxPerTick(); err != nil || got != 3 {
		t.Errorf("max_per_tick = %d, err %v, want 3 from the patrol block", got, err)
	}
}

// A tick killed after it slinged logs one dispatched line per sling it hooked
// before the report it never printed, with the elapsed time and the bound.
func TestSpecDispatchKilledTickLogsEachSlingItMade(t *testing.T) {
	t.Parallel()
	partial := strings.Repeat("  ✓ "+dispatch.SlingHookedLine("p")+"\n", 2)
	fake := newFakeCLI(func([]string) cliReply { return cliReply{stdout: partial, code: 1, stderr: "signal: killed"} })
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)

	d.runSpecDispatch()

	got := lines()
	if n := countContaining(got, "spec_dispatch: dispatched:", "hooked before the tick failed"); n != 2 {
		t.Errorf("dispatched lines = %d, want one per sling hooked (2): %v", n, got)
	}
	bound := specDispatchBound(specDispatchTimeout, 1).String() + " bound"
	if n := countContaining(got, "spec_dispatch: tick failed after", bound, "signal: killed"); n != 1 {
		t.Errorf("failure line with elapsed time and bound = %d, want one: %v", n, got)
	}
}

// A tick killed before it hooked any sling logs the failure with the elapsed
// time and the bound, and no dispatched line.
func TestSpecDispatchKilledTickBeforeAnySlingLogsNoDispatch(t *testing.T) {
	t.Parallel()
	fake := newFakeCLI(func([]string) cliReply { return cliReply{code: 1, stderr: "signal: killed"} })
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)

	d.runSpecDispatch()

	got := lines()
	if n := countContaining(got, "dispatched:"); n != 0 {
		t.Errorf("dispatched lines = %d, want none: %v", n, got)
	}
	if n := countContaining(got, "spec_dispatch: tick failed after", specDispatchBound(specDispatchTimeout, 1).String()+" bound"); n != 1 {
		t.Errorf("failure line with elapsed time and bound = %d, want one: %v", n, got)
	}
}

// killedExitError is a command a signal killed as os/exec reports one: an
// *exec.ExitError that carries no exit code (ExitCode is -1) and the signal's
// text (gt-17f7kl).
type killedExitError struct{ sig string }

func (e killedExitError) Error() string { return "signal: " + e.sig }
func (e killedExitError) ExitCode() int { return -1 }

// A tick a signal ended returns its signal alone: its last stderr line is the
// warning the reading tick wrote, not the cause of the ending. A tick that
// exited 1 keeps its stderr line, which is the cause (gt-17f7kl).
func TestSpecDispatchCommandSignalEndDoesNotAppendStderr(t *testing.T) {
	t.Parallel()
	const warning = "spec dispatch: Dolt server host.docker.internal is remote; rig databases are not checked on disk"
	tests := []struct {
		name  string
		reply cliReply
		want  string
	}{
		{
			name:  "a signal ended it",
			reply: cliReply{stderr: warning, startErr: killedExitError{sig: "terminated"}},
			want:  "signal: terminated",
		},
		{
			name:  "it exited 1",
			reply: cliReply{code: 1, stderr: "error: the board read failed"},
			want:  "exit status 1: error: the board read failed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeCLI(func([]string) cliReply { return tc.reply })
			d := specDispatchFake(t, fake, log.New(io.Discard, "", 0))

			_, err := d.runSpecDispatchCommand(time.Minute)

			if err == nil {
				t.Fatal("a command that failed returned no error")
			}
			if err.Error() != tc.want {
				t.Errorf("error = %q, want %q", err.Error(), tc.want)
			}
		})
	}
}

// The failed line names the bound when the bound is what ended the tick, and
// says nothing of an ender it cannot know: a child killed before its bound ran
// out (an external kill) and one that exited with a status are not named by
// the bound (gt-17f7kl).
func TestSpecDispatchFailureLineNamesTheBoundThatEndedTheTick(t *testing.T) {
	t.Parallel()
	bound := specDispatchBound(specDispatchTimeout, 1)
	const warning = "Warning: duplicate check degraded for /Users/sloan/gt/devops: ..."
	tests := []struct {
		name    string
		elapsed time.Duration
		reply   cliReply
		want    []string
		wantNot []string
	}{
		{
			name:    "the bound ended it",
			elapsed: bound,
			reply:   cliReply{stderr: warning, startErr: killedExitError{sig: "terminated"}},
			want:    []string{"tick failed after " + bound.String() + ": signal: terminated; ended by its " + bound.String() + " bound"},
			wantNot: []string{"duplicate check degraded"},
		},
		{
			name:    "it was killed before its bound",
			elapsed: 55 * time.Second,
			reply:   cliReply{stderr: warning, startErr: killedExitError{sig: "killed"}},
			want:    []string{"tick failed after 55s of its " + bound.String() + " bound: signal: killed"},
			wantNot: []string{"ended by", "duplicate check degraded"},
		},
		{
			name:    "it exited with a status",
			elapsed: bound,
			reply:   cliReply{code: 1, stderr: "error: the board read failed"},
			want:    []string{"tick failed after " + bound.String() + " of its " + bound.String() + " bound: exit status 1: error: the board read failed"},
			wantNot: []string{"ended by"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := clockwork.NewFakeClockAt(time.Date(2026, 11, 23, 20, 4, 0, 0, time.UTC))
			fake := newFakeCLI(func([]string) cliReply {
				clock.Advance(tc.elapsed)
				return tc.reply
			})
			logger, lines := lineLogger()
			d := specDispatchFake(t, fake, logger)
			d.clock = clock

			d.runSpecDispatch()

			got := lines()
			for _, want := range tc.want {
				if n := countContaining(got, want); n != 1 {
					t.Errorf("lines containing %q = %d, want one: %v", want, n, got)
				}
			}
			for _, not := range tc.wantNot {
				if n := countContaining(got, not); n != 0 {
					t.Errorf("lines containing %q = %d, want none: %v", not, n, got)
				}
			}
		})
	}
}

// A tick in flight when the daemon starts draining did not fail: the shutdown
// ended it, so it logs the canceled line once, still logs one dispatched line
// per sling it hooked before it stopped, keeps the failed line out, and leaves
// the idle-streak state the failed path resets alone (gt-qd4wbi).
func TestSpecDispatchTickCancelledByShutdownIsNotAFailure(t *testing.T) {
	t.Parallel()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 11, 23, 20, 4, 0, 0, time.UTC))
	const idle = `{"roster": "claude-sonnet 0/2", "candidates": 1,
		"skipped": [{"bead": "gt-a", "rig": "gastown", "line": "gt-a: clean, seats full"}]}`
	canceled := false
	fake := newFakeCLI(func([]string) cliReply {
		clock.Advance(55 * time.Second)
		if canceled {
			// Two slings hooked before the shutdown cut the tick, so its
			// partial output carries two hook lines and no report.
			return cliReply{stdout: strings.Repeat("  ✓ "+dispatch.SlingHookedLine("p")+"\n", 2), code: 1, stderr: "signal: terminated"}
		}
		return cliReply{stdout: string(wireOut(idle))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)
	d.clock = clock

	d.runSpecDispatch()
	streak := d.dispatchIdle.Status().Streak
	if streak != 1 {
		t.Fatalf("idle streak after one idle tick = %d, want 1: %v", streak, lines())
	}

	canceled = true
	d.draining.Store(true)
	d.runSpecDispatch()

	got := lines()
	const want = "spec_dispatch: tick canceled by the shutdown after 55s (exit status 1: signal: terminated); its slings, if any, were waited for by the drain"
	if n := countContaining(got, want); n != 1 {
		t.Errorf("canceled line = %d, want one %q: %v", n, want, got)
	}
	if n := countContaining(got, "spec_dispatch: dispatched:", "hooked before the tick was canceled by the shutdown"); n != 2 {
		t.Errorf("dispatched lines = %d, want one per sling hooked (2): %v", n, got)
	}
	if n := countContaining(got, "spec_dispatch: tick failed"); n != 0 {
		t.Errorf("failure lines = %d, want none: %v", n, got)
	}
	if after := d.dispatchIdle.Status().Streak; after != streak {
		t.Errorf("idle streak after the canceled tick = %d, want %d: the failure path's reset must not run: %v", after, streak, got)
	}
}

// A tick whose command is cut by the daemon context's cancellation is the
// shutdown ending it, not a failure (gt-qd4wbi): the line names the command's
// own error, and the idle streak the failed path would reset stays where it
// was (gt-3pdpjj).
func TestSpecDispatchTickCancelledByACancelledContextIsNotAFailure(t *testing.T) {
	t.Parallel()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 11, 23, 20, 4, 0, 0, time.UTC))
	const idle = `{"roster": "claude-sonnet 0/2", "candidates": 1,
		"skipped": [{"bead": "gt-a", "rig": "gastown", "line": "gt-a: clean, seats full"}]}`
	canceled := false
	fake := newFakeCLI(func([]string) cliReply {
		if canceled {
			clock.Advance(55 * time.Second)
			return cliReply{code: 1, stderr: "signal: killed"}
		}
		return cliReply{stdout: string(wireOut(idle))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)
	d.clock = clock
	ctx, cancel := context.WithCancel(context.Background())
	d.ctx = ctx

	d.runSpecDispatch()
	streak := d.dispatchIdle.Status().Streak
	if streak != 1 {
		t.Fatalf("idle streak after one idle tick = %d, want 1: %v", streak, lines())
	}

	canceled = true
	cancel()
	d.runSpecDispatch()

	got := lines()
	const want = "spec_dispatch: tick canceled by the shutdown after 55s (exit status 1: signal: killed); its slings, if any, were waited for by the drain"
	if n := countContaining(got, want); n != 1 {
		t.Errorf("canceled line = %d, want one %q: %v", n, want, got)
	}
	if n := countContaining(got, "spec_dispatch: tick failed"); n != 0 {
		t.Errorf("failure lines = %d, want none: %v", n, got)
	}
	if after := d.dispatchIdle.Status().Streak; after != streak {
		t.Errorf("idle streak after the canceled tick = %d, want %d: the failure path's reset must not run: %v", after, streak, got)
	}
}

// specDispatchFake is a daemon whose tick runs against fake, in a town with no
// patrol block, so the bound is the one-sling bound.
func specDispatchFake(t *testing.T, fake *fakeCLI, logger *log.Logger) *Daemon {
	t.Helper()
	return &Daemon{
		config:       &Config{TownRoot: t.TempDir()},
		ctx:          context.Background(),
		logger:       logger,
		gtPath:       "gt",
		execCmd:      fake.run,
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{Enabled: boolPtr(true)}}},
		// The pressure the tick line names is read through a seam, and a test
		// that does not set it must not read the host's /proc: the default is a
		// missing file, which the line reports as n/a (gt-ck5k7l).
		readCPUPSI: func(string) ([]byte, error) { return nil, fs.ErrNotExist },
	}
}

// A tick that decided something logs one 'tick took' line: the tick's length as
// the daemon timed it, then the phases the tick reported. The fake clock moves
// inside the tick, as a real tick takes time (gt-bqch0).
func TestSpecDispatchTickLogsItsDuration(t *testing.T) {
	t.Parallel()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC))
	const report = `{"candidates": 3, "roster_ns": 1000000000, "board_ns": 2000000000,
		"candidates_ns": 30000000000, "sling_ns": 5000000000}`
	fake := newFakeCLI(func([]string) cliReply {
		clock.Advance(40 * time.Second)
		return cliReply{stdout: string(wireOut(report))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)
	d.clock = clock

	d.runSpecDispatch()

	const want = "spec_dispatch: tick took 40s (roster 1s, board 2s, candidates 3 30s, sling 5s)"
	if n := countContaining(lines(), want); n != 1 {
		t.Errorf("tick took lines = %d, want one %q: %v", n, want, lines())
	}
}

// A tick whose roster cannot be read dispatches nothing, but it still ran the
// roster phase: its 'tick took' line names that phase's time, so a slow
// failing roster read is attributed to the roster (gt-co7sr).
func TestSpecDispatchRosterFailureLogsItsDuration(t *testing.T) {
	t.Parallel()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC))
	const report = `{"candidates": 0, "roster_ns": 3000000000, "errors": ["roster unreadable, not dispatching: no tmux server"]}`
	fake := newFakeCLI(func([]string) cliReply {
		clock.Advance(4 * time.Second)
		return cliReply{stdout: string(wireOut(report))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)
	d.clock = clock

	d.runSpecDispatch()

	const want = "spec_dispatch: tick took 4s (roster 3s, board 0s, candidates 0 0s, sling 0s)"
	if n := countContaining(lines(), want); n != 1 {
		t.Errorf("tick took lines = %d, want one %q: %v", n, want, lines())
	}
}

// A held tick decided nothing and runs no phase, so it logs no 'tick took' line.
func TestSpecDispatchHeldTickLogsNoDuration(t *testing.T) {
	t.Parallel()
	fake := newFakeCLI(func([]string) cliReply {
		return cliReply{stdout: `{"hold": "town parked by the operator"}`}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)

	d.runSpecDispatch()

	if n := countContaining(lines(), "tick took"); n != 0 {
		t.Errorf("tick took lines = %d for a held tick, want none: %v", n, lines())
	}
}

// The 'tick took' line carries the bd calls each phase made, after the times
// it already named, so a phase that is slow is also read by what it cost
// (gt-139dp). The CPU pressure is appended after them (gt-ck5k7l).
func TestSpecDispatchTickTookLineNamesItsPhaseCalls(t *testing.T) {
	t.Parallel()
	const report = `{"candidates": 3, "roster_ns": 1000000000, "board_ns": 2000000000,
		"candidates_ns": 30000000000, "sling_ns": 5000000000,
		"roster_calls": 41, "board_calls": 20, "candidates_calls": 15}`
	r, err := parseSpecDispatchReport(wireOut(report))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := specDispatchTookLine(r, 40*time.Second, "33.29/37.74")
	const want = "tick took 40s (roster 1s, board 2s, candidates 3 30s, sling 5s); roster 41 calls, board 20 calls, candidates 15 calls, cpu_psi=33.29/37.74"
	if got != want {
		t.Fatalf("tick took line = %q, want %q", got, want)
	}
	if !strings.Contains(got, "roster 41 calls, board 20 calls, candidates 15 calls") {
		t.Errorf("tick took line %q does not name the phase calls", got)
	}
}

// The 'tick took' line ends with the control VM's CPU pressure the tick ran
// under, read from the file's "some" line, or n/a when the file cannot be read
// or parsed: load1 did not explain the tick's length, so the pressure lets the
// next study join the two (gt-ck5k7l).
func TestSpecDispatchTickLogsTheControlVMCPUPSI(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		text string
		err  error
		want string
	}{
		{
			name: "a readable some line",
			text: "some avg10=33.29 avg60=37.74 avg300=35.26 total=1\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
			want: "cpu_psi=33.29/37.74",
		},
		{
			name: "a missing file",
			err:  fs.ErrNotExist,
			want: "cpu_psi=n/a",
		},
		{
			name: "a file with no some line",
			text: "full avg10=1.00 avg60=0.50 avg300=0.10 total=9\n",
			want: "cpu_psi=n/a",
		},
		{
			name: "a some line with no avg60",
			text: "some avg10=33.29 avg300=35.26 total=1\n",
			want: "cpu_psi=n/a",
		},
		{
			name: "a some line whose avg10 is not a number",
			text: "some avg10=many avg60=37.74 avg300=35.26 total=1\n",
			want: "cpu_psi=n/a",
		},
		{
			// A percentage cannot be below zero: a negative average is a
			// damaged file, not a pressure to print (gt-gomy4q).
			name: "a some line whose avg10 is negative",
			text: "some avg10=-1.00 avg60=37.74 avg300=35.26 total=1\n",
			want: "cpu_psi=n/a",
		},
		{
			name: "a some line whose avg60 is NaN",
			text: "some avg10=33.29 avg60=nan avg300=35.26 total=1\n",
			want: "cpu_psi=n/a",
		},
		{
			name: "a some line whose avg10 is infinite",
			text: "some avg10=inf avg60=37.74 avg300=35.26 total=1\n",
			want: "cpu_psi=n/a",
		},
		{
			name: "a some line whose avg60 is out of range",
			text: "some avg10=33.29 avg60=1e999 avg300=35.26 total=1\n",
			want: "cpu_psi=n/a",
		},
		{
			// The tick takes one sample: the file is read once and its
			// values are what the line carries (gt-gomy4q).
			name: "a some line read once for the tick",
			text: "some avg10=1.00 avg60=2.00 avg300=3.00 total=4\n",
			want: "cpu_psi=1.00/2.00",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeCLI(func([]string) cliReply { return cliReply{stdout: string(wireOut(`{"candidates": 0}`))} })
			logger, lines := lineLogger()
			d := specDispatchFake(t, fake, logger)
			readPath := ""
			reads := 0
			d.readCPUPSI = func(path string) ([]byte, error) {
				reads++
				readPath = path
				return []byte(c.text), c.err
			}

			d.runSpecDispatch()

			if readPath != specDispatchPressurePath {
				t.Errorf("pressure read path = %q, want %q", readPath, specDispatchPressurePath)
			}
			if reads != 1 {
				t.Errorf("pressure reads over one tick = %d, want exactly 1", reads)
			}
			var took []string
			for _, line := range lines() {
				if strings.Contains(line, "tick took") {
					took = append(took, line)
				}
			}
			if len(took) != 1 {
				t.Fatalf("tick took lines = %d, want one: %v", len(took), took)
			}
			if !strings.HasSuffix(took[0], c.want) {
				t.Errorf("tick took line %q does not end with %q", took[0], c.want)
			}
		})
	}
}

// A tick that read a roster logs the worktree probes that read paid for, beside
// the tick's timing, zero included: a roster whose polecats hold no hook shows
// the probe it did not run, and a tick that read no roster reports no count at
// all (gt-gg9hv.73).
func TestSpecDispatchTickLogsTheProbedWorktreeCount(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		report string
		want   string
	}{
		{"no count reported", `{"candidates": 0}`, ""},
		{"a roster that probed none", `{"candidates": 0, "probed_worktrees": 0}`, "spec_dispatch: roster probed 0 worktrees"},
		{"a roster that probed two", `{"candidates": 0, "probed_worktrees": 2}`, "spec_dispatch: roster probed 2 worktrees"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := newFakeCLI(func([]string) cliReply { return cliReply{stdout: string(wireOut(c.report))} })
			logger, lines := lineLogger()
			d := specDispatchFake(t, fake, logger)

			d.runSpecDispatch()

			got := countContaining(lines(), "roster probed")
			if c.want == "" {
				if got != 0 {
					t.Errorf("probed-worktree lines = %d, want none: %v", got, lines())
				}
				return
			}
			if n := countContaining(lines(), c.want); n != 1 {
				t.Errorf("probed-worktree lines = %d, want one %q: %v", n, c.want, lines())
			}
		})
	}
}

// A tick's census file is logged once the tick returns, as the daemon's census
// line, naming the busiest callers of the subprocess's bd reads (gt-139dp).
func TestSpecDispatchLogsItsCensus(t *testing.T) {
	t.Parallel()
	fake := newFakeCLIFor(func(c cliCall) cliReply {
		rows := []beads.CensusRow{
			{Verb: "show", Caller: "cmd.specRoster", Count: 30},
			{Verb: "mol wisp", Caller: "cmd.specBoard", Count: 12},
		}
		if err := beads.WriteCensusSink(dispatch.SpecCensusPath(c.dir), rows); err != nil {
			t.Errorf("writing the tick's census: %v", err)
		}
		return cliReply{stdout: string(wireOut(`{"candidates": 1}`))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)

	d.runSpecDispatch()

	const want = "spec_dispatch: bd census (spec dispatch): total=42 top: show@cmd.specRoster=30 mol wisp@cmd.specBoard=12"
	if n := countContaining(lines(), want); n != 1 {
		t.Errorf("census lines = %d, want one %q: %v", n, want, lines())
	}
}

// A background sling's rows are folded into the tick's census line under the
// sling label, and its per-run file is removed so no later tick counts it again
// (gt-3y319).
func TestSpecDispatchFoldsSlingCensus(t *testing.T) {
	t.Parallel()
	fake := newFakeCLIFor(func(c cliCall) cliReply {
		rows := []beads.CensusRow{{Verb: "show", Caller: "cmd.specRoster", Count: 30}}
		if err := beads.WriteCensusSink(dispatch.SpecCensusPath(c.dir), rows); err != nil {
			t.Errorf("writing the tick's census: %v", err)
		}
		return cliReply{stdout: string(wireOut(`{"candidates": 1}`))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)

	slingPath := dispatch.SpecSlingCensusPath(d.config.TownRoot, "test")
	if err := beads.WriteCensusSink(slingPath, []beads.CensusRow{
		{Verb: "show", Caller: "cmd.specSlingDuplicateCheck", Count: 7},
	}); err != nil {
		t.Fatal(err)
	}

	d.runSpecDispatch()

	const want = "spec_dispatch: bd census (spec dispatch): total=37 top: show@cmd.specRoster=30 sling: show@cmd.specSlingDuplicateCheck=7"
	if n := countContaining(lines(), want); n != 1 {
		t.Errorf("census lines = %d, want one %q: %v", n, want, lines())
	}
	if _, err := os.Stat(slingPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the sling's census file is still at %s after folding: %v", slingPath, err)
	}
}

// A sling census file the daemon cannot read is named once and kept for the
// next tick: dropping it would drop the calls it holds (gt-3y319).
func TestSpecDispatchKeepsASlingCensusItCannotRead(t *testing.T) {
	t.Parallel()
	fake := newFakeCLI(func([]string) cliReply {
		return cliReply{stdout: string(wireOut(`{"candidates": 0}`))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)
	slingPath := dispatch.SpecSlingCensusPath(d.config.TownRoot, "unreadable")
	if err := os.MkdirAll(filepath.Dir(slingPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(slingPath, []byte("not-a-row\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	d.runSpecDispatch()

	if n := countContaining(lines(), "bd census (sling): unreadable at", slingPath, "kept for the next tick"); n != 1 {
		t.Errorf("unreadable sling census lines = %d, want one naming the path: %v", n, lines())
	}
	if _, err := os.Stat(slingPath); err != nil {
		t.Errorf("the unreadable sling census was not kept: %v", err)
	}
}

// A sling census the daemon folds but cannot remove still counts in the line,
// since its rows are real calls, and the failed removal is named (gt-3y319).
func TestSpecDispatchReportsASlingCensusItCannotRemove(t *testing.T) {
	t.Parallel()
	fake := newFakeCLIFor(func(c cliCall) cliReply {
		rows := []beads.CensusRow{{Verb: "show", Caller: "cmd.specRoster", Count: 3}}
		if err := beads.WriteCensusSink(dispatch.SpecCensusPath(c.dir), rows); err != nil {
			t.Errorf("writing the tick's census: %v", err)
		}
		return cliReply{stdout: string(wireOut(`{"candidates": 0}`))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)
	slingPath := dispatch.SpecSlingCensusPath(d.config.TownRoot, "remove-fails")
	if err := beads.WriteCensusSink(slingPath, []beads.CensusRow{{Verb: "show", Caller: "cmd.specSling", Count: 2}}); err != nil {
		t.Fatal(err)
	}
	removeErr := errors.New("device busy")
	d.specCensusRemove = func(path string) error {
		if path == slingPath {
			return removeErr
		}
		return os.Remove(path)
	}

	d.runSpecDispatch()

	if n := countContaining(lines(), "bd census (sling): folded but not removed", slingPath, removeErr.Error()); n != 1 {
		t.Errorf("failed removal lines = %d, want one naming the path: %v", n, lines())
	}
	if n := countContaining(lines(), "sling: show@cmd.specSling=2"); n != 1 {
		t.Errorf("folded sling rows named %d times, want the line to count them: %v", n, lines())
	}
}

// A town path the sling census glob cannot parse leaves its rows unfolded, and
// the daemon says so once instead of passing over them (gt-3y319).
func TestSpecDispatchReportsASlingCensusItCannotList(t *testing.T) {
	t.Parallel()
	fake := newFakeCLI(func([]string) cliReply {
		return cliReply{stdout: string(wireOut(`{"candidates": 0}`))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)
	// A bracket makes the glob's pattern malformed.
	d.config.TownRoot = filepath.Join(t.TempDir(), "town[")

	d.runSpecDispatch()

	if n := countContaining(lines(), "bd census (sling): cannot list the sling census files"); n != 1 {
		t.Errorf("unlistable sling census lines = %d, want one: %v", n, lines())
	}
}

// A census line with no sling rows keeps the shape it had before slings
// reported: no sling label, and the tick's rows named as always (gt-3y319).
func TestSpecCensusLineOmitsAnEmptySlingSection(t *testing.T) {
	t.Parallel()
	tickRows := []beads.CensusRow{{Verb: "show", Caller: "cmd.specRoster", Count: 3}}
	if got, want := specCensusLine(tickRows, nil), beads.CensusTopRows(tickRows); got != want {
		t.Errorf("line = %q, want the tick's own rows %q", got, want)
	}
	slingRows := []beads.CensusRow{{Verb: "list", Caller: "cmd.specSlingOne", Count: 1}}
	if got, want := specCensusLine(nil, slingRows), "sling: list@cmd.specSlingOne=1"; got != want {
		t.Errorf("line = %q, want only the sling section %q", got, want)
	}
}

// The census file is this tick's alone: rows a killed tick left behind are
// cleared before the next one runs, so a tick that wrote nothing logs nothing
// rather than the last one's calls (gt-139dp).
func TestSpecDispatchKilledTickLogsNoStaleCensus(t *testing.T) {
	t.Parallel()
	fake := newFakeCLI(func([]string) cliReply { return cliReply{code: 1, stderr: "signal: killed"} })
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)
	stale := []beads.CensusRow{{Verb: "show", Caller: "cmd.specRoster", Count: 9}}
	if err := beads.WriteCensusSink(d.specDispatchCensusPath(), stale); err != nil {
		t.Fatal(err)
	}

	d.runSpecDispatch()

	if n := countContaining(lines(), "bd census (spec dispatch)"); n != 0 {
		t.Errorf("census lines = %d after a killed tick, want none: %v", n, lines())
	}
}

// A clean tick that leaves no census file is reported: the tick is told where
// to write, so a missing file is a census lost, not a tick that read nothing
// (gt-139dp).
func TestSpecDispatchReportsACensusItCannotRead(t *testing.T) {
	t.Parallel()
	fake := newFakeCLI(func([]string) cliReply {
		return cliReply{stdout: string(wireOut(`{"candidates": 1}`))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)

	d.runSpecDispatch()

	path := d.specDispatchCensusPath()
	if n := countContaining(lines(), "bd census (spec dispatch): unreadable at", path, "no such file"); n != 1 {
		t.Errorf("census error lines = %d, want one naming the path and the error: %v", n, lines())
	}
}

// A census file the daemon cannot clear costs observability and not the tick:
// the tick still runs, and one line names the path and the clear's error and
// marks the census unavailable, so the file's rows are not reported as this
// tick's (gt-139dp).
func TestSpecDispatchRunsWhenTheCensusCannotBeCleared(t *testing.T) {
	t.Parallel()
	fake := newFakeCLI(func([]string) cliReply {
		return cliReply{stdout: string(wireOut(`{"candidates": 1, "roster_ns": 1000000}`))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)
	stale := []beads.CensusRow{{Verb: "show", Caller: "cmd.specRoster", Count: 9}}
	if err := beads.WriteCensusSink(d.specDispatchCensusPath(), stale); err != nil {
		t.Fatal(err)
	}
	clearErr := errors.New("permission denied")
	removals := 0
	d.specCensusRemove = func(string) error {
		removals++
		return clearErr
	}

	d.runSpecDispatch()

	if got := len(fake.argvs("spec", "dispatch")); got != 1 {
		t.Errorf("tick runs = %d, want the tick to run once despite the census: %v", got, lines())
	}
	if n := countContaining(lines(), "tick took"); n != 1 {
		t.Errorf("tick took lines = %d, want the tick to have reported: %v", n, lines())
	}
	if removals != 1 {
		t.Errorf("census removals = %d, want one per tick", removals)
	}
	if n := countContaining(lines(), "bd census (spec dispatch): unavailable", d.specDispatchCensusPath(), clearErr.Error()); n != 1 {
		t.Errorf("unavailable census lines = %d, want one naming the path and the error: %v", n, lines())
	}
	if n := countContaining(lines(), "total=9"); n != 0 {
		t.Errorf("stale census rows logged %d times, want none: %v", n, lines())
	}
}

// A failed tick whose census file the tick left unreadable is reported with the
// path and the read error, not passed over in silence (gt-139dp).
func TestSpecDispatchReportsAFailedTicksUnreadableCensus(t *testing.T) {
	t.Parallel()
	fake := newFakeCLIFor(func(c cliCall) cliReply {
		path := dispatch.SpecCensusPath(c.dir)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Errorf("making the census directory: %v", err)
		}
		if err := os.WriteFile(path, []byte("not-a-row\n"), 0o600); err != nil {
			t.Errorf("planting an unreadable census: %v", err)
		}
		return cliReply{code: 1, stderr: "signal: killed"}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)

	d.runSpecDispatch()

	path := d.specDispatchCensusPath()
	if n := countContaining(lines(), "bd census (spec dispatch): unreadable at", path, "not verb@caller=count"); n != 1 {
		t.Errorf("unreadable census lines = %d, want one naming the path and the row error: %v", n, lines())
	}
}

// wireOut completes a fragment of a tick's JSON with the keys the dispatcher
// always writes, so a test states only the fields it is about. A fragment that
// is not a JSON object is returned as it is, and the parse reports it.
func wireOut(fragment string) []byte {
	var fields map[string]any
	if err := json.Unmarshal([]byte(fragment), &fields); err != nil {
		return []byte(fragment)
	}
	if _, ok := fields["roster"]; !ok {
		fields["roster"] = ""
	}
	if _, ok := fields["candidates"]; !ok {
		fields["candidates"] = 0
	}
	for _, k := range []string{"dispatched", "refused", "planning", "skipped", "failed"} {
		if _, ok := fields[k]; !ok {
			fields[k] = nil
		}
	}
	out, _ := json.Marshal(fields)
	return out
}

// A report missing one of the keys the dispatcher always writes is an error,
// not a report whose field reads as its zero value. The full report is the
// control: it parses.
func TestParseSpecDispatchReportRequiresTheAlwaysWrittenKeys(t *testing.T) {
	t.Parallel()
	const full = `{"roster": "claude-sonnet 1/2", "candidates": 1, "dispatched": null, "refused": null, "planning": null, "skipped": null, "failed": null}`
	for _, tc := range []struct {
		name    string
		out     string
		wantErr string
	}{
		{"the full report parses", full, ""},
		{"no roster", strings.Replace(full, `"roster": "claude-sonnet 1/2", `, "", 1), "roster"},
		{"no candidates", strings.Replace(full, `"candidates": 1, `, "", 1), "candidates"},
		{"no failed list", strings.Replace(full, `, "failed": null`, "", 1), "failed"},
		{"no skipped list", strings.Replace(full, `"skipped": null, `, "", 1), "skipped"},
		{"a tick line before the report", "sling progress\n" + full, ""},
		{"not an object", `["roster"]`, "parse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseSpecDispatchReport([]byte(tc.out))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("parse: %v, want success", err)
			case tc.wantErr == "parse" && err == nil:
				t.Fatal("parse succeeded, want an error")
			case tc.wantErr != "" && tc.wantErr != "parse" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Errorf("parse error = %v, want it to name the missing %q", err, tc.wantErr)
			}
		})
	}
}

// TestTickEffCensusFileMsLogged: the milliseconds in the tick's census file and
// in a background sling's file reach the daemon's census line, so the sling rows
// carry them too (gt-mru4en).
func TestTickEffCensusFileMsLogged(t *testing.T) {
	t.Parallel()
	fake := newFakeCLIFor(func(c cliCall) cliReply {
		rows := []beads.CensusRow{{Verb: "show", Caller: "cmd.specRoster", Count: 30, Ms: 9120}}
		if err := beads.WriteCensusSink(dispatch.SpecCensusPath(c.dir), rows); err != nil {
			t.Errorf("writing the tick's census: %v", err)
		}
		return cliReply{stdout: string(wireOut(`{"candidates": 1}`))}
	})
	logger, lines := lineLogger()
	d := specDispatchFake(t, fake, logger)

	slingPath := dispatch.SpecSlingCensusPath(d.config.TownRoot, "test")
	if err := beads.WriteCensusSink(slingPath, []beads.CensusRow{
		{Verb: "show", Caller: "cmd.specSlingDuplicateCheck", Count: 7, Ms: 640},
	}); err != nil {
		t.Fatal(err)
	}

	d.runSpecDispatch()

	const want = "spec_dispatch: bd census (spec dispatch): total=37 top: show@cmd.specRoster=30/9120ms sling: show@cmd.specSlingDuplicateCheck=7/640ms"
	if n := countContaining(lines(), want); n != 1 {
		t.Errorf("census lines = %d, want one %q: %v", n, want, lines())
	}
}
