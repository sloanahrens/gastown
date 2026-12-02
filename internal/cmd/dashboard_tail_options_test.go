package cmd

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/landings"
)

// dashboardTestRigs stands in for the town's rig registry, so the landings
// source is built for one rig without a registry file in the test town.
func dashboardTestRigs(string) ([]string, error) { return []string{"gastown"}, nil }

// TestDashboardHubTailOptions is this bead's acceptance box: the options
// newDashboardHub builds for its feed are the ones its call site selects.
// Restoring allTailKinds() at that call drops the gateway kind and fails here.
// The gateway reader comes through the seam because the production one is read
// from the environment, and the gateway kind is the one kind allTailKinds()
// does not offer; the three sources themselves are covered by
// TestDashboardTailOptionsFeedMergesTheThreeSourcesByTime.
func TestDashboardHubTailOptions(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	gateway := &fakeGatewayReader{}
	var got tailOptions
	_, closeSources, err := newDashboardHub(town, tailNow, tailTestLoc, "", nil, 0, 1, "", io.Discard,
		dashboardHubSeam{gateway: gateway, observe: func(o tailOptions) { got = o }})
	if err != nil {
		t.Fatalf("building the hub: %v", err)
	}
	defer closeSources()
	want := map[string]bool{
		tailKindLandings: true,
		tailKindDaemon:   true,
		tailKindWatch:    true,
		tailKindGateway:  true,
	}
	if !reflect.DeepEqual(got.kinds, want) {
		t.Fatalf("the hub's feed kinds = %v, want %v", got.kinds, want)
	}
	if got.gateway != gateway {
		t.Errorf("the hub's feed reads the gateway through %v, want the reader the hub holds", got.gateway)
	}
	if got.townRoot != town {
		t.Errorf("the hub's feed town root = %q, want %q", got.townRoot, town)
	}
}

// TestDashboardTailOptionsReadsNoEventsJournal: the hub's feed asks for the
// landings, daemon and watch sources only.
func TestDashboardTailOptionsReadsNoEventsJournal(t *testing.T) {
	t.Parallel()
	opts := dashboardTailOptions(t.TempDir(), tailNow, tailTestLoc, dashboardTestRigs, nil, nil, nil)
	want := map[string]bool{tailKindLandings: true, tailKindDaemon: true, tailKindWatch: true}
	if !reflect.DeepEqual(opts.kinds, want) {
		t.Fatalf("kinds = %v, want %v", opts.kinds, want)
	}
}

// TestDashboardTailOptionsFeedMergesTheThreeSourcesByTime: over a landings
// file, a daemon log and the watch feed, the hub's feed shows the lines of all
// three, merged by time. The landings source is first in the source order, so
// a feed that did not sort would show its line first. The watch line is
// written to the attention feed the dashboard follows (gt-d9djvn).
func TestDashboardTailOptionsFeedMergesTheThreeSourcesByTime(t *testing.T) {
	t.Parallel()
	town := t.TempDir()

	landingsPath, err := landings.Path(town, "gastown")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(landingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	appendFile(t, landingsPath, `{"bead":"gt-abc","rig":"gastown","landed_at":"2026-09-30T13:55:00Z"}`+"\n")

	daemonDir := filepath.Join(town, "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// 08:01 in the CDT zone is 13:01 UTC.
	appendFile(t, filepath.Join(daemonDir, "daemon.log"), "2026/09/30 08:01:00 hm witness started\n")

	if err := os.MkdirAll(attention.Dir(town), 0o700); err != nil {
		t.Fatal(err)
	}
	appendFile(t, attention.EventsPath(town),
		`{"ts":"2026-09-30T13:50:00Z","class":"bd-slow","severity":"low","text":"bd took 4s"}`+"\n")

	sources, preface, err := dashboardTailSources(dashboardTailOptions(town, at("2026-09-30T13:00:00Z"), tailTestLoc, dashboardTestRigs, nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(preface) != 0 {
		t.Fatalf("preface = %q, want none", texts(preface))
	}
	got := texts(mergeTail(pollTailSources(sources)...))
	want := []string{
		"town daemon hm witness started",
		"watch watch bd-slow: bd took 4s",
		"gastown landings landed gt-abc - -> - commit=- patch=- gate=- om=-/0.00 route=-",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("feed:\n%q\nwant\n%q", got, want)
	}
}

// TestDashboardTailSourcesLeaveOutWatchAlerts is this bead's two rows: the
// dashboard's list follows the daemon's attention feed alone, and gt tail's
// list still holds the monitors' stale alerts file (gt-d9djvn).
func TestDashboardTailSourcesLeaveOutWatchAlerts(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	alerts := filepath.Join(town, ".runtime", "watch", "alerts.jsonl")
	events := attention.EventsPath(town)
	dash, _, err := dashboardTailSources(dashboardTailOptions(town, tailNow, tailTestLoc, dashboardTestRigs, nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	tail, _, err := buildTailSources(tailOptions{townRoot: town, kinds: allTailKinds(), cutoff: tailNow, loc: tailTestLoc, now: func() time.Time { return tailNow }, rigNames: dashboardTestRigs})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := dashboardTailSources(tailOptions{townRoot: town, rig: "nope", kinds: allTailKinds(), rigNames: dashboardTestRigs}); err == nil {
		t.Fatal("dashboardTailSources returned no error for an unknown rig")
	}
	tests := []struct {
		name    string
		sources []tailSource
		want    []string
	}{
		{"dashboard", dash, []string{events}},
		{"gt tail", tail, []string{alerts, events}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, s := range tt.sources {
				if w, ok := s.(*tailWatchSource); ok {
					for _, f := range w.files {
						got = append(got, f.path)
					}
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("watch files = %q, want %q", got, tt.want)
			}
		})
	}
}
