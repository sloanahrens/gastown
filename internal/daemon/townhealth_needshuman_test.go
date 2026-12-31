package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// needsHumanTown is healthTown with eight landing rigs and a bead set that has
// one bead under two of the labels, a deferred bead (not actionable), and one
// bead per label of its own.
func needsHumanTown(t *testing.T, now time.Time) (*Daemon, *labelBeads, []string) {
	t.Helper()
	d, bd := healthTown(t, now)
	rigs := map[string]any{}
	var names []string
	for i := 0; i < 8; i++ {
		name := fmt.Sprintf("rig%d", i)
		rigs[name] = map[string]any{}
		names = append(names, name)
	}
	writeJSONFile(t, d.config.TownRoot+"/mayor/rigs.json", map[string]any{"version": 1, "rigs": rigs})
	d.invalidateKnownRigsCache()
	at := func(h int) string { return now.Add(-time.Duration(h) * time.Hour).Format(time.RFC3339) }
	bd.issuesByLabel = map[string][]*beads.Issue{
		land.LabelNeedsOverseer: {
			{ID: "o1", Status: "open", CreatedAt: at(5)},
			{ID: "both", Status: "open", CreatedAt: at(9)},
		},
		land.LabelNeedsOperator: {
			{ID: "both", Status: "open", CreatedAt: at(9)},
			{ID: "p1", Status: "open", CreatedAt: at(3)},
			{ID: "parked", Status: "deferred", CreatedAt: at(40)},
		},
		land.LabelNeedsHuman: {
			{ID: "h1", Status: "open", CreatedAt: at(12)},
		},
	}
	return d, bd, names
}

func waitByLabel(t *testing.T, got []townhealth.PersonWait, label string) townhealth.PersonWait {
	t.Helper()
	for _, w := range got {
		if w.Label == label {
			return w
		}
	}
	t.Fatalf("%s: no wait for %s in %+v", t.Name(), label, got)
	return townhealth.PersonWait{}
}

// personHoldTown is a one-rig town with one open bead created four hours before now under label.
func personHoldTown(t *testing.T, now time.Time, label, bead string) (*Daemon, *labelBeads) {
	t.Helper()
	d, bd := healthTown(t, now)
	bd.issuesByLabel = map[string][]*beads.Issue{
		label: {{ID: bead, Status: "open", CreatedAt: now.Add(-4 * time.Hour).Format(time.RFC3339)}},
	}
	return d, bd
}

// newPersonHoldDaemon is a second daemon process over the same town with fresh heartbeat state.
func newPersonHoldDaemon(d *Daemon) *Daemon {
	return &Daemon{config: d.config, logger: d.logger, clock: d.clock,
		openWorkBeads: d.openWorkBeads, patrolConfig: d.patrolConfig, townHealthSources: d.townHealthSources}
}

func writePersonHoldText(t *testing.T, townRoot, text string) {
	t.Helper()
	path := personHoldsPath(townRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readPersonHoldsFile(t *testing.T, townRoot string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(personHoldsPath(townRoot))
	if err != nil {
		t.Fatalf("reading person-holds file: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("parsing person-holds file: %v", err)
	}
	return got
}

// NeedsHuman reads each landing rig's three labels with one bd list, not one
// per label, and counts what the three-call version counted: a bead under two
// labels once (under the first in the order), a deferred bead not at all.
func TestNeedsHumanReadsOnceForEachRig(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	d, bd, rigs := needsHumanTown(t, now)
	// Holds age from when the daemon first saw them, recorded in
	// person-holds.json: write the times the fixture's beads were created at.
	at := func(h int) string { return now.Add(-time.Duration(h) * time.Hour).Format(time.RFC3339) }
	holds := map[string]string{}
	for _, rig := range rigs {
		holds["needs-overseer/"+rig+"/o1"] = at(5)
		holds["needs-overseer/"+rig+"/both"] = at(9)
		holds["needs-operator/"+rig+"/p1"] = at(3)
		holds["needs-human/"+rig+"/h1"] = at(12)
	}
	writeJSONFile(t, personHoldsPath(d.config.TownRoot), holds)

	got, err := (&healthSources{d: d}).NeedsHuman(context.Background())
	if err != nil {
		t.Fatalf("%s: NeedsHuman: %v", t.Name(), err)
	}

	if len(bd.reads) != len(rigs) {
		t.Fatalf("%s: %d List calls, want %d (one per landing rig; it made %d)", t.Name(), len(bd.reads), len(rigs), 3*len(rigs))
	}
	for _, r := range bd.reads {
		if len(r.opts.LabelsAny) != 3 || r.opts.Label != "" {
			t.Errorf("%s: read %+v, want the three labels in LabelsAny and no Label", t.Name(), r.opts)
		}
	}
	// Per rig: overseer {o1, both}, operator {p1} (both already counted, parked
	// is deferred), human {h1}; eight rigs.
	o := waitByLabel(t, got, townhealth.FieldNeedsOverseer)
	p := waitByLabel(t, got, townhealth.FieldNeedsOperator)
	h := waitByLabel(t, got, townhealth.FieldNeedsHuman)
	if o.Count != 16 || p.Count != 8 || h.Count != 8 {
		t.Errorf("%s: counts overseer %d operator %d human %d, want 16, 8, 8", t.Name(), o.Count, p.Count, h.Count)
	}
	if want := now.Add(-9 * time.Hour); !o.Oldest.Equal(want) {
		t.Errorf("%s: overseer oldest %v, want %v", t.Name(), o.Oldest, want)
	}
	if want := now.Add(-3 * time.Hour); !p.Oldest.Equal(want) {
		t.Errorf("%s: operator oldest %v, want %v (the bead also under overseer counts there, the deferred one nowhere)", t.Name(), p.Oldest, want)
	}
	if want := now.Add(-12 * time.Hour); !h.Oldest.Equal(want) {
		t.Errorf("%s: human oldest %v, want %v", t.Name(), h.Oldest, want)
	}
}

// A person hold ages from the tick the daemon first saw it held; a bad file fails toward zero Oldest.
func TestPersonHoldAgesFromFirstSeen(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	check := func(t *testing.T, d *Daemon, at time.Time) townhealth.PersonWait {
		t.Helper()
		got, err := (&healthSources{d: d, now: at}).NeedsHuman(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return waitByLabel(t, got, townhealth.FieldNeedsOverseer)
	}
	noHolds := func(bd *labelBeads) { bd.issuesByLabel = map[string][]*beads.Issue{} }
	addHold := func(bd *labelBeads) {
		bd.issuesByLabel[land.LabelNeedsOverseer] = []*beads.Issue{{ID: "gt-a", Status: "open", CreatedAt: now.Add(-4 * time.Hour).Format(time.RFC3339)}}
	}
	failWrite := func(string, any) error { return errors.New("write failed") }
	const key = "needs-overseer/gastown/gt-a"

	t.Run("first seen now keeps across sources, drops on clear and survives a failed read", func(t *testing.T) {
		t.Parallel()
		d, bd := personHoldTown(t, now, land.LabelNeedsOverseer, "gt-a")
		if w := check(t, d, now); !w.Oldest.Equal(now) {
			t.Fatalf("oldest = %v, want first seen %v, not created %v", w.Oldest, now, now.Add(-4*time.Hour))
		}
		if w := check(t, d, now.Add(2*time.Hour)); !w.Oldest.Equal(now) {
			t.Errorf("after a new healthSources oldest = %v, want %v", w.Oldest, now)
		}
		bd.issuesByLabel = map[string][]*beads.Issue{}
		check(t, d, now.Add(3*time.Hour))
		if got := readPersonHoldsFile(t, d.config.TownRoot); len(got) != 0 {
			t.Errorf("file after the hold cleared = %v, want no entries", got)
		}
		bd.issuesByLabel[land.LabelNeedsOverseer] = []*beads.Issue{{ID: "gt-b", Status: "open"}}
		check(t, d, now.Add(4*time.Hour))
		before, err := os.ReadFile(personHoldsPath(d.config.TownRoot))
		if err != nil {
			t.Fatal(err)
		}
		bd.failFor = land.LabelNeedsOverseer
		if _, err := (&healthSources{d: d, now: now.Add(5 * time.Hour)}).NeedsHuman(context.Background()); err == nil {
			t.Fatal("NeedsHuman succeeded with a failed rig read")
		}
		after, err := os.ReadFile(personHoldsPath(d.config.TownRoot))
		if err != nil {
			t.Fatal(err)
		}
		if string(before) != string(after) {
			t.Errorf("a failed rig read changed the file:\nbefore %s\nafter %s", before, after)
		}
	})

	for _, tc := range []struct {
		name, body, logged string
		write              func(string, any) error
	}{
		{"a file that does not parse", "{not json", "invalid character", nil},
		{"a file that is not a JSON object", "null", "not a JSON object", nil},
		{"a bad file whose write also fails", "null", "not a JSON object; write failed", failWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := personHoldTown(t, now, land.LabelNeedsOverseer, "gt-a")
			writePersonHoldText(t, d.config.TownRoot, tc.body)
			d.writePersonHolds = tc.write
			var logs bytes.Buffer
			d.logger = log.New(&logs, "", 0)
			for i, at := range []time.Time{now, now.Add(time.Minute)} {
				if w := check(t, d, at); !w.Oldest.IsZero() {
					t.Errorf("tick %d: oldest = %v, want zero for a bad file", i, w.Oldest)
				}
			}
			if got := logs.String(); strings.Count(got, "\n") != 2 || !strings.Contains(got, tc.logged) {
				t.Errorf("log = %q, want one line a tick holding %q", got, tc.logged)
			}
			if n := strings.Count(logs.String(), "person-holds.json"); n != 2 {
				t.Errorf("logged the file %d times, want one line per tick naming it; log: %q", n, logs.String())
			}
			if got := readPersonHoldsFile(t, d.config.TownRoot); got["needs-overseer/gastown/gt-a"] != "" {
				t.Errorf("file = %v, want the unknown hold recorded as \"\"", got)
			}
		})
	}

	t.Run("a failed write reads unknown until a write succeeds, which records the first tick's time", func(t *testing.T) {
		t.Parallel()
		d, bd := personHoldTown(t, now, land.LabelNeedsOverseer, "gt-a")
		noHolds(bd)
		check(t, d, now)
		addHold(bd)
		first := now.Add(time.Minute)
		d.writePersonHolds = failWrite
		var logs bytes.Buffer
		d.logger = log.New(&logs, "", 0)
		for i, at := range []time.Time{first, first.Add(time.Minute)} {
			logs.Reset()
			if w := check(t, d, at); !w.Oldest.IsZero() {
				t.Errorf("tick %d: oldest = %v, want zero while the write fails", i, w.Oldest)
			}
			if got := logs.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "person-holds.json: write: write failed") {
				t.Errorf("tick %d: log = %q, want one line naming the file and the write error", i, got)
			}
		}
		d.writePersonHolds = nil
		if w := check(t, d, first.Add(2*time.Minute)); !w.Oldest.Equal(first) {
			t.Errorf("oldest = %v, want the first tick's time %v", w.Oldest, first)
		}
		if got := readPersonHoldsFile(t, d.config.TownRoot); got[key] != first.Format(time.RFC3339) {
			t.Errorf("file = %v, want the kept time %s", got, first.Format(time.RFC3339))
		}
	})

	t.Run("a failed write then a new Daemon reads unknown", func(t *testing.T) {
		t.Parallel()
		d, bd := personHoldTown(t, now, land.LabelNeedsOverseer, "gt-a")
		noHolds(bd)
		check(t, d, now)
		addHold(bd)
		d.writePersonHolds = failWrite
		if w := check(t, d, now.Add(time.Minute)); !w.Oldest.IsZero() {
			t.Fatalf("oldest = %v, want zero while the write fails", w.Oldest)
		}
		d2 := newPersonHoldDaemon(d)
		if w := check(t, d2, now.Add(2*time.Minute)); !w.Oldest.IsZero() {
			t.Errorf("a new Daemon oldest = %v, want zero for a file lacking the entry", w.Oldest)
		}
	})

	t.Run("a new Daemon with no file reads s.now", func(t *testing.T) {
		t.Parallel()
		d, _ := personHoldTown(t, now, land.LabelNeedsOverseer, "gt-a")
		if w := check(t, d, now); !w.Oldest.Equal(now) {
			t.Errorf("oldest = %v, want s.now %v", w.Oldest, now)
		}
	})

	t.Run("a new Daemon with a file lacking the entry reads zero, also after a failed write", func(t *testing.T) {
		t.Parallel()
		d, _ := personHoldTown(t, now, land.LabelNeedsOverseer, "gt-a")
		writePersonHoldText(t, d.config.TownRoot, "{}")
		d.writePersonHolds = failWrite
		for i, at := range []time.Time{now, now.Add(time.Minute)} {
			if i == 1 {
				d.writePersonHolds = nil
			}
			if w := check(t, d, at); !w.Oldest.IsZero() {
				t.Errorf("tick %d: oldest = %v, want zero for a hold lacking an entry", i, w.Oldest)
			}
		}
		if got := readPersonHoldsFile(t, d.config.TownRoot); got[key] != "" {
			t.Errorf("file = %v, want the hold recorded as \"\"", got)
		}
	})

	t.Run("a file removed after the first read reads unknown on that tick and the next", func(t *testing.T) {
		t.Parallel()
		d, _ := personHoldTown(t, now, land.LabelNeedsOverseer, "gt-a")
		writePersonHoldText(t, d.config.TownRoot, "{}")
		check(t, d, now)
		if err := os.Remove(personHoldsPath(d.config.TownRoot)); err != nil {
			t.Fatal(err)
		}
		for i, at := range []time.Time{now.Add(time.Minute), now.Add(2 * time.Minute)} {
			if w := check(t, d, at); !w.Oldest.IsZero() {
				t.Errorf("tick %d: oldest = %v, want zero after the file was removed", i, w.Oldest)
			}
		}
	})

	t.Run("a field with one unknown and one timed hold has zero Oldest", func(t *testing.T) {
		t.Parallel()
		d, bd := personHoldTown(t, now, land.LabelNeedsOverseer, "gt-a")
		bd.issuesByLabel[land.LabelNeedsOverseer] = append(bd.issuesByLabel[land.LabelNeedsOverseer],
			&beads.Issue{ID: "gt-b", Status: "open", CreatedAt: now.Add(-4 * time.Hour).Format(time.RFC3339)})
		writeJSONFile(t, personHoldsPath(d.config.TownRoot), map[string]string{
			"needs-overseer/gastown/gt-a": now.Add(-2 * time.Hour).Format(time.RFC3339),
			"needs-overseer/gastown/gt-b": "not-a-time",
		})
		if w := check(t, d, now); w.Count != 2 || !w.Oldest.IsZero() {
			t.Errorf("wait = %+v, want 2 holds and zero Oldest when one age is unknown", w)
		}
		if got := readPersonHoldsFile(t, d.config.TownRoot); got["needs-overseer/gastown/gt-b"] != "" {
			t.Errorf("file = %v, want the bad entry recorded as \"\"", got)
		}
	})
}

// One rig whose read fails fails the field, with the rig named.
func TestNeedsHumanFailsTheFieldWithTheRigNamed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	d, bd, _ := needsHumanTown(t, now)
	bd.failFor = land.LabelNeedsHuman

	_, err := (&healthSources{d: d}).NeedsHuman(context.Background())

	if err == nil || !strings.Contains(err.Error(), "rig") || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("%s: error = %v, want one naming the rig and the failure", t.Name(), err)
	}
}
