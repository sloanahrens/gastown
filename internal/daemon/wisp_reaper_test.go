package daemon

import (
	"context"
	"database/sql"
	"database/sql/driver"
	_ "embed"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/reaper"
)

// TestTickWhileOffT1WispReaper: a tick while wisp_reaper is off opens no database; the same tick with the patrol on opens one (gt-d1v12f).
func TestTickWhileOffT1WispReaper(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			opened := 0
			d := &Daemon{
				config:    &Config{TownRoot: t.TempDir()},
				logger:    discardLogger,
				dogFeedFn: noFeed,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					WispReaper: &WispReaperConfig{Enabled: on, Databases: []string{"beads_db"}},
				}},
			}
			d.reaperOpenDBFn = func(string, time.Duration, time.Duration) (*beadsql.DB, error) {
				opened++
				return nil, errors.New("open skipped by the test")
			}
			d.triggerWispReaper()
			synctest.Wait()
			if got := opened > 0; got != on {
				t.Errorf("wisp_reaper on=%v opened a database = %v, want %v (%d open(s))", on, got, on, opened)
			}
		})
	}
}

func TestWispReaperInterval(t *testing.T) {
	t.Parallel()
	// Default (now 1h after Dog-driven refactor)
	if got := wispReaperInterval(nil); got != defaultWispReaperInterval {
		t.Errorf("expected default %v, got %v", defaultWispReaperInterval, got)
	}

	// Custom
	config := &DaemonPatrolConfig{
		Patrols: &PatrolsConfig{
			WispReaper: &WispReaperConfig{
				Enabled:     true,
				IntervalStr: "2h",
			},
		},
	}
	if got := wispReaperInterval(config); got != 2*time.Hour {
		t.Errorf("expected 2h, got %v", got)
	}

	// Invalid falls back to default
	config.Patrols.WispReaper.IntervalStr = "nope"
	if got := wispReaperInterval(config); got != defaultWispReaperInterval {
		t.Errorf("expected default for invalid, got %v", got)
	}
}

func TestWispReaperMaxAge(t *testing.T) {
	t.Parallel()
	if got := wispReaperMaxAge(nil); got != defaultWispMaxAge {
		t.Errorf("expected default %v, got %v", defaultWispMaxAge, got)
	}

	config := &DaemonPatrolConfig{
		Patrols: &PatrolsConfig{
			WispReaper: &WispReaperConfig{
				Enabled:   true,
				MaxAgeStr: "48h",
			},
		},
	}
	if got := wispReaperMaxAge(config); got != 48*time.Hour {
		t.Errorf("expected 48h, got %v", got)
	}
}

func TestWispDeleteAge(t *testing.T) {
	t.Parallel()
	if got := wispDeleteAge(nil); got != defaultWispDeleteAge {
		t.Errorf("expected default %v, got %v", defaultWispDeleteAge, got)
	}

	config := &DaemonPatrolConfig{
		Patrols: &PatrolsConfig{
			WispReaper: &WispReaperConfig{
				Enabled:      true,
				DeleteAgeStr: "336h",
			},
		},
	}
	if got := wispDeleteAge(config); got != 14*24*time.Hour {
		t.Errorf("expected 336h, got %v", got)
	}
}

func TestDefaultReaperIntervalIsOneHour(t *testing.T) {
	t.Parallel()
	// Verify the default changed from 30m to 1h per issue gt-caf7.
	if defaultWispReaperInterval != 1*time.Hour {
		t.Errorf("expected default interval 1h, got %v", defaultWispReaperInterval)
	}
}

// TestDefaultStaleIssueAgeMatchesFormula is the regression guard for gt-2qzr.
// The daemon used to hardcode 7d and inject it on the dog path, overriding the
// mol-dog-reaper formula's 720h default; agent beads are idle by design and
// were 8d old, so the shorter threshold swept every agent bead in the town.
func TestDefaultStaleIssueAgeMatchesFormula(t *testing.T) {
	t.Parallel()
	if defaultStaleIssueAge != 30*24*time.Hour {
		t.Fatalf("defaultStaleIssueAge = %v, want 720h to match the mol-dog-reaper formula default",
			defaultStaleIssueAge)
	}
	if got := wispReaperStaleIssueAge(nil); got != defaultStaleIssueAge {
		t.Fatalf("wispReaperStaleIssueAge(nil) = %v, want %v", got, defaultStaleIssueAge)
	}
}

func TestWispReaperStaleIssueAge(t *testing.T) {
	t.Parallel()
	config := &DaemonPatrolConfig{
		Patrols: &PatrolsConfig{
			WispReaper: &WispReaperConfig{StaleIssueAgeStr: "45d"},
		},
	}
	// The formula renders the default as "30d"; time.ParseDuration rejects that
	// as "unknown unit d", so the day suffix has to be understood here.
	if got := wispReaperStaleIssueAge(config); got != 45*24*time.Hour {
		t.Errorf("expected 45d, got %v", got)
	}

	config.Patrols.WispReaper.StaleIssueAgeStr = "nope"
	if got := wispReaperStaleIssueAge(config); got != defaultStaleIssueAge {
		t.Errorf("expected default for invalid, got %v", got)
	}
}

func TestWispReaperAutoCloseKnob(t *testing.T) {
	t.Parallel()
	yes, no := true, false

	// Unset is not disarmed: the knob exists to disarm, so absence must not
	// silently change behavior.
	if WispReaperAutoCloseDisarmed(nil) {
		t.Error("nil config should not be disarmed")
	}
	if WispReaperAutoCloseDisarmed(&DaemonPatrolConfig{Patrols: &PatrolsConfig{}}) {
		t.Error("config without a wisp_reaper section should not be disarmed")
	}

	unset := &DaemonPatrolConfig{Patrols: &PatrolsConfig{WispReaper: &WispReaperConfig{}}}
	if WispReaperAutoCloseDisarmed(unset) {
		t.Error("unset auto_close should not be disarmed")
	}
	// A sweep of the durable issue tracker nobody asked for is the gt-2qzr
	// failure, so auto-close needs an explicit opt-in.
	if wispReaperAutoCloseEnabled(unset) {
		t.Error("unset auto_close should leave auto-close off")
	}

	armed := &DaemonPatrolConfig{Patrols: &PatrolsConfig{WispReaper: &WispReaperConfig{AutoClose: &yes}}}
	if WispReaperAutoCloseDisarmed(armed) {
		t.Error("auto_close=true should not be disarmed")
	}
	if !wispReaperAutoCloseEnabled(armed) {
		t.Error("auto_close=true should enable auto-close")
	}

	disarmed := &DaemonPatrolConfig{Patrols: &PatrolsConfig{WispReaper: &WispReaperConfig{AutoClose: &no}}}
	if !WispReaperAutoCloseDisarmed(disarmed) {
		t.Error("auto_close=false should be disarmed")
	}
	if wispReaperAutoCloseEnabled(disarmed) {
		t.Error("auto_close=false should disarm auto-close")
	}
}

// With no town endpoint the host is the local default.
func TestDoltServerHostDefaultsToLocalhost(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}}
	if got := d.doltServerHost(); got != "127.0.0.1" {
		t.Fatalf("doltServerHost() = %q, want default localhost", got)
	}
}

func TestDoltServerHostUsesConfiguredTownHost(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	doltDataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(doltDataDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(doltDataDir, "config.yaml"), []byte("listener:\n  host: 127.0.0.2\n  port: 5507\n"), 0644); err != nil {
		t.Fatal(err)
	}

	d := &Daemon{config: &Config{TownRoot: townRoot}}
	if got := d.doltServerHost(); got != "127.0.0.2" {
		t.Fatalf("doltServerHost() = %q, want configured host", got)
	}
}

// TestTriggerWispReaper_SkipsWhenNotDue is the regression test for
// gt-ima2/gt-gxpwc applied to wisp_reaper: with a recent last-run record on
// disk, the trigger must decline to start a cycle rather than firing on
// every tick (or every restart) regardless of the persisted schedule.
func TestTriggerWispReaper_SkipsWhenNotDue(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := savePatrolLastRun(townRoot, "wisp_reaper", time.Now()); err != nil {
		t.Fatalf("seed last run: %v", err)
	}

	var buf strings.Builder
	d := &Daemon{
		logger: log.New(&buf, "", 0),
		config: &Config{TownRoot: townRoot},
		patrolConfig: &DaemonPatrolConfig{
			Patrols: &PatrolsConfig{
				WispReaper: &WispReaperConfig{Enabled: true},
			},
		},
	}

	d.triggerWispReaper()
	if d.wispReaperRunning.Load() {
		t.Error("a declined trigger must not set the running guard")
	}
	if !strings.Contains(buf.String(), "not due") {
		t.Errorf("expected a not-due log line, got: %q", buf.String())
	}
}

// reaperSweepFake answers the one query the inline auto-close sweep issues —
// the stale-issue SELECT — with a fixed candidate set, so the daemon's handling
// of the sweep's outcomes can be driven without a live Dolt server. Any other
// statement is an error: the sweep may only reach the write path when it is
// meant to, and a fake that quietly accepted an UPDATE would hide a soft refusal
// leaking into a close.
type reaperSweepFake struct {
	mu      sync.Mutex
	writes  []string
	rows    [][]driver.Value
	nextID  uint64
	nextRow int
}

func (s *reaperSweepFake) rowsFor(cutoff time.Time) [][]driver.Value {
	s.mu.Lock()
	defer s.mu.Unlock()
	var stale [][]driver.Value
	for _, row := range s.rows {
		updatedAt, ok := row[2].(time.Time)
		if !ok || !updatedAt.Before(cutoff) {
			continue
		}
		stale = append(stale, row)
	}
	return stale
}

func (s *reaperSweepFake) recordWrite(query string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = append(s.writes, query)
}

func (s *reaperSweepFake) recordedWrites() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.writes...)
}

// openReaperSweepFake registers a driver over the fake and returns a handle to
// it, in the shape the daemon's autoCloseDB takes.
func openReaperSweepFake(t *testing.T, staleIssues [][]driver.Value) (*beadsql.DB, *reaperSweepFake) {
	t.Helper()
	fake := &reaperSweepFake{rows: staleIssues}
	driverName := fmt.Sprintf("fake_wisp_reaper_%d", atomic.AddUint64(&reaperSweepFakeDriverID, 1))
	sql.Register(driverName, &reaperSweepDriver{state: fake})
	raw, err := sql.Open(driverName, "")
	if err != nil {
		t.Fatalf("open fake db: %v", err)
	}
	db, err := beadsql.New(context.Background(), raw, "hq")
	if err != nil {
		t.Fatalf("open fake db: %v", err)
	}
	return db, fake
}

var reaperSweepFakeDriverID uint64

type reaperSweepDriver struct{ state *reaperSweepFake }

func (d *reaperSweepDriver) Open(string) (driver.Conn, error) {
	return &reaperSweepConn{state: d.state}, nil
}

type reaperSweepConn struct{ state *reaperSweepFake }

func (c *reaperSweepConn) Prepare(string) (driver.Stmt, error) {
	return nil, fmt.Errorf("prepare not implemented")
}

func (c *reaperSweepConn) Close() error { return nil }

func (c *reaperSweepConn) Begin() (driver.Tx, error) { return reaperSweepTx{}, nil }

func (c *reaperSweepConn) CheckNamedValue(*driver.NamedValue) error { return nil }

func (c *reaperSweepConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if query == beadsql.SchemaLevelQuery {
		return &reaperSweepRows{cols: []string{"version"}, rows: [][]driver.Value{{int64(beadsql.SchemaVersion)}}}, nil
	}
	if !strings.Contains(query, "SELECT i.id, i.title, i.updated_at FROM issues i WHERE") {
		return nil, fmt.Errorf("unexpected query on the auto-close sweep: %s", query)
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("stale-issue SELECT carried no cutoff argument")
	}
	cutoff, ok := args[0].Value.(time.Time)
	if !ok {
		return nil, fmt.Errorf("stale-issue SELECT cutoff = %#v, want a time", args[0].Value)
	}
	return &reaperSweepRows{rows: c.state.rowsFor(cutoff)}, nil
}

func (c *reaperSweepConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.state.recordWrite(query)
	return nil, fmt.Errorf("the below-floor sweep must not write, but issued: %s", query)
}

type reaperSweepTx struct{}

func (reaperSweepTx) Commit() error   { return nil }
func (reaperSweepTx) Rollback() error { return nil }

type reaperSweepRows struct {
	cols []string // nil: the stale-issue SELECT's columns
	rows [][]driver.Value
	next int
}

func (r *reaperSweepRows) Columns() []string {
	if r.cols != nil {
		return r.cols
	}
	return []string{"id", "title", "updated_at"}
}
func (r *reaperSweepRows) Close() error { return nil }

func (r *reaperSweepRows) Next(dest []driver.Value) error {
	if r.next >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.next])
	r.next++
	return nil
}

// TestAutoCloseDBSoftRefusalDoesNotFailTheStep covers the daemon half of
// gt-ecpj. The inline fallback is what a failed Dog dispatch lands on, so a
// below-floor stale-age treated as an error here fails the auto-close step and
// stops the reaper — the stop the soft refusal exists to remove. The sweep must
// instead log the notice, report nothing closed, and leave the issues alone.
func TestAutoCloseDBSoftRefusalDoesNotFailTheStep(t *testing.T) {
	t.Parallel()
	// Two open issues, long past the floor: the below-floor threshold reaches
	// both, so the notice has a real set to name.
	db, fake := openReaperSweepFake(t, [][]driver.Value{
		{"hq-a", "abandoned hq-a", time.Now().UTC().Add(-60 * 24 * time.Hour)},
		{"hq-b", "abandoned hq-b", time.Now().UTC().Add(-60 * 24 * time.Hour)},
	})
	t.Cleanup(func() { _ = db.Close() })

	var buf strings.Builder
	d := &Daemon{logger: log.New(&buf, "", 0)}

	closed, err := d.autoCloseDB(db, "hq", time.Hour, false)
	if err != nil {
		t.Fatalf("autoCloseDB below the floor returned error %v, want the refusal to be soft", err)
	}
	if closed != 0 {
		t.Errorf("autoCloseDB below the floor closed %d issues, want 0", closed)
	}
	if writes := fake.recordedWrites(); len(writes) != 0 {
		t.Errorf("below-floor sweep issued %d write(s), want none: %v", len(writes), writes)
	}
	logged := buf.String()
	if !strings.Contains(logged, reaper.FloorNotice(time.Hour, 2)) {
		t.Errorf("cycle log = %q, want the below-floor notice naming the 2 candidates that threshold would take", logged)
	}
}

// TestAutoCloseDBCarriesTheRefusalIntoTheLog pins that the daemon reports the
// way the command does: the notice is the refusal, so it has to reach the log a
// patrol reader sees, with the threshold that was asked for and the size of the
// set it would take.
func TestAutoCloseDBCarriesTheRefusalIntoTheLog(t *testing.T) {
	t.Parallel()
	db, _ := openReaperSweepFake(t, [][]driver.Value{
		{"hq-a", "abandoned hq-a", time.Now().UTC().Add(-60 * 24 * time.Hour)},
	})
	t.Cleanup(func() { _ = db.Close() })

	var buf strings.Builder
	d := &Daemon{logger: log.New(&buf, "", 0)}

	if _, err := d.autoCloseDB(db, "hq", 24*time.Hour, false); err != nil {
		t.Fatalf("autoCloseDB below the floor: %v", err)
	}
	logged := buf.String()
	for _, want := range []string{"wisp_reaper: hq:", "24h0m0s", reaper.MinStaleIssueAge.String(), "1 candidate(s)"} {
		if !strings.Contains(logged, want) {
			t.Errorf("cycle log = %q, want it to carry %q", logged, want)
		}
	}
}

// TestAutoCloseDBDryRunCycleCountsARefusalAsNothing covers the dry-run cycle:
// the sweep returns the set the mis-set threshold would take, and the cycle
// summary must not fold that count in as closed — a live run refuses the same
// threshold, so the number would be a close count for a write that cannot
// happen (gt-ecpj).
func TestAutoCloseDBDryRunCycleCountsARefusalAsNothing(t *testing.T) {
	t.Parallel()
	db, _ := openReaperSweepFake(t, [][]driver.Value{
		{"hq-a", "abandoned hq-a", time.Now().UTC().Add(-60 * 24 * time.Hour)},
	})
	t.Cleanup(func() { _ = db.Close() })

	var buf strings.Builder
	d := &Daemon{logger: log.New(&buf, "", 0)}

	closed, err := d.autoCloseDB(db, "hq", time.Hour, true)
	if err != nil {
		t.Fatalf("dry-run autoCloseDB below the floor: %v", err)
	}
	if closed != 0 {
		t.Errorf("dry-run cycle counted %d auto-closed, want 0: the threshold is refused", closed)
	}
	if !strings.Contains(buf.String(), reaper.FloorNotice(time.Hour, 1)) {
		t.Errorf("cycle log = %q, want the below-floor notice", buf.String())
	}
}

// TestDoltUserInfoFeedsEveryReaperOpenDB covers the daemon half of the Dolt
// credential rule: every connection the reaper opens carries the town's
// configured user[:password], so a call site that dropped the password for a
// bare root user cannot pass as a town that authenticates (gt-1911b).
//
// The value is read at runtime and its use read off the call sites, because a
// connection to a live server is what would show the difference. The scan that
// reads them is pinned on a planted bare-user call.
func TestDoltUserInfoFeedsEveryReaperOpenDB(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeTownDoltSettings(t, townRoot, `{"user":"sweep","password":"s3cret"}`)
	d := &Daemon{config: &Config{TownRoot: townRoot}}
	const userInfo = "sweep:s3cret"
	if got := d.doltUserInfo(); got != userInfo {
		t.Fatalf("doltUserInfo() = %q, want %q from the town's operational.dolt user and password", got, userInfo)
	}

	users := scanReaperConnectionUsers(t, "wisp_reaper.go", []byte(wispReaperSource))
	if len(users) == 0 {
		t.Fatalf("no reaper.OpenDB or reaper.DiscoverDatabases call in wisp_reaper.go — the scan would pass vacuously")
	}
	for i, got := range users {
		if !carriesDoltUserInfo(got) {
			t.Errorf("reaper connection %d is opened with %s, want d.doltUserInfo(): a bare user drops the town's password", i+1, got)
		}
	}

	// The scan is the assertion above, so pin it on the call it exists to
	// catch. A walk that stopped matching this shape would read a clean file.
	const planted = `package daemon

func planted(d *Daemon, host string, port int, name string, to time.Duration) {
	_, _ = reaper.OpenDB("root", host, port, name, to, to)
	_ = reaper.DiscoverDatabases(d.doltUserInfo(), host, port)
}
`
	got := scanReaperConnectionUsers(t, "planted_reaper.go", []byte(planted))
	if len(got) != 2 || got[0] != `"root"` || got[1] != "d.doltUserInfo()" {
		t.Fatalf("scan of a planted bare root user = %q, want the bare user then d.doltUserInfo()", got)
	}
	if carriesDoltUserInfo(got[0]) {
		t.Error("a connection opened with a bare root user passed the check: a regressed call site would read as clean")
	}
}

// wispReaperSource is wisp_reaper.go as this test binary was built from it. A
// path resolved at run time (runtime.Caller) need not name the source the test
// was compiled against — a trimmed build moves the source, and `go test` can
// run the binary from outside the tree — so the scan reads the copy the
// assertions are about.
//
//go:embed wisp_reaper.go
var wispReaperSource string

// A panic at the open seam ends the pass, not the daemon (gt-r2r38j).
func TestPatrolGuardWispReaperSurvivesAPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var reached atomic.Bool
		d := &Daemon{
			config:    &Config{TownRoot: t.TempDir()},
			logger:    discardLogger,
			dogFeedFn: func(string, map[string]interface{}) error { return nil },
			patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
				WispReaper: &WispReaperConfig{Enabled: true, Databases: []string{"beads_db"}},
			}},
		}
		d.reaperOpenDBFn = func(string, time.Duration, time.Duration) (*beadsql.DB, error) {
			reached.Store(true)
			panic("open boom")
		}
		d.triggerWispReaper()
		synctest.Wait()

		if !reached.Load() {
			t.Fatal("the pass never reached the open seam")
		}
		if d.wispReaperRunning.Load() {
			t.Error("wispReaperRunning is still true after the pass ended")
		}
		recs := d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 || recs[0].step != "patrol:wisp_reaper" || recs[0].value != "open boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:wisp_reaper record for the open panic", recs)
		}
	})
}

// carriesDoltUserInfo reports whether a reaper connection made with the
// argument arg carries the town's Dolt user and password.
func carriesDoltUserInfo(arg string) bool { return arg == "d.doltUserInfo()" }

// scanReaperConnectionUsers returns the source text of the argument each
// reaper.OpenDB and reaper.DiscoverDatabases call in the named source
// connects with, in the order the calls appear. It matches on the AST, so a
// comment quoting the call is not a call site.
func scanReaperConnectionUsers(t *testing.T, name string, src []byte) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var users []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != "reaper" {
			return true
		}
		if sel.Sel.Name != "OpenDB" && sel.Sel.Name != "DiscoverDatabases" {
			return true
		}
		if len(call.Args) == 0 {
			users = append(users, "(no arguments)")
			return true
		}
		arg := call.Args[0]
		users = append(users, string(src[fset.Position(arg.Pos()).Offset:fset.Position(arg.End()).Offset]))
		return true
	})
	return users
}
