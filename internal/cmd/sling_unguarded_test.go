package cmd

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// unrevisioned is a store whose reads give no revision, as the tracker's do.
type unrevisioned struct{ slingStore }

func (s unrevisioned) Show(id string) (*beads.Issue, error) {
	issue, err := s.slingStore.Show(id)
	if issue != nil {
		issue.Revision = nil
	}
	return issue, err
}

// TestUnguardedWritesReportAnUnrevisionedRead: a description write whose read
// gave no revision is reported on its bead and still lands; one whose read gave
// a revision is not reported (gt-85xqli).
func TestUnguardedWritesReportAnUnrevisionedRead(t *testing.T) {
	t.Parallel()
	writes := []struct {
		name  string
		write func(stores slingStores, townRoot string) error
	}{
		{"the field store", func(s slingStores, townRoot string) error {
			return storeFieldsInBeadFromTownRoot(s, townRoot, "gt-unguarded", beadFieldUpdates{AttachedFormula: "mol-dog-reaper"})
		}},
		{"the hook", func(s slingStores, townRoot string) error {
			return s.hookWithRetryOn(func(time.Duration) {}, nil, "gt-unguarded", "gastown/polecats/rust", townRoot, &beadFieldUpdates{AttachedFormula: "mol-dog-reaper"})
		}},
	}
	for _, w := range writes {
		for _, revisioned := range []bool{true, false} {
			db := beadsfake.New()
			db.Seed(beads.Issue{ID: "gt-unguarded", Status: "open"})
			var store slingStore = slingFake{db}
			if !revisioned {
				store = unrevisioned{slingFake{db}}
			}
			var got []string
			stores := slingStores{
				pinned:    func(string) slingStore { return store },
				routed:    func(string) slingStore { return store },
				unguarded: func(id string) { got = append(got, id) },
			}
			if err := w.write(stores, t.TempDir()); err != nil {
				t.Fatalf("%s, revisioned=%v: %v", w.name, revisioned, err)
			}
			if issue := mustShowBead(t, db, "gt-unguarded"); !strings.Contains(issue.Description, "mol-dog-reaper") {
				t.Fatalf("%s, revisioned=%v: the write did not land; description %q", w.name, revisioned, issue.Description)
			}
			want := ""
			if !revisioned {
				want = "gt-unguarded"
			}
			if reported := strings.Join(got, ","); reported != want {
				t.Fatalf("%s, revisioned=%v: unguarded beads = %q, want %q", w.name, revisioned, reported, want)
			}
		}
	}
}

// TestUnguardedPrinterPrintsFirstCallOnce: a hand sling's printer writes the
// notice once, naming the first unguarded bead and its rig (gt-7rm0z7).
func TestUnguardedPrinterPrintsFirstCallOnce(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	rigs := map[string]string{"gt-first": "alpha", "gt-second": "beta"}
	stores := withUnguardedPrinter(slingStores{}, &out, func(beadID string) string { return rigs[beadID] })
	stores.noteUnguarded("gt-first")
	stores.noteUnguarded("gt-second")
	want := "unguarded description write: rig alpha bead gt-first: the store gives no revision\n"
	if got := out.String(); got != want {
		t.Fatalf("printed %q, want %q", got, want)
	}
}

// TestUnguardedPrinterKeepsExistingReporter: a store set that already has an
// unguarded func keeps it and prints nothing to the terminal (gt-7rm0z7).
func TestUnguardedPrinterKeepsExistingReporter(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	var got []string
	existing := slingStores{unguarded: func(beadID string) { got = append(got, beadID) }}
	stores := withUnguardedPrinter(existing, &out, func(string) string { return "alpha" })
	stores.noteUnguarded("gt-first")
	if len(got) != 1 || got[0] != "gt-first" {
		t.Fatalf("existing reporter got %v, want [gt-first]", got)
	}
	if out.Len() != 0 {
		t.Fatalf("printed %q to w, want nothing", out.String())
	}
}

// TestUnguardedSlingNoticeNamesTheFirstBead: a sling whose trace holds unguarded
// writes adds one notice naming its rig and the first bead; a sling with none
// adds no notice (gt-85xqli).
//
//testpolicy:allow parallel — installs the process-wide design/notes cache specSlingEnvWith stores
func TestUnguardedSlingNoticeNamesTheFirstBead(t *testing.T) {
	for _, recorded := range [][]string{{"gt-first", "gt-second"}, nil} {
		t.Cleanup(func() { specDetailCache.Store(nil) })
		traces := &specSlingTraces{}
		makeSling := func(_ specCandidate, _ string, _ specdispatch.SeatChoice, trace *session.SandboxTrace, _ *specStaleSeats) (string, error) {
			for _, id := range recorded {
				trace.Unguarded(id)
			}
			return "fake-polecat", nil
		}
		env := specSlingEnvWith(t.TempDir(), "", traces, io.Discard, makeSling)
		if _, err := env.Sling(specCandidate{Spec: specdispatch.Spec{ID: "gt-unguarded"}, Rig: "gastown"}, "", specdispatch.SeatChoice{Agent: "fake-agent"}); err != nil {
			t.Fatalf("Sling: %v", err)
		}
		want := ""
		if recorded != nil {
			want = "unguarded description write: rig gastown bead gt-first: the store gives no revision"
		}
		if got := strings.Join(traces.notices(), "\n"); got != want {
			t.Fatalf("notices = %q, want %q", got, want)
		}
	}
}
