package backend

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
	"github.com/steveyegge/gastown/internal/testutil"
	"github.com/steveyegge/gastown/tracker/client"
)

func TestMain(m *testing.M) { os.Exit(testutil.HermeticMain(m)) }

// town writes a route table and returns the town root.
func town(t *testing.T, routes ...beads.Route) string {
	t.Helper()
	root := t.TempDir()
	if err := beads.WriteRoutes(filepath.Join(root, ".beads"), routes); err != nil {
		t.Fatal(err)
	}
	return root
}

var good = Config{Tracker: client.Config{BaseURL: "http://127.0.0.1:7433", Token: "trk_x"}}

// Unit tier: a temp directory and constructors; no bd, no network.
func TestARigWithNoBackendOrNoRouteIsOnDolt(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "gt-", Path: "gastown/mayor/rig"}, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: "dolt"})
	for name, dir := range map[string]string{
		"a route with no backend":   filepath.Join(root, "gastown/mayor/rig/.beads"),
		"a route naming dolt":       filepath.Join(root, "agentlab/mayor/rig/.beads"),
		"a directory with no route": filepath.Join(root, "elsewhere/.beads"),
	} {
		st, err := Open(root, dir, good)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, ok := st.(*beads.Beads); !ok {
			t.Errorf("%s: opened %T, want *beads.Beads", name, st)
		}
	}
}

func TestARigOnTheTrackerOpensTheTrackerClientForItsPrefix(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker}, beads.Route{Prefix: "hq-", Path: ".", Backend: beads.BackendTracker})
	for name, dir := range map[string]string{"a rig": filepath.Join(root, "agentlab/mayor/rig/.beads"), "the town beads (path .)": filepath.Join(root, ".beads")} {
		st, err := Open(root, dir, good)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		tc, ok := st.(*trackerclient.Client)
		if !ok {
			t.Errorf("%s: opened %T, want *trackerclient.Client", name, st)
			continue
		}
		if v, err := tc.ConfigGet("issue_prefix"); err != nil || (name == "a rig" && v != "al") || (name != "a rig" && v != "hq") {
			t.Errorf("%s: issue_prefix = %q, %v; want the route's prefix without its dash", name, v, err)
		}
	}
}

func TestATrackerRigNeverFallsBackToDoltWhenTheTrackerIsNotConfigured(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker})
	dir := filepath.Join(root, "agentlab/mayor/rig/.beads")
	for name, tc := range map[string]struct {
		cfg  Config
		want string
	}{
		"no url":                   {Config{Tracker: client.Config{Token: "trk_x"}}, "TRACKER_URL"},
		"no token":                 {Config{Tracker: client.Config{BaseURL: "http://127.0.0.1:7433"}}, "TRACKER_TOKEN"},
		"a url the client refuses": {Config{Tracker: client.Config{BaseURL: "http://example.com", Token: "trk_secret"}}, "al-"},
	} {
		st, err := Open(root, dir, tc.cfg)
		if err == nil || st != nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Open = %v, %v; want an error mentioning %q and no store", name, st, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "trk_secret") {
			t.Errorf("%s: the error leaks the token: %v", name, err)
		}
	}
}

func TestAnUnknownBackendIsAnErrorNotADefault(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: "postgres"})
	st, err := Open(root, filepath.Join(root, "agentlab/mayor/rig/.beads"), good)
	if err == nil || st != nil || !strings.Contains(err.Error(), `"postgres"`) {
		t.Errorf("Open = %v, %v; want an error naming the backend", st, err)
	}
}

func TestTheBackendSurvivesAWriteOfTheRouteTable(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker})
	if err := beads.AppendRoute(root, beads.Route{Prefix: "zz-", Path: "zz/mayor/rig"}); err != nil {
		t.Fatal(err)
	}
	routes, err := beads.LoadRoutes(filepath.Join(root, ".beads"))
	if err != nil || len(routes) != 2 || routes[0].BackendName() != beads.BackendTracker || routes[1].BackendName() != beads.BackendDolt {
		t.Errorf("routes after an append = %+v, %v; want the backend kept for al- and defaulted for zz-", routes, err)
	}
}

// A tracker rig named through a symlinked town root, a symlinked beads
// directory, or both opens the tracker, as its plain path does.
func TestARigNamedThroughASymlinkOpensItsTrackerRoute(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker})
	rigBeads := filepath.Join(root, "agentlab/mayor/rig/.beads")
	if err := os.MkdirAll(rigBeads, 0o755); err != nil {
		t.Fatal(err)
	}
	links := t.TempDir()
	townLink, beadsLink := filepath.Join(links, "town"), filepath.Join(links, "rig-beads")
	if err := os.Symlink(root, townLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rigBeads, beadsLink); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ townRoot, beadsDir string }{
		"a plain path":                              {root, rigBeads},
		"a symlinked town root":                     {townLink, rigBeads},
		"a symlinked beads directory":               {root, beadsLink},
		"a symlinked town root and beads directory": {townLink, beadsLink},
	} {
		if st, err := Open(c.townRoot, c.beadsDir, good); err != nil {
			t.Errorf("%s: %v", name, err)
		} else if _, ok := st.(*trackerclient.Client); !ok {
			t.Errorf("%s: opened %T, want *trackerclient.Client", name, st)
		}
	}
}

// A route whose beads directory does not exist yet still matches through a
// symlinked town root: the missing suffix is compared as written.
func TestARigWhoseBeadsDirectoryIsNotYetCreatedMatchesThroughASymlinkedTown(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "nw-", Path: "newrig/mayor/rig", Backend: beads.BackendTracker})
	townLink := filepath.Join(t.TempDir(), "town")
	if err := os.Symlink(root, townLink); err != nil {
		t.Fatal(err)
	}
	if st, err := Open(townLink, filepath.Join(root, "newrig/mayor/rig/.beads"), good); err != nil {
		t.Errorf("Open: %v", err)
	} else if _, ok := st.(*trackerclient.Client); !ok {
		t.Errorf("opened %T, want *trackerclient.Client", st)
	}
}

// A symlink loop in a route path is a resolution error, not a route that does
// not match: a directory no other route names is refused rather than answered
// as Dolt. The error names the route's .beads path.
func TestASymlinkLoopInARoutePathIsAnErrorNotNoRoute(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "lp-", Path: "loopy/mayor/rig", Backend: beads.BackendTracker})
	if err := os.Symlink(filepath.Join(root, "loopy"), filepath.Join(root, "loopy")); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(root, "elsewhere/.beads")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := Open(root, elsewhere, good)
	routeDir := filepath.Join(root, "loopy/mayor/rig/.beads")
	if err == nil || st != nil || !strings.Contains(err.Error(), routeDir) {
		t.Errorf("Open = %v, %v; want an error naming %s and no store", st, err, routeDir)
	}
}

// A beads directory that runs through a regular file is not a missing path:
// Open returns the error rather than matching it to no route.
func TestABeadsDirectoryThroughAFileIsAnErrorNotNoRoute(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker})
	file := filepath.Join(root, "afile")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := Open(root, filepath.Join(file, ".beads"), good)
	if !errors.Is(err, syscall.ENOTDIR) || st != nil {
		t.Errorf("Open = %v, %v; want a not-a-directory error and no store", st, err)
	}
}

// selfLoop makes root/rel a symlink to itself, so resolving it is a loop error.
func selfLoop(t *testing.T, root, rel string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.Symlink(p, p); err != nil {
		t.Fatal(err)
	}
}

// A looping route listed before the match does not stop that match opening.
func TestABrokenUnrelatedRouteDoesNotStopAMatchingRigFromOpening(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "lp-", Path: "loopy/mayor/rig", Backend: beads.BackendTracker}, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker})
	selfLoop(t, root, "loopy")
	st, err := Open(root, filepath.Join(root, "agentlab/mayor/rig/.beads"), good)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, ok := st.(*trackerclient.Client); !ok {
		t.Errorf("opened %T, want *trackerclient.Client", st)
	}
}

// With no match, a route that does not resolve fails the open and is named.
func TestWithNoMatchABrokenRouteFailsTheOpenAndIsNamed(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "lp-", Path: "loopy/mayor/rig", Backend: beads.BackendTracker})
	selfLoop(t, root, "loopy")
	st, err := Open(root, filepath.Join(root, "elsewhere/.beads"), good)
	if err == nil || st != nil || !strings.Contains(err.Error(), "lp- (loopy/mayor/rig)") {
		t.Errorf("Open = %v, %v; want an error naming lp- (loopy/mayor/rig) and no store", st, err)
	}
}

// With no match, every route that does not resolve is named.
func TestWithNoMatchEveryBrokenRouteIsNamed(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "lp-", Path: "loopy/mayor/rig", Backend: beads.BackendTracker}, beads.Route{Prefix: "l2-", Path: "loopy2/mayor/rig", Backend: beads.BackendTracker})
	selfLoop(t, root, "loopy")
	selfLoop(t, root, "loopy2")
	st, err := Open(root, filepath.Join(root, "elsewhere/.beads"), good)
	if err == nil || st != nil || !strings.Contains(err.Error(), "lp- (loopy/mayor/rig)") || !strings.Contains(err.Error(), "l2- (loopy2/mayor/rig)") {
		t.Errorf("Open = %v, %v; want an error naming lp- and l2- and no store", st, err)
	}
}

func TestATargetPathThatLoopsIsAnErrorFromOpen(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker})
	selfLoop(t, root, "target")
	dir := filepath.Join(root, "target/.beads")
	st, err := Open(root, dir, good)
	if err == nil || st != nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("Open = %v, %v; want an error naming %s and no store", st, err, dir)
	}
}

// An unreadable route table is an error from Open and from BrokenRoutes. A
// directory named routes.jsonl fails to read for any user, unlike a chmod.
func TestAnUnreadableRouteTableIsAnError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".beads", beads.RoutesFileName), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := Open(root, filepath.Join(root, "agentlab/mayor/rig/.beads"), good)
	if err == nil || st != nil || !strings.Contains(err.Error(), beads.RoutesFileName) {
		t.Errorf("Open = %v, %v; want an error naming %s and no store", st, err, beads.RoutesFileName)
	}
	if broken, err := BrokenRoutes(root); err == nil || broken != nil || !strings.Contains(err.Error(), beads.RoutesFileName) {
		t.Errorf("BrokenRoutes = %v, %v; want the route table's read error", broken, err)
	}
}

func TestBrokenRoutesReturnsTheRouteThatDoesNotResolve(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "lp-", Path: "loopy/mayor/rig", Backend: beads.BackendTracker}, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker})
	selfLoop(t, root, "loopy")
	broken, err := BrokenRoutes(root)
	if err != nil || len(broken) != 1 {
		t.Fatalf("BrokenRoutes = %+v, %v; want one broken route", broken, err)
	}
	if broken[0].Prefix != "lp-" || broken[0].Path != "loopy/mayor/rig" || broken[0].Err == nil {
		t.Errorf("BrokenRoutes[0] = %+v; want lp- at loopy/mayor/rig with its error", broken[0])
	}
}

func TestBrokenRoutesIsEmptyForACleanTable(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker})
	if broken, err := BrokenRoutes(root); err != nil || len(broken) != 0 {
		t.Errorf("BrokenRoutes = %+v, %v; want none", broken, err)
	}
}

func TestFromEnvReadsTheTrackerSettings(t *testing.T) {
	t.Parallel()
	cfg := FromEnv(func(k string) string {
		return map[string]string{"TRACKER_URL": "http://127.0.0.1:7433", "TRACKER_TOKEN": "trk_x"}[k]
	})
	if cfg.Tracker.BaseURL != "http://127.0.0.1:7433" || cfg.Tracker.Token != "trk_x" {
		t.Errorf("FromEnv = %+v", cfg)
	}
}

// TestARigWhoseStoreIsItsRootOpensItsRoute opens a rig whose store is its rig root.
func TestARigWhoseStoreIsItsRootOpensItsRoute(t *testing.T) {
	t.Parallel()
	root := town(t, beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker}, beads.Route{Prefix: "dl-", Path: "doltlab/mayor/rig", Backend: beads.BackendDolt})
	rigBeads := filepath.Join(root, "agentlab/.beads")
	doltBeads := filepath.Join(root, "doltlab/.beads")
	otherBeads := filepath.Join(root, "otherrig/.beads")
	routeBeads := filepath.Join(root, "agentlab/mayor/rig/.beads")
	for _, d := range []string{rigBeads, doltBeads, otherBeads, routeBeads} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		dir, prefix string
	}{
		"(a) the rig root store of a tracker rig": {rigBeads, "al"},
		"(b) the rig root store of a dolt rig":    {doltBeads, ""},
		"(c) another rig's directory":             {otherBeads, ""},
		"(d) the route's own beads directory":     {routeBeads, "al"},
		"the town's own beads directory":          {filepath.Join(root, ".beads"), ""},
		"a store outside the town":                {filepath.Join(t.TempDir(), "agentlab/.beads"), ""},
	} {
		st, err := Open(root, tc.dir, good)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if tc.prefix == "" {
			if _, ok := st.(*beads.Beads); !ok {
				t.Errorf("%s: opened %T, want *beads.Beads", name, st)
			}
			continue
		}
		tcl, ok := st.(*trackerclient.Client)
		if !ok {
			t.Errorf("%s: opened %T, want *trackerclient.Client", name, st)
			continue
		}
		if v, err := tcl.ConfigGet("issue_prefix"); err != nil || v != tc.prefix {
			t.Errorf("%s: issue_prefix = %q, %v; want %q", name, v, err, tc.prefix)
		}
	}
	looped := t.TempDir()
	selfLoop(t, looped, "town")
	loopRoot := filepath.Join(looped, "town")
	if st, err := Open(loopRoot, filepath.Join(loopRoot, "elsewhere/.beads"), good); err == nil || st != nil || !strings.Contains(err.Error(), "resolving") || !strings.Contains(err.Error(), loopRoot) {
		t.Errorf("a looping town root: Open = %v, %v; want a resolving error naming %s", st, err, loopRoot)
	}
}
