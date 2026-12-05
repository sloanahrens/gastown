package testutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeResets stands in for resetDoltDatabase in the pool's unit tests.
type fakeResets struct {
	mu    sync.Mutex
	calls []string // "<database>@<commit>"
	fail  map[string]error
}

func (r *fakeResets) reset(e *doltPoolEntry, commit string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, e.name+"@"+commit)
	return r.fail[e.name]
}

func (r *fakeResets) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

// newFakeDoltPool is a pool whose databases were never created: each entry's
// initial commit is "init<i>", resets are recorded, and a lease that finds
// nothing free fails at once. Call it inside a synctest bubble when a lease
// must block: p.freed is made here, and a channel made outside the bubble never
// counts as durably blocked, so the fake clock would not advance.
func newFakeDoltPool(t *testing.T, spares, sqlDBs int) (*doltDBPool, *fakeResets) {
	t.Helper()
	p, err := newDoltDBPool(0, spares, sqlDBs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)
	for i, e := range p.all() {
		e.initCommit = fmt.Sprintf("init%d", i)
		e.head = e.initCommit
	}
	r := &fakeResets{fail: map[string]error{}}
	p.reset = r.reset
	p.wait = 0
	return p, r
}

func TestDoltPoolReturnsALeaseResetWhenItsTestEnds(t *testing.T) {
	t.Parallel()
	p, resets := newFakeDoltPool(t, 1, 0)
	var first, second string
	t.Run("first", func(t *testing.T) { first = p.leaseForTest(t, leaseInit).name })
	if got, want := resets.all(), []string{first + "@init0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("resets after the first test = %q, want %q", got, want)
	}
	t.Run("second", func(t *testing.T) { second = p.leaseForTest(t, leaseInit).name })
	if second != first {
		t.Fatalf("second lease = %s, want the one database %s back", second, first)
	}
	if p.leases != 2 || p.reuses != 1 || p.peak != 1 || p.inUse != 0 {
		t.Errorf("leases %d reuses %d peak %d inUse %d, want 2 1 1 0", p.leases, p.reuses, p.peak, p.inUse)
	}
}

// cleanupTB records the cleanups a lease registers, so a test can run them
// the way the testing package does when a test ends — failed or not.
type cleanupTB struct {
	testing.TB
	cleanups []func()
	failed   bool
}

func (c *cleanupTB) Cleanup(f func()) { c.cleanups = append(c.cleanups, f) }
func (c *cleanupTB) Name() string     { return "TestThatFails" }
func (c *cleanupTB) Errorf(string, ...any) {
	c.failed = true
}

func TestDoltPoolReturnsTheLeaseOfAFailedTest(t *testing.T) {
	t.Parallel()
	p, resets := newFakeDoltPool(t, 1, 0)
	failing := &cleanupTB{TB: t}
	e := p.leaseForTest(failing, leaseInit)
	if len(failing.cleanups) != 1 {
		t.Fatalf("lease registered %d cleanups, want 1: the release must be a t.Cleanup, which runs for a failed test too", len(failing.cleanups))
	}
	failing.failed = true // the test fails; the testing package still runs its cleanups
	for i := len(failing.cleanups) - 1; i >= 0; i-- {
		failing.cleanups[i]()
	}
	if got := resets.all(); len(got) != 1 || got[0] != e.name+"@init0" {
		t.Fatalf("resets = %q, want the failed test's lease reset", got)
	}
	if _, err := p.acquire(leaseInit, "next", ""); err != nil {
		t.Fatalf("lease after a failed test: %v", err)
	}
}

func TestDoltPoolExhaustedFailsWithoutCreatingADatabase(t *testing.T) {
	t.Parallel()
	p, resets := newFakeDoltPool(t, 1, 1)
	if _, err := p.acquire(leaseInit, "TestHolder", ""); err != nil {
		t.Fatal(err)
	}
	_, err := p.acquire(leaseInit, "TestWaiter", "")
	if err == nil {
		t.Fatal("second lease from a one-database pool succeeded; an exhausted pool must fail, never create a database mid-run")
	}
	for _, want := range []string{"no free database for a bd init lease", "TestHolder", "doltPoolSpares"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("exhaustion error %q does not say %q", err, want)
		}
	}
	if len(p.spares) != 1 || len(resets.all()) != 0 {
		t.Errorf("exhaustion changed the pool: %d spares, resets %q", len(p.spares), resets.all())
	}
	// The SQL databases are a pool of their own.
	if _, err := p.acquire(leaseSQL, "TestSQL", ""); err != nil {
		t.Errorf("SQL lease while every bd init database is leased: %v", err)
	}
}

func TestDoltPoolLeaseWaitsForARelease(t *testing.T) {
	t.Parallel()
	p, _ := newFakeDoltPool(t, 1, 0)
	p.wait = time.Hour
	held, err := p.acquire(leaseInit, "TestHolder", "")
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan *doltPoolEntry, 1)
	go func() {
		e, err := p.acquire(leaseInit, "TestWaiter", "")
		if err != nil {
			t.Errorf("waiting lease: %v", err)
		}
		got <- e
	}()
	// The pool holds one database, so the waiter cannot have it until this
	// release.
	if err := p.release(held); err != nil {
		t.Fatal(err)
	}
	if e := <-got; e != held {
		t.Fatalf("waiter got %v, want the released database", e)
	}
}

func TestDoltPoolReclaimsABdInitLeaseOnceItsDirIsGone(t *testing.T) {
	t.Parallel()
	p, resets := newFakeDoltPool(t, 1, 0)
	owner := filepath.Join(t.TempDir(), "rig")
	if err := os.Mkdir(owner, 0o755); err != nil {
		t.Fatal(err)
	}
	e, err := p.acquire(leaseInit, "bd init in "+owner, owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.acquire(leaseInit, "other", ""); err == nil {
		t.Fatal("a bd init lease whose directory still exists was taken back")
	}
	if err := os.RemoveAll(owner); err != nil {
		t.Fatal(err)
	}
	again, err := p.acquire(leaseInit, "other", "")
	if err != nil {
		t.Fatalf("lease after the owner's directory went: %v", err)
	}
	if again != e {
		t.Fatalf("got %s, want the reclaimed %s", again.name, e.name)
	}
	if got, want := resets.all(), []string{e.name + "@init0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("resets = %q, want %q", got, want)
	}
}

func TestDoltPoolRefusesABdInitWithoutAnAbsoluteDir(t *testing.T) {
	t.Parallel()
	p, _ := newFakeDoltPool(t, 1, 0)
	for _, dir := range []string{"", "relative/rig"} {
		if name, err := p.initSource(p.port, dir); err == nil {
			t.Errorf("initSource(%q) = %s; want a refusal, since a lease that cannot see its directory never ends", dir, name)
		}
	}
	if p.inUse != 0 {
		t.Fatalf("a refused bd init leased %d databases", p.inUse)
	}
	if name, err := p.initSource(p.port, t.TempDir()); err != nil || name != p.spares[0].name {
		t.Errorf("initSource(abs) = %q, %v; want the pool's database", name, err)
	}
	if name, err := p.initSource(p.port+1, t.TempDir()); err != nil || name != "" {
		t.Errorf("initSource(other port) = %q, %v; want no answer", name, err)
	}
}

func TestDoltPoolKeepsABdInitLeaseWhoseDirNeverExisted(t *testing.T) {
	t.Parallel()
	p, _ := newFakeDoltPool(t, 1, 0)
	if _, err := p.acquire(leaseInit, "bd init in nowhere", filepath.Join(t.TempDir(), "never")); err != nil {
		t.Fatal(err)
	}
	_, err := p.acquire(leaseInit, "other", "")
	if err == nil || !strings.Contains(err.Error(), "never existed") {
		t.Fatalf("lease = %v, want an exhaustion error naming the lease that cannot end", err)
	}
}

func TestDoltPoolBdInitsTakeTemplateDatabasesFirst(t *testing.T) {
	t.Parallel()
	p, resets := newFakeDoltPool(t, 1, 0)
	p.addInits(1)
	tmpl := p.inits[0]
	tmpl.initCommit, tmpl.head = "tmpl0", "tmpl0"

	first, err := p.acquire(leaseInit, "init 1", "")
	if err != nil || first != tmpl {
		t.Fatalf("bd init lease = %v, %v; want the template database %s", first, err, tmpl.name)
	}
	second, err := p.acquire(leaseInit, "init 2", "")
	if err != nil || second != p.spares[0] {
		t.Fatalf("second bd init lease = %v, %v; want the spare %s behind the templates", second, err, p.spares[0].name)
	}
	// Every template database is leased and the spare too: the exhaustion
	// error counts both.
	_, err = p.acquire(leaseInit, "init 3", "")
	if err == nil || !strings.Contains(err.Error(), "all 2 are leased") {
		t.Errorf("third bd init lease = %v, want exhaustion over both kinds", err)
	}
	if err := p.release(first); err != nil {
		t.Fatal(err)
	}
	if got := resets.all(); len(got) != 1 || got[0] != tmpl.name+"@tmpl0" {
		t.Errorf("release of a template database reset to %q, want its template commit", got)
	}
}

// The test builds its own setting so a parallel test never writes the package
// value; the package value's setter is only driven along its refusal paths.
func TestDoltPoolInitsSetting(t *testing.T) {
	t.Parallel()
	s := doltPoolSetting{inits: doltPoolInits}
	p, err := s.layout(newDoltDBPool, 0, 3, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)
	if len(p.inits) != doltPoolInits || len(p.spares) != 3 || len(p.sql) != 2 {
		t.Errorf("the default pool laid out %d inits, %d spares and %d SQL databases; want %d, 3 and 2", len(p.inits), len(p.spares), len(p.sql), doltPoolInits)
	}
	if err := s.set(5); err != nil {
		t.Fatalf("set(5) = %v, want the setting at 5", err)
	}
	p5, err := s.layout(newDoltDBPool, 0, 3, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p5.close)
	if len(p5.inits) != 5 || len(p5.spares) != 3 || len(p5.sql) != 2 {
		t.Errorf("after set(5) the pool laid out %d inits, %d spares and %d SQL databases; want 5, 3 and 2", len(p5.inits), len(p5.spares), len(p5.sql))
	}
	noPool := errors.New("no pool")
	failPool := func(int, int, int) (*doltDBPool, error) { return nil, noPool }
	if _, err := s.layout(failPool, 0, 0, 0); !errors.Is(err, noPool) {
		t.Errorf("layout with a failing pool = %v, want %v", err, noPool)
	}
	for _, n := range []int{0, -1} {
		want := fmt.Sprintf("%d template", n)
		if err := s.set(n); err == nil || !strings.Contains(err.Error(), want) || s.inits != 5 {
			t.Errorf("set(%d) = %v with inits at %d, want an error naming %d and 5 left alone", n, err, s.inits, n)
		}
		if err := SetDoltPoolInits(n); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("SetDoltPoolInits(%d) = %v, want an error naming %d", n, err, n)
		}
	}
}

func TestDoltPoolNeverLendsADatabaseItCouldNotReset(t *testing.T) {
	t.Parallel()
	p, resets := newFakeDoltPool(t, 1, 0)
	e, err := p.acquire(leaseInit, "TestDirtier", "")
	if err != nil {
		t.Fatal(err)
	}
	resets.fail[e.name] = errors.New("reset left uncommitted changes")
	if err := p.release(e); err == nil || !strings.Contains(err.Error(), "TestDirtier") {
		t.Fatalf("release = %v, want the reset failure naming the lessee", err)
	}
	if _, err := p.acquire(leaseInit, "next", ""); err == nil || !strings.Contains(err.Error(), "unusable") {
		t.Fatalf("lease after a failed reset = %v, want exhaustion naming the unusable database", err)
	}
}

func TestCatalogViolations(t *testing.T) {
	t.Parallel()
	pool := map[string]bool{"testdb_a": true, "testdb_b": true}
	image := []string{"gt_test", "information_schema", "mysql"}
	with := func(extra ...string) []string { return append(append([]string{}, image...), extra...) }
	cases := []struct {
		name    string
		present []string
		dropped []string
		want    []string // fragments the error must carry; nil = no error
	}{
		{name: "clean", present: with("testdb_a", "testdb_b")},
		{name: "stray", present: with("testdb_a", "testdb_b", "beads"),
			want: []string{`database "beads" was created`}},
		{name: "pool database dropped", present: with("testdb_a"),
			want: []string{`database "testdb_b" was dropped`}},
		{name: "image database dropped", present: []string{"information_schema", "mysql", "testdb_a", "testdb_b"},
			want: []string{`database "gt_test" was dropped`}},
		{name: "created then dropped", present: with("testdb_a", "testdb_b"), dropped: []string{"hq"},
			want: []string{`database "hq" was dropped (Dolt still holds it for dolt_undrop)`}},
		{name: "dropped and recreated", present: with("testdb_a", "testdb_b"), dropped: []string{"testdb_a"},
			want: []string{`database "testdb_a" was dropped and created again`}},
		{name: "several", present: with("testdb_a", "x", "y"),
			want: []string{`"x" was created`, `"y" was created`, `"testdb_b" was dropped`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := catalogViolations(c.present, c.dropped, pool)
			if c.want == nil {
				if err != nil {
					t.Fatalf("catalogViolations = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, ErrDoltCatalogChanged) {
				t.Fatalf("catalogViolations = %v, want an error wrapping ErrDoltCatalogChanged", err)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not name %q", err, w)
				}
			}
		})
	}
}

// The refusals are dolt 2.0.7's own words, captured from DoltDockerImage;
// TestDoltCatalogGuardFiresOnRealServer checks them against the real server.
func TestParseUndropRefusal(t *testing.T) {
	t.Parallel()
	cases := []struct {
		msg     string
		want    []string
		wantErr bool
	}{
		{msg: "Error 1105 (HY000): no database name specified. there are no databases currently available to be undropped"},
		{msg: "Error 1105 (HY000): no database name specified. available databases that can be undropped: stray2",
			want: []string{"stray2"}},
		{msg: "Error 1105 (HY000): no database name specified. available databases that can be undropped: gt_x-y, stray2",
			want: []string{"gt_x-y", "stray2"}},
		{msg: "Error 1045: access denied", wantErr: true},
	}
	for _, c := range cases {
		got, err := parseUndropRefusal(c.msg)
		if (err != nil) != c.wantErr {
			t.Errorf("parseUndropRefusal(%q) err = %v, wantErr %v", c.msg, err, c.wantErr)
			continue
		}
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("parseUndropRefusal(%q) = %q, want %q", c.msg, got, c.want)
		}
	}
}

// resetOnce leases one database, releases it through a reset that takes d and
// returns resetErr, and returns the pool and its times.
func resetOnce(t *testing.T, d time.Duration, resetErr error) (*doltDBPool, doltPoolTimes) {
	t.Helper()
	p, _ := newFakeDoltPool(t, 4, 0)
	p.reset = func(*doltPoolEntry, string) error { time.Sleep(d); return resetErr } //testpolicy:allow no-sleep — fake time inside the synctest bubble
	e, err := p.acquire(leaseInit, "TestResetter", "")
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		if err := p.release(e); (err != nil) != (resetErr != nil) {
			t.Fatalf("release = %v, want failure %v", err, resetErr != nil)
		}
	})
	p.mu.Lock()
	defer p.mu.Unlock()
	return p, p.times
}

// TestDoltPoolTimesCountReset: a 2s reset adds 2s and one reset.
func TestDoltPoolTimesCountReset(t *testing.T) {
	t.Parallel()
	if _, got := resetOnce(t, 2*time.Second, nil); got.reset != 2*time.Second || got.resets != 1 {
		t.Errorf("times after a 2s reset = %v, want 2s and 1 reset", got)
	}
}

// TestDoltPoolTimesCountAFailedReset: a failed reset still took its time, so a
// failed 3s reset adds 3s and one reset.
func TestDoltPoolTimesCountAFailedReset(t *testing.T) {
	t.Parallel()
	_, got := resetOnce(t, 3*time.Second, errors.New("reset left uncommitted changes"))
	if got.reset != 3*time.Second || got.resets != 1 {
		t.Errorf("times after a failed 3s reset = %v, want 3s and 1 reset", got)
	}
}

// TestDoltPoolClosingLineCarriesTheTimes: the line releaseDoltPool prints ends
// with the times.
func TestDoltPoolClosingLineCarriesTheTimes(t *testing.T) {
	t.Parallel()
	p, _ := resetOnce(t, 2*time.Second, nil)
	p.mu.Lock()
	defer p.mu.Unlock()
	want := "testutil: Dolt test pool: 1 leases (0 of a returned database), at most 1 at once, of 0 bd init, 4 spare and 0 SQL databases; built 0s, leases waited 0s, 1 resets took 2s"
	if got := p.report(); got != want {
		t.Errorf("closing line = %q, want %q", got, want)
	}
}

// TestDoltPoolTimesCountBuild: a build that took 3s of fake time records 3s,
// and a failed build records nothing, since it is never published.
func TestDoltPoolTimesCountBuild(t *testing.T) {
	t.Parallel()
	noContainer := errors.New("no container")
	for _, tc := range []struct {
		name string
		err  error
		want time.Duration
	}{
		{"a successful build records its time", nil, 3 * time.Second},
		{"a failed build records nothing", noContainer, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p, _ := newFakeDoltPool(t, 1, 0)
				start := time.Now()
				time.Sleep(3 * time.Second) //testpolicy:allow no-sleep — fake time inside the synctest bubble
				p.setBuilt(start, tc.err)
				p.mu.Lock()
				defer p.mu.Unlock()
				if p.times.built != tc.want {
					t.Errorf("times after a build = built %v, want %v", p.times.built, tc.want)
				}
			})
		})
	}
}

// TestDoltPoolTimesCountALeaseWait: a lease that blocked 5s of fake time for a
// release adds 5s, and a lease that found a database at once adds nothing.
func TestDoltPoolTimesCountALeaseWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p, _ := newFakeDoltPool(t, 1, 0)
		p.wait = time.Hour
		held, err := p.acquire(leaseInit, "TestHolder", "")
		if err != nil {
			t.Fatal(err)
		}
		p.mu.Lock()
		uncontended := p.times.waited
		p.mu.Unlock()
		if uncontended != 0 {
			t.Errorf("an uncontended lease waited %v, want 0", uncontended)
		}
		leased := make(chan *doltPoolEntry, 1)
		go func() {
			e, err := p.acquire(leaseInit, "TestWaiter", "")
			if err != nil {
				t.Errorf("waiting lease: %v", err)
			}
			leased <- e
		}()
		time.Sleep(5 * time.Second) //testpolicy:allow no-sleep — fake time inside the synctest bubble
		// The waiter has now blocked 5s of fake time.
		synctest.Wait()
		if err := p.release(held); err != nil {
			t.Fatal(err)
		}
		synctest.Wait() // the waiter's lease returned
		select {
		case e := <-leased:
			if e != held {
				t.Fatalf("waiter got %v, want the released database", e)
			}
		default:
			t.Fatal("the waiter's lease did not return")
		}
		p.mu.Lock()
		waited := p.times.waited
		p.mu.Unlock()
		if waited != 5*time.Second {
			t.Errorf("times after a 5s wait = waited %v, want 5s", waited)
		}
	})
}

// TestDoltPoolTimesCountAnExhaustedWait: a lease that waited its whole 4s for a
// database that never came adds 4s before it fails.
func TestDoltPoolTimesCountAnExhaustedWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p, _ := newFakeDoltPool(t, 1, 0)
		p.wait = 4 * time.Second
		if _, err := p.acquire(leaseInit, "TestHolder", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := p.acquire(leaseInit, "TestWaiter", ""); err == nil || !strings.Contains(err.Error(), "no free database") {
			t.Fatalf("exhausted lease = %v, want the exhaustion error", err)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.times.waited != 4*time.Second {
			t.Errorf("times after an exhausted 4s wait = waited %v, want 4s", p.times.waited)
		}
	})
}
