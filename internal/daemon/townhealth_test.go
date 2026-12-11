package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
	"github.com/steveyegge/gastown/internal/landworker"
	"github.com/steveyegge/gastown/internal/promote"
	"github.com/steveyegge/gastown/internal/slot"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// beadRead is one List call: the label asked for and the options it carried,
// so a test can check which bead plane the daemon read.
type beadRead struct {
	label string
	opts  beads.ListOptions
}

// labelBeads answers a List the way bd does, out of the plane the options
// name: Ephemeral reads the wisps table alone, IncludeInfra reads wisps and
// issues together, and a bare read sees the issues table.
type labelBeads struct {
	issuesByLabel map[string][]*beads.Issue
	wispsByLabel  map[string][]*beads.Issue
	failFor       string
	opened        int
	reads         []beadRead
}

func (b *labelBeads) open([]string, time.Duration) workBeadReader { b.opened++; return b }
func (b *labelBeads) Show(id string) (*beads.Issue, error) {
	return nil, errors.New("not used")
}
func (b *labelBeads) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	b.reads = append(b.reads, beadRead{label: opts.Label, opts: opts})
	if len(opts.LabelsAny) > 0 {
		return b.listAny(opts)
	}
	if opts.Label == b.failFor {
		return nil, errors.New("bd: timed out")
	}
	switch {
	case opts.Ephemeral:
		return b.wispsByLabel[opts.Label], nil
	case opts.IncludeInfra:
		both := append([]*beads.Issue{}, b.issuesByLabel[opts.Label]...)
		return append(both, b.wispsByLabel[opts.Label]...), nil
	default:
		return b.issuesByLabel[opts.Label], nil
	}
}

// listAny answers a LabelsAny read the way bd does: each issue carrying at
// least one of the labels once, out of the issues table, as bd's list --json
// prints it. bd prints every label the issue carries, not only the queried
// ones, and the daemon reads the labels back out of that JSON, so the fake
// writes the wire form and decodes it instead of handing back its own structs:
// the json tags, and an issue with no labels, take the real path.
func (b *labelBeads) listAny(opts beads.ListOptions) ([]*beads.Issue, error) {
	for _, l := range opts.LabelsAny {
		if l != "" && l == b.failFor {
			return nil, errors.New("bd: timed out")
		}
	}
	// Every label an issue carries in the fake's world.
	all := map[string][]string{}
	for label, list := range b.issuesByLabel {
		for _, is := range list {
			all[is.ID] = append(all[is.ID], label)
		}
	}
	var wire []map[string]any
	seen := map[string]bool{}
	for _, l := range opts.LabelsAny {
		for _, is := range b.issuesByLabel[l] {
			if seen[is.ID] {
				continue
			}
			seen[is.ID] = true
			labels := all[is.ID]
			sort.Strings(labels)
			row := map[string]any{"id": is.ID, "status": is.Status, "labels": labels,
				"created_at": is.CreatedAt, "updated_at": is.UpdatedAt}
			wire = append(wire, row)
		}
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}
	var out []*beads.Issue
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// read returns the List call that asked for label. A label read once is the
// common case; the last call wins if a test reads it twice.
func (b *labelBeads) read(t *testing.T, label string) beadRead {
	t.Helper()
	var found *beadRead
	for i := range b.reads {
		if b.reads[i].label == label {
			found = &b.reads[i]
		}
	}
	if found == nil {
		t.Fatalf("no read of %s among %+v", label, b.reads)
	}
	return *found
}

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// healthTown is a town with one landing rig and every record the health
// report reads, at now.
func healthTown(t *testing.T, now time.Time) (*Daemon, *labelBeads) {
	t.Helper()
	town := t.TempDir()
	writeJSONFile(t, filepath.Join(town, "mayor", "rigs.json"), map[string]any{"version": 1, "rigs": map[string]any{"gastown": map[string]any{}}})
	// The backup root stubHealthProbes names is an empty, readable directory:
	// a missing one reads as an error, not as "none" (gt-n5mipp).
	if err := os.MkdirAll(filepath.Join(town, "no-backups"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, StateFile(town), State{StartedAt: now.Add(-3 * time.Hour), LastHeartbeat: now.Add(-3 * time.Minute), HeartbeatCount: 12})
	for _, p := range []string{"git_hygiene", "events_prune"} {
		if err := savePatrolLastRun(town, p, now.Add(-50*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	lpath, _ := landings.Path(town, "gastown")
	if err := os.MkdirAll(filepath.Dir(lpath), 0o755); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, at := range []time.Time{now.Add(-30 * time.Hour), now.Add(-5 * time.Hour), now.Add(-time.Hour)} {
		b, _ := json.Marshal(landings.Record{Bead: "gt-x", Rig: "gastown", LandedAt: at})
		lines = append(lines, string(b))
	}
	if err := os.WriteFile(lpath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, RedMainStatePath(town, "gastown"), landworker.MainState{LastGreen: "aaaa", LastRun: "bbbb"})
	// A polecat's record names a seat only while its directory is there.
	seat := func(rig, role, name string, rec intent.Record) {
		writeJSONFile(t, intent.Seat{Rig: rig, Role: role, Name: name}.Path(town), rec)
		if role == constants.RolePolecat {
			if err := os.MkdirAll(filepath.Join(town, rig, "polecats", name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	seat("gastown", "polecat", "opal", intent.Record{Progress: &intent.Progress{SampledAt: now.Add(-time.Minute), ChangedAt: now.Add(-45 * time.Minute)}})
	seat("gastown", "polecat", "gone", intent.Record{Progress: &intent.Progress{SampledAt: now.Add(-48 * time.Hour)}})
	seat("", "mayor", "", intent.Record{Frozen: true})

	bd := &labelBeads{
		issuesByLabel: map[string][]*beads.Issue{
			"gt:ready-to-land": {
				{ID: "gt-1", Status: "open", Notes: "READY TO LAND\nBranch: polecat/opal/gt-1\nHead: aaaa\nTarget: main\nWorker: opal\nSubmitted: " + now.Add(-time.Minute).Format(time.RFC3339)},
				{ID: "gt-2", Status: "closed"},
			},
			"gt:needs-human": {{ID: "gt-3", Status: "open", CreatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)}},
		},
		wispsByLabel: map[string][]*beads.Issue{
			// Escalations are filed as ephemeral wisps.
			"gt:escalation": {{ID: "hq-9", Status: "open", Labels: []string{"gt:escalation"}, CreatedAt: now.Add(-90 * time.Minute).Format(time.RFC3339)}},
		},
	}
	d := &Daemon{
		config:        &Config{TownRoot: town},
		logger:        log.New(io.Discard, "", 0),
		clock:         clockwork.NewFakeClockAt(now),
		openWorkBeads: bd.open,
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			LandingWorker: &LandingWorkerConfig{Enabled: true},
		}},
		townHealthSources: func(s *healthSources) { stubHealthProbes(s, town, now) },
	}
	return d, bd
}

// stubHealthProbes answers the probes the unit tier cannot run: a Dolt ping, a
// program exec, the host load, the backup root, and the slot pool. A test that
// needs a probe of its own calls this first, so it replaces one source rather
// than all of them.
func stubHealthProbes(s *healthSources, town string, now time.Time) {
	s.ping = func() (time.Duration, error) { return 4 * time.Millisecond, nil }
	// The real probe writes and execs programs; the unit tier runs no
	// external tool, so a test that computes health answers it.
	s.execTax = func(context.Context) (time.Duration, error) { return 9 * time.Millisecond, nil }
	// The host load is the machine's, so a test pins it: otherwise a busy
	// host would turn a red exec-tax reading degraded under the test
	// (gt-v50sn).
	s.load1 = func(context.Context) (townhealth.HostLoad, error) {
		return townhealth.HostLoad{Average: 2, Cores: 8}, nil
	}
	s.backupRoot = func() (string, error) { return filepath.Join(town, "no-backups"), nil }
	s.slots = func() (slot.Report, error) {
		return slot.Report{Slots: []slot.SlotState{{Index: 0, Held: true, Owner: &slot.Owner{Role: "refinery", AcquiredAt: now.Add(-40 * time.Minute)}}}}, nil
	}
}

func healthField(t *testing.T, r townhealth.Report, key string) townhealth.Field {
	t.Helper()
	for _, f := range r.Fields {
		if f.Key() == key {
			return f
		}
	}
	t.Fatalf("no field %s in %+v", key, r.Fields)
	return townhealth.Field{}
}

func TestWriteTownHealth_WritesTheReportFromTheTownsRecords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)

	d.writeTownHealth()

	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !r.At.Equal(now) || r.HeartbeatCount != 12 {
		t.Errorf("At %v count %d, want the tick time and the state's count", r.At, r.HeartbeatCount)
	}
	if r.Landed == nil || *r.Landed != 2 {
		t.Errorf("Landed = %v, want the 2 landings of the last 24h", r.Landed)
	}
	for key, want := range map[string]struct {
		tag     townhealth.Tag
		verdict townhealth.Verdict
		value   string
	}{
		"dolt":                      {townhealth.Live, townhealth.Green, "p50 4ms"},
		"daemon":                    {townhealth.Recorded, townhealth.Green, "heartbeat 3m ago"},
		"landing/gastown":           {townhealth.Recorded, townhealth.Green, "1 pending, oldest 1m"},
		"main/gastown":              {townhealth.Recorded, townhealth.Red, "red"},
		"escalation":                {townhealth.Live, townhealth.Degraded, "oldest 1h"},
		"needs-human":               {townhealth.Live, townhealth.Degraded, "1"},
		"slot":                      {townhealth.Recorded, townhealth.Degraded, "refinery 40m"},
		"backup":                    {townhealth.Recorded, townhealth.Red, "none"},
		"seat/gastown:polecat/opal": {townhealth.Recorded, townhealth.Degraded, "stalled 44m"},
		"seat:mayor":                {townhealth.Recorded, townhealth.Red, "frozen"},
	} {
		got := healthField(t, r, key)
		if got.Tag != want.tag || got.Verdict != want.verdict || got.Value != want.value {
			t.Errorf("%s = %+v, want %s %s %q", key, got, want.tag, want.verdict, want.value)
		}
	}
	for _, f := range r.Fields {
		if strings.Contains(f.Subject, "gone") {
			t.Errorf("a seat the daemon no longer samples was judged: %+v", f)
		}
	}
	if got := healthField(t, r, "config"); got.Verdict != townhealth.Red || got.Tag != townhealth.Live {
		t.Errorf("config of a town with no town.json = %+v, want LIVE red", got)
	}
	if r.Verdict != townhealth.Red {
		for _, f := range r.Fields {
			t.Logf("%s %s %s %q", f.Key(), f.Tag, f.Verdict, f.Detail)
		}
		t.Errorf("verdict = %s, want red", r.Verdict)
	}
}

// The heartbeat judges by the operator's health block, not the compiled
// defaults: this block's 5ms exec-tax red puts the stub's 9ms reading over the
// line, where the default 50ms is green (gt-yi9o0).
func TestWriteTownHealth_JudgesByTheConfiguredHealthBlock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	writeJSONFile(t, filepath.Join(d.config.TownRoot, "settings", "config.json"), map[string]any{
		"type": "town-settings", "version": 1,
		"operational": map[string]any{"health": map[string]any{"exec_tax_red": "5ms"}},
	})

	d.writeTownHealth()

	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got := healthField(t, r, "exec-tax"); got.Verdict != townhealth.Red || got.Value != "9ms/exec" {
		t.Errorf("exec-tax = %+v, want RED at the configured 5ms red for the stub's 9ms reading", got)
	}
}

// A health block that does not resolve must not leave the health file stale:
// the computation still writes, on the compiled defaults rather than zero
// thresholds, and the config field names the broken block (gt-yi9o0).
func TestWriteTownHealth_BrokenHealthBlockFallsBackToDefaults(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	writeJSONFile(t, filepath.Join(d.config.TownRoot, "settings", "config.json"), map[string]any{
		"type": "town-settings", "version": 1,
		"operational": map[string]any{"health": map[string]any{"exec_tax_red": "soon"}},
	})

	d.writeTownHealth()

	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatalf("reading the health file after a broken block: %v", err)
	}
	if got := healthField(t, r, "exec-tax"); got.Verdict != townhealth.Green {
		t.Errorf("exec-tax = %+v, want GREEN at the default 50ms for the stub's 9ms reading", got)
	}
	// The 90m escalation crossing the default 1h degraded line: zero
	// thresholds would judge it green, so this pins the defaults.
	if got := healthField(t, r, "escalation"); got.Verdict != townhealth.Degraded {
		t.Errorf("escalation = %+v, want DEGRADED at the default 1h for a 90m escalation", got)
	}
	if got := healthField(t, r, "config"); got.Verdict != townhealth.Red || got.Value != "invalid" {
		t.Errorf("config = %+v, want RED invalid naming the broken block", got)
	}
}

// TestWriteTownHealth_CarriesTheLandingPassesInFlight: the report the daemon
// writes carries the landing passes the daemon has in flight, and 0 once none
// is, so a roll can wait for a quiet town from the health file alone (gt-u98suh).
func TestWriteTownHealth_CarriesTheLandingPassesInFlight(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)

	d.landingPasses.Store(2)
	d.writeTownHealth()
	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if r.LandingPasses != 2 || !r.PassesKnown {
		t.Errorf("report carries %d passes known %v, want 2 known", r.LandingPasses, r.PassesKnown)
	}

	d.landingPasses.Store(0)
	d.writeTownHealth()
	raw, err := os.ReadFile(townhealth.Path(d.config.TownRoot))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk struct {
		LandingPasses *int `json:"landing_passes"`
	}
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk.LandingPasses == nil || *onDisk.LandingPasses != 0 {
		t.Errorf("report with no pass in flight wrote landing_passes %v, want 0", onDisk.LandingPasses)
	}
	r, err = townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if r.LandingPasses != 0 || !r.PassesKnown {
		t.Errorf("report carries %d passes known %v, want 0 known", r.LandingPasses, r.PassesKnown)
	}
}

// TestTownHealthNoDaemonPassesUnknown: a health source built with no daemon
// counted no landing passes, so the report reads them unknown rather than as a
// known quiet town; a daemon with no pass in flight is still a known zero
// (gt-184ka0, gt-a4j7df).
func TestTownHealthNoDaemonPassesUnknown(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	th := townhealth.DefaultThresholds()

	for _, tt := range []struct {
		name      string
		src       *healthSources
		wantKnown bool
	}{
		{name: "no daemon", src: &healthSources{}, wantKnown: false},
		{name: "daemon with no pass in flight", src: &healthSources{d: &Daemon{}}, wantKnown: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in := tt.src.inputs(now, th, nil)
			if in.LandingPasses != 0 {
				t.Errorf("inputs carry %d passes, want 0", in.LandingPasses)
			}
			// Compute the passes from what the source answered, without the
			// other sources: the report's passes come from the count and the
			// unknown flag alone.
			r := townhealth.Compute(context.Background(), townhealth.Inputs{
				Now: now, LandingPasses: in.LandingPasses, PassesUnknown: in.PassesUnknown,
			})
			if r.PassesKnown != tt.wantKnown {
				t.Errorf("report PassesKnown = %v, want %v", r.PassesKnown, tt.wantKnown)
			}
			if r.LandingPasses != 0 {
				t.Errorf("report carries %d passes, want 0", r.LandingPasses)
			}
		})
	}
}

// A rig with no post_land_command never runs a post-landing check, so its
// lack of a verdict is n/a rather than UNKNOWN; configuring the command makes
// the missing verdict an open question again. Both read the rig's own
// settings/config.json, the file the landing worker reads (gt-fn9e6.34).
func TestWriteTownHealth_NoPostLandCommandIsNotApplicable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	// The rig has never run a post-landing check: no verdict is recorded.
	writeJSONFile(t, RedMainStatePath(d.config.TownRoot, "gastown"), landworker.MainState{})
	d.writeTownHealth()

	first, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	got := healthField(t, first, "main/gastown")
	if got.Tag != townhealth.Recorded || got.Verdict != townhealth.Green || got.Value != "n/a" {
		t.Errorf("main/gastown with no post_land_command = %+v, want a recorded green n/a", got)
	}
	if !strings.Contains(got.Detail, "no post_land_command") {
		t.Errorf("main/gastown detail = %q, want it to name the missing command", got.Detail)
	}

	// The rig configures the check after landing with no verdict recorded: no
	// run of the check recorded one, so the field is UNKNOWN and the town is
	// not ready, not a green a broken check could hide behind (gt-30ehe8).
	// healthTown records three landings for gastown.
	writeTownFile(t, d.config.TownRoot, filepath.Join("gastown", "settings", "config.json"),
		`{"type":"rig-settings","version":1,"merge_queue":{"post_land_command":"make test-slow"}}`)
	d.writeTownHealth()

	second, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got := healthField(t, second, "main/gastown"); got.Tag != townhealth.Unknown || got.Verdict != townhealth.VerdictUnknown {
		t.Errorf("main/gastown with a landing record and no verdict = %+v, want UNKNOWN", got)
	}
	if ok, _ := townhealth.Ready(second, now, townhealth.DefaultStaleAfter); ok {
		t.Error("Ready = true for a landed rig whose post-landing check recorded no verdict")
	}
}

// A rig whose landings file holds no record at all has not landed since it
// was added: its missing post-land verdict is NEW and green, so adding a rig
// does not make the town UNKNOWN or leave the daemon pod not-ready
// (gt-30ehe8).
func TestTownHealthRigWithNoLandingRecordIsNew(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	writeJSONFile(t, RedMainStatePath(d.config.TownRoot, "gastown"), landworker.MainState{})
	writeTownFile(t, d.config.TownRoot, filepath.Join("gastown", "settings", "config.json"),
		`{"type":"rig-settings","version":1,"merge_queue":{"post_land_command":"make test-slow"}}`)
	lpath, err := landings.Path(d.config.TownRoot, "gastown")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lpath); err != nil {
		t.Fatal(err)
	}

	d.writeTownHealth()

	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	got := healthField(t, r, "main/gastown")
	if got.Tag != townhealth.New || got.Verdict != townhealth.Green || got.Value != "no landing yet" {
		t.Errorf("main/gastown with no landing record = %+v, want a green NEW field", got)
	}
}

// A landings file that cannot be read leaves the main field UNKNOWN: whether
// a rig ever landed decides NEW against UNKNOWN, so a failed read must not
// pass as a rig that never landed (gt-30ehe8).
func TestTownHealthUnreadableLandingsFileIsUnknown(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	writeJSONFile(t, RedMainStatePath(d.config.TownRoot, "gastown"), landworker.MainState{})
	lpath, err := landings.Path(d.config.TownRoot, "gastown")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lpath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lpath, 0o755); err != nil {
		t.Fatal(err)
	}

	d.writeTownHealth()

	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	got := healthField(t, r, "main/gastown")
	if got.Verdict != townhealth.VerdictUnknown || !strings.Contains(got.Detail, "landings file") {
		t.Errorf("main/gastown with an unreadable landings file = %+v, want UNKNOWN naming the landings file", got)
	}
}

// A registry rig name that would leave the landings directory is refused by
// the landings reader, and the main field reads UNKNOWN: a name the reader
// will not resolve is never taken as a rig that never landed (gt-30ehe8).
func TestTownHealthRigNameThatEscapesTheLandingsDirIsUnknown(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	writeJSONFile(t, filepath.Join(d.config.TownRoot, "mayor", "rigs.json"),
		map[string]any{"version": 1, "rigs": map[string]any{"bad/name": map[string]any{}}})

	d.writeTownHealth()

	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	got := healthField(t, r, "main/bad/name")
	if got.Verdict != townhealth.VerdictUnknown || !strings.Contains(got.Detail, "invalid rig name") {
		t.Errorf("main/bad/name = %+v, want UNKNOWN naming the refused rig name", got)
	}
}

// The daemon fills a rig's post-land check from the two settings the landing
// worker reads, in the same file the worker reads them from, and carries the
// green verdict's time so the field can judge its age. Neither setting is no
// check; a settings file that is present but unreadable is an error on the rig
// rather than no setting (gt-gg9hv.7.2).
func TestTownHealthPostLandMode(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	s := &healthSources{d: d}
	settings := filepath.Join(d.config.TownRoot, "gastown", "settings", "config.json")
	writeJSONFile(t, RedMainStatePath(d.config.TownRoot, "gastown"), landworker.MainState{
		LastGreen: "aaaa", LastRun: "aaaa", LastGreenAt: now.Add(-time.Hour),
	})
	// The rig repository holds a workflow on main that posts the context the
	// settings name below, so a read of that context is not UNKNOWN.
	f := useGitfake(t, d)
	repo := filepath.Join(d.config.TownRoot, "gastown", ".repo.git")
	f.InitBare(t, repo)
	f.SetRef(t, repo, "refs/remotes/origin/main", f.Commit(t, repo, "main", "main's tip", map[string]string{
		"README.md":                 "# gastown\n",
		".forgejo/workflows/ci.yml": "name: ci\non: push\njobs:\n  post-land:\n    runs-on: ci-base\n",
	}))

	readRig := func() townhealth.RigMain {
		t.Helper()
		ms, err := s.Mains()
		if err != nil {
			t.Fatalf("Mains(): %v", err)
		}
		if len(ms) != 1 || ms[0].Rig != "gastown" {
			t.Fatalf("Mains() = %+v, want the one landing rig", ms)
		}
		return ms[0]
	}
	read := func() townhealth.RigMain {
		t.Helper()
		got := readRig()
		if got.Err != nil {
			t.Fatalf("Mains() Err = %v, want none", got.Err)
		}
		return got
	}

	if got := read(); got.PostLand != (townhealth.PostLandCheck{}) {
		t.Errorf("PostLand with no settings = %+v, want neither setting", got.PostLand)
	}
	if got := read(); !got.LastGreenAt.Equal(now.Add(-time.Hour)) {
		t.Errorf("LastGreenAt = %v, want the main state's green time", got.LastGreenAt)
	}

	writeJSONFile(t, settings, map[string]any{"type": "rig-settings", "version": 1,
		"merge_queue": map[string]any{"post_land_command": "make test-slow"}})
	if got := read().PostLand; got != (townhealth.PostLandCheck{Command: "make test-slow"}) {
		t.Errorf("PostLand with a command = %+v, want the command alone", got)
	}

	writeJSONFile(t, settings, map[string]any{"type": "rig-settings", "version": 1,
		"merge_queue": map[string]any{"post_land_status_context": "ci / post-land (push)"}})
	if got := read().PostLand; got != (townhealth.PostLandCheck{Context: "ci / post-land (push)"}) {
		t.Errorf("PostLand with a context = %+v, want the context alone", got)
	}

	writeJSONFile(t, settings, map[string]any{"type": "rig-settings", "version": 1,
		"merge_queue": map[string]any{"post_land_command": "true", "post_land_status_context": "ci / post-land (push)"}})
	if got := read().PostLand; got != (townhealth.PostLandCheck{Command: "true", Context: "ci / post-land (push)"}) {
		t.Errorf("PostLand with both = %+v, want both, the context deciding", got)
	}

	if err := os.WriteFile(settings, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readRig(); got.Err == nil {
		t.Errorf("PostLand with an unreadable settings file = %+v, want the read error rather than no setting", got)
	}
}

// A rig whose state file and settings file are both unreadable reports both
// reasons: the config read error must not overwrite the state-file read error
// (gt-x560zj).
func TestTownHealthMainsKeepsBothReadErrors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	s := &healthSources{d: d}

	statePath := RedMainStatePath(d.config.TownRoot, "gastown")
	if err := os.WriteFile(statePath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTownFile(t, d.config.TownRoot, filepath.Join("gastown", "settings", "config.json"), "{not json")

	ms, err := s.Mains()
	if err != nil {
		t.Fatalf("Mains(): %v", err)
	}
	if len(ms) != 1 || ms[0].Rig != "gastown" {
		t.Fatalf("Mains() = %+v, want the one landing rig", ms)
	}
	if ms[0].Err == nil {
		t.Fatalf("Mains() Err = nil, want both read errors")
	}
	if got := ms[0].Err.Error(); !strings.Contains(got, statePath) {
		t.Errorf("Mains() Err = %q, want it to keep the state-file read error", got)
	}
	if got := ms[0].Err.Error(); !strings.Contains(got, "post_land_status_context") {
		t.Errorf("Mains() Err = %q, want it to name the config read error", got)
	}
}

// A landing the worker keeps failing and backing off from degrades its rig's
// landing field, which the queue wait alone cannot see, and the field names
// the bead, the stage, the run of failures and the error (gt-fn9e6.44).
func TestWriteTownHealth_FailingLandingDegradesTheLandingField(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	backoff, err := landings.BackoffPath(d.config.TownRoot, "gastown")
	if err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, backoff, landings.BackoffState{
		Rig: "gastown", At: now,
		Beads: []landings.BackoffRecord{{
			Bead: "gt-failing", Stage: "push", Failures: 2,
			NextTry: now.Add(2 * time.Minute), Error: "the pre-push hook refused land/gt-failing",
		}},
	})

	d.writeTownHealth()
	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	got := healthField(t, r, "landing/gastown")
	if got.Verdict != townhealth.Degraded {
		t.Fatalf("landing/gastown = %+v, want degraded", got)
	}
	if got.Value != "1 pending, oldest 1m, 1 failing" {
		t.Errorf("value = %q, want the failing count beside the queue", got.Value)
	}
	for _, want := range []string{"gt-failing", "2 times in a row", "push", "the pre-push hook refused land/gt-failing"} {
		if !strings.Contains(got.Detail, want) {
			t.Errorf("detail %q; want it to name %q", got.Detail, want)
		}
	}
}

// The promote field reads the rig's promotion record out of the main state the
// red-main owner writes, counts the lag in the rig's repository, and stays out
// of a rig that names no promote_target (gt-fn9e6.39).
func TestWriteTownHealth_PromotionField(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	d.townHealthSources = func(s *healthSources) {
		stubHealthProbes(s, d.config.TownRoot, now)
		// The count is git's; the unit tier answers it.
		s.behind = func(rigName, promoted, green string) (int, error) {
			if rigName != "gastown" || promoted != "aaaa" || green != "bbbb" {
				t.Errorf("behind(%q, %q, %q), want the rig and the two commits of its record", rigName, promoted, green)
			}
			return 3, nil
		}
	}
	d.writeTownHealth()

	first, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range first.Fields {
		if f.Name == townhealth.FieldPromote {
			t.Fatalf("a rig with no promote_target grew a promote field: %+v", f)
		}
	}

	// The rig cuts over: its config names the target, and its promotion
	// record carries the last promotion, the green candidate, and the verdict
	// time the candidate's wait is judged by.
	writeDaemonRigConfigFile(t, filepath.Join(d.config.TownRoot, "gastown"), `{"type":"rig","version":1,"name":"gastown","default_branch":"main",
		"merge_queue":{"forgejo":{"promote_target":"git@github.com:acme/gastown.git"}}}`)
	writeJSONFile(t, RedMainStatePath(d.config.TownRoot, "gastown"), landworker.MainState{
		LastGreen: "bbbb", LastRun: "bbbb", LastGreenAt: now.Add(-time.Hour),
		State: promote.State{LastPromoted: "aaaa", LastPromotedAt: now.Add(-2 * time.Hour)},
	})
	d.writeTownHealth()

	second, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	got := healthField(t, second, "promote/gastown")
	if got.Verdict != townhealth.Green || got.Tag != townhealth.Recorded || got.Value != "3 behind" {
		t.Errorf("promote/gastown = %+v, want the recorded 3 commits of lag", got)
	}
}

// promotionsTown is a town whose landing worker serves each named rig, each
// promoting to a target with the given promote_via.
func promotionsTown(t *testing.T, promoteVia map[string]string) (string, *Daemon) {
	t.Helper()
	town := t.TempDir()
	reg := map[string]any{}
	for name, via := range promoteVia {
		reg[name] = map[string]any{}
		writeDaemonRigConfigFile(t, filepath.Join(town, name),
			`{"type":"rig","version":1,"name":"`+name+`","default_branch":"main","merge_queue":{"forgejo":{"promote_target":"git@github.com:acme/`+name+`.git","promote_via":"`+via+`"}}}`)
	}
	writeJSONFile(t, filepath.Join(town, "mayor", "rigs.json"), map[string]any{"version": 1, "rigs": reg})
	return town, &Daemon{
		config: &Config{TownRoot: town},
		logger: log.New(io.Discard, "", 0),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			LandingWorker: &LandingWorkerConfig{Enabled: true},
		}},
	}
}

// PromotionsReleaseDriven pins gt-5w9hx9: only promote_via app-promote comes
// back marked; empty, "default" and an unrecognised value do not (gt-9nigqs, gt-h8bem3).
func TestPromotionsReleaseDriven(t *testing.T) {
	t.Parallel()
	via := map[string]string{
		"apprig": "app-promote", "plainrig": "",
		"defaultrig": "default", "unknownrig": "app-promote-beta", // a prefix, not the value
	}
	town, d := promotionsTown(t, via)
	for name := range via {
		writeJSONFile(t, RedMainStatePath(town, name), landworker.MainState{LastGreen: "bbbb", LastRun: "bbbb"})
	}

	got, err := (&healthSources{d: d}).Promotions()
	if err != nil {
		t.Fatalf("Promotions: %v", err)
	}
	if len(got) != len(via) {
		t.Fatalf("Promotions = %+v, want a record for each of %d rigs", got, len(via))
	}
	for _, p := range got {
		if want := p.Rig == "apprig"; p.ReleaseDriven != want {
			t.Errorf("%s (promote_via %q) ReleaseDriven = %v, want %v", p.Rig, via[p.Rig], p.ReleaseDriven, want)
		}
	}
}

// A promotion record this run cannot read is still reported with its Err set,
// even when the rig is release-driven: the claim never hides a failed read.
func TestPromotionsReleaseDrivenUnreadableRecord(t *testing.T) {
	t.Parallel()
	town, d := promotionsTown(t, map[string]string{"apprig": "app-promote"})
	// A directory where the record belongs: reading it fails, so the promotion
	// is unknown even though the rig is release-driven.
	if err := os.MkdirAll(RedMainStatePath(town, "apprig"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := (&healthSources{d: d}).Promotions()
	if err != nil {
		t.Fatalf("Promotions: %v", err)
	}
	if len(got) != 1 || got[0].Rig != "apprig" {
		t.Fatalf("Promotions = %+v, want the one release-driven rig", got)
	}
	if got[0].Err == nil {
		t.Fatalf("apprig with an unreadable record = %+v, want its Err set", got[0])
	}
}

// A parked decision is not a pending one: deferring gt-v4ssj.7 held needs-human
// at 1 and hid the beads that arrived after it (gt-tk2xd).
func TestWriteTownHealth_NeedsHumanCountsOnlyPendingBeads(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	at := now.Add(-2 * time.Hour).Format(time.RFC3339)
	bead := func(id, status string) *beads.Issue {
		return &beads.Issue{ID: id, Status: status, CreatedAt: at}
	}
	for _, tc := range []struct {
		name    string
		beads   []*beads.Issue
		want    string
		verdict townhealth.Verdict
	}{
		{"an open bead beside a deferred one", []*beads.Issue{bead("gt-3", "open"), bead("gt-4", "deferred")}, "1", townhealth.Degraded},
		{"only parked beads", []*beads.Issue{bead("gt-4", "deferred"), bead("gt-5", "pinned")}, "0", townhealth.Green},
		{"a blocked bead still waits on an unblocker", []*beads.Issue{bead("gt-6", "blocked")}, "1", townhealth.Degraded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, bd := healthTown(t, now)
			bd.issuesByLabel["gt:needs-human"] = tc.beads
			d.writeTownHealth()

			r, err := townhealth.Read(d.config.TownRoot)
			if err != nil {
				t.Fatal(err)
			}
			got := healthField(t, r, "needs-human")
			if got.Value != tc.want || got.Verdict != tc.verdict {
				t.Errorf("needs-human = %s %q, want %s %q", got.Verdict, got.Value, tc.verdict, tc.want)
			}
		})
	}
}

// A landing held for a person is reported under the label that holds it, so
// the health line names the person who must act, and a bead carrying two of
// the labels counts once (gt-zjel5, gt-slmaz).
func TestWriteTownHealth_NeedsHumanCountsEveryPersonLabel(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	at := now.Add(-2 * time.Hour).Format(time.RFC3339)
	bead := func(id string) *beads.Issue {
		return &beads.Issue{ID: id, Status: "open", CreatedAt: at}
	}
	for _, tc := range []struct {
		name   string
		labels map[string][]*beads.Issue
		// want is the value of each person field the case should report; a
		// field it does not name reads as a green zero, never as absent.
		want map[string]string
	}{
		{"an overseer hold", map[string][]*beads.Issue{land.LabelNeedsOverseer: {bead("gt-3")}},
			map[string]string{"needs-overseer": "1"}},
		{"an operator hold", map[string][]*beads.Issue{land.LabelNeedsOperator: {bead("gt-4")}},
			map[string]string{"needs-operator": "1"}},
		{"a bead under two person labels", map[string][]*beads.Issue{
			land.LabelNeedsHuman:    {bead("gt-5")},
			land.LabelNeedsOverseer: {bead("gt-5")},
		}, map[string]string{"needs-overseer": "1"}},
		{"one bead under each label", map[string][]*beads.Issue{
			land.LabelNeedsHuman:    {bead("gt-6")},
			land.LabelNeedsOverseer: {bead("gt-7")},
			land.LabelNeedsOperator: {bead("gt-8")},
		}, map[string]string{"needs-human": "1", "needs-overseer": "1", "needs-operator": "1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, bd := healthTown(t, now)
			// healthTown seeds a gt:needs-human bead of its own; the cases
			// hold only the labels they name.
			bd.issuesByLabel = tc.labels
			d.writeTownHealth()

			r, err := townhealth.Read(d.config.TownRoot)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"needs-human", "needs-overseer", "needs-operator"} {
				got := healthField(t, r, key)
				want, ok := tc.want[key]
				if !ok {
					want = "0"
				}
				if got.Value != want {
					t.Errorf("%s = %q, want %q", key, got.Value, want)
				}
				if !ok && got.Verdict != townhealth.Green {
					t.Errorf("%s = %+v; no bead holds it, so it reads green", key, got)
				}
			}
		})
	}
}

// A failed read of any person label leaves needs-human UNKNOWN, not a count
// that reads as no one waiting on a person (gt-zjel5).
func TestWriteTownHealth_NeedsHumanFailedReadIsUnknown(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	for _, label := range []string{land.LabelNeedsHuman, land.LabelNeedsOverseer, land.LabelNeedsOperator} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			d, bd := healthTown(t, now)
			bd.failFor = label
			d.writeTownHealth()

			r, err := townhealth.Read(d.config.TownRoot)
			if err != nil {
				t.Fatal(err)
			}
			if got := healthField(t, r, "needs-human"); got.Tag != townhealth.Unknown {
				t.Errorf("needs-human = %+v, want UNKNOWN", got)
			}
		})
	}
}

// A cancelled health computation reads no label: the person waits come back as
// the context error rather than as a report of nobody waiting (gt-slmaz).
func TestWriteTownHealth_NeedsHumanStopsOnACancelledContext(t *testing.T) {
	t.Parallel()
	d, _ := healthTown(t, time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&healthSources{d: d}).NeedsHuman(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// cancelOnList is a bead reader that cancels the context the moment it is first
// read and answers every read with one waiting bead, so a health read can be
// cancelled while it is part way through the rigs it walks.
type cancelOnList struct {
	cancel func()
}

func (c *cancelOnList) Show(string) (*beads.Issue, error) { return nil, errors.New("not used") }
func (c *cancelOnList) List(beads.ListOptions) ([]*beads.Issue, error) {
	c.cancel()
	return []*beads.Issue{{ID: "gt-waiting", Status: "open"}}, nil
}

// A cancellation that lands while the rigs are being read stops the read with
// the context error, not with the counts it had gathered so far: with two
// landing rigs and the cancel arriving during the first one's read, the answer
// is the error and never a count of the one rig that was read (gt-slmaz). The
// test asserts that outcome, not how often the context is consulted.
func TestWriteTownHealth_NeedsHumanStopsBetweenRigs(t *testing.T) {
	t.Parallel()
	d, _ := healthTown(t, time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC))
	writeJSONFile(t, filepath.Join(d.config.TownRoot, "mayor", "rigs.json"),
		map[string]any{"version": 1, "rigs": map[string]any{"gastown": map[string]any{}, "other": map[string]any{}}})
	d.invalidateKnownRigsCache()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.openWorkBeads = func([]string, time.Duration) workBeadReader { return &cancelOnList{cancel: cancel} }
	if rigs := (&healthSources{d: d}).landingRigs(); len(rigs) != 2 {
		t.Fatalf("the fixture has landing rigs %v, want two so a cancel can land between them", rigs)
	}
	got, err := (&healthSources{d: d}).NeedsHuman(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("NeedsHuman = %+v, %v; want the context error, not the count of the rig read before the cancel", got, err)
	}
}

// The exec-tax line the daemon logs is its field's state changing, and a
// beat that reports the same state says nothing (gt-2ycne.1).
func TestWriteTownHealth_LogsTheExecTaxOnlyWhenItChanges(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	var logs bytes.Buffer
	d.logger = log.New(&logs, "", 0)
	median := 9 * time.Millisecond
	d.townHealthSources = func(s *healthSources) {
		s.ping = func() (time.Duration, error) { return 4 * time.Millisecond, nil }
		s.execTax = func(context.Context) (time.Duration, error) { return median, nil }
		// An idle host, so the 180 ms reading stays the red this test judges.
		s.load1 = func(context.Context) (townhealth.HostLoad, error) {
			return townhealth.HostLoad{Average: 2, Cores: 8}, nil
		}
	}

	// Every beat logs the health line itself; only the exec-tax line is
	// conditional, so the test reads that one out of the log.
	taxLines := func() []string {
		var out []string
		for _, l := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			if strings.Contains(l, "exec-tax") {
				out = append(out, l)
			}
		}
		return out
	}
	d.writeTownHealth()
	if got := taxLines(); len(got) != 0 {
		t.Errorf("first beat logged %q, want nothing: there is no baseline to change from", got)
	}
	d.writeTownHealth()
	if got := taxLines(); len(got) != 0 {
		t.Errorf("an unchanged beat logged %q, want nothing (one line per change, not per beat)", got)
	}
	median = 180 * time.Millisecond
	d.writeTownHealth()
	if got := logs.String(); !strings.Contains(got, "180ms") || !strings.Contains(got, "gt-2ycne.1") {
		t.Errorf("the transition to taxed logged %q, want the median and the bead", got)
	}
	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got := healthField(t, r, "exec-tax"); got.Verdict != townhealth.Red || r.ExecTaxMS == nil || *r.ExecTaxMS != 180 {
		t.Errorf("exec-tax = %+v with ExecTaxMS %v, want RED and 180", got, r.ExecTaxMS)
	}

	logs.Reset()
	median = 9 * time.Millisecond
	d.writeTownHealth()
	if got := logs.String(); !strings.Contains(got, "clear") {
		t.Errorf("the transition back to clear logged %q, want the clear line", got)
	}
}

// The dispatch field reads the daemon's own records — the spec_dispatch
// patrol switch, the operator hold file, and the tick decisions the ticker
// recorded — so an operator learns from gt status --line that nothing is
// filling the free seats (gt-xiw7o).
func TestWriteTownHealth_DispatchField(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, d *Daemon)
		tag     townhealth.Tag
		verdict townhealth.Verdict
		value   string
		line    string
	}{
		{
			"spec_dispatch turned off",
			func(t *testing.T, d *Daemon) {
				d.patrolConfig.Patrols.SpecDispatch = &SpecDispatchConfig{Enabled: boolPtr(false)}
			},
			townhealth.Recorded, townhealth.Red, "off", "dispatch=off[R]",
		},
		{
			"operator hold",
			func(t *testing.T, d *Daemon) {
				if err := os.WriteFile(dispatch.HoldFilePath(d.config.TownRoot), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			},
			townhealth.Recorded, townhealth.Green, "held", "",
		},
		{
			"stalled with work waiting and a free seat",
			func(t *testing.T, d *Daemon) {
				d.recordDispatchTick(tickReport(t, `{"roster": "claude-sonnet 1/2", "candidates": 3, "dispatched": null}`), now.Add(-2*time.Minute))
			},
			townhealth.Recorded, townhealth.Red, "stalled", "dispatch=stalled[R]",
		},
		{
			"no candidates",
			func(t *testing.T, d *Daemon) {
				d.recordDispatchTick(tickReport(t, `{"roster": "claude-sonnet 0/2", "candidates": 0, "dispatched": null}`), now.Add(-2*time.Minute))
			},
			townhealth.Recorded, townhealth.Green, "idle", "",
		},
		{
			"every seat at its cap",
			func(t *testing.T, d *Daemon) {
				d.recordDispatchTick(tickReport(t, `{"roster": "claude-sonnet 2/2", "candidates": 3, "dispatched": null}`), now.Add(-2*time.Minute))
			},
			townhealth.Recorded, townhealth.Green, "full", "",
		},
		{
			"a dispatch in the window",
			func(t *testing.T, d *Daemon) {
				d.recordDispatchTick(tickReport(t, `{"roster": "claude-sonnet 1/2", "candidates": 3, "dispatched": [{"line": "gt-a"}]}`), now.Add(-2*time.Minute))
			},
			townhealth.Recorded, townhealth.Green, "ok", "",
		},
		{
			"a tick that refused its candidates is not a stall",
			func(t *testing.T, d *Daemon) {
				d.recordDispatchTick(tickReport(t, `{"roster": "claude-sonnet 1/2", "candidates": 3, "dispatched": null, "refused": [{"line": "gt-a"}]}`), now.Add(-2*time.Minute))
			},
			townhealth.Recorded, townhealth.Green, "ok", "",
		},
		{
			"a daemon that has not ticked since it started is silent",
			nil,
			townhealth.Recorded, townhealth.Red, "silent", "dispatch=silent[R]",
		},
		{
			"a roster the daemon cannot read is unknown, never a full town",
			func(t *testing.T, d *Daemon) {
				d.recordDispatchTick(tickReport(t, `{"roster": "claude-sonnet x/2", "candidates": 3, "dispatched": null}`), now.Add(-2*time.Minute))
			},
			townhealth.Unknown, townhealth.VerdictUnknown, "?", "dispatch[?]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := healthTown(t, now)
			if tc.setup != nil {
				tc.setup(t, d)
			}
			d.writeTownHealth()

			r, err := townhealth.Read(d.config.TownRoot)
			if err != nil {
				t.Fatal(err)
			}
			wantTag := tc.tag
			if wantTag == "" {
				wantTag = townhealth.Recorded
			}
			got := healthField(t, r, "dispatch")
			if got.Verdict != tc.verdict || got.Value != tc.value || got.Tag != wantTag {
				t.Errorf("dispatch = %+v, want %s %q %s", got, tc.verdict, tc.value, wantTag)
			}
			line := townhealth.Line(r, now, townhealth.DefaultStaleAfter)
			if tc.line == "" {
				if strings.Contains(line, "dispatch") {
					t.Errorf("line = %q, want no dispatch token for a working dispatcher", line)
				}
				return
			}
			if !strings.Contains(line, tc.line) {
				t.Errorf("line = %q, want it to carry %q", line, tc.line)
			}
		})
	}
}

// tickReport parses one tick's JSON the way the ticker's output is read.
func tickReport(t *testing.T, json string) specDispatchTickReport {
	t.Helper()
	r, err := parseSpecDispatchReport(wireOut(json))
	if err != nil {
		t.Fatalf("parse %s: %v", json, err)
	}
	return r
}

// The second report checks the heartbeat count against the first: the
// daemon field becomes LIVE once there is a baseline.
func TestWriteTownHealth_HeartbeatAdvanceIsLiveAfterTheFirstTick(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	d.writeTownHealth()
	writeJSONFile(t, StateFile(d.config.TownRoot), State{LastHeartbeat: now, HeartbeatCount: 13})
	d.clock.(*clockwork.FakeClock).Advance(3 * time.Minute)
	d.writeTownHealth()

	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got := healthField(t, r, "daemon"); got.Tag != townhealth.Live || got.Verdict != townhealth.Green {
		t.Errorf("daemon = %+v, want LIVE green", got)
	}
}

// gt-v9oug: the state a daemon writes as it starts carries its start time as
// the heartbeat, so the health tick that runs before the first heartbeat
// reads the daemon as fresh; the same record ages into a degraded field when
// the daemon never beats, and a missing state file is still unknown.
func TestWriteTownHealth_DaemonFieldBeforeTheFirstHeartbeat(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		startedAgo time.Duration
		missing    bool
		want       townhealth.Verdict
	}{
		"fresh start is green":          {startedAgo: 20 * time.Second, want: townhealth.Green},
		"old start without a beat":      {startedAgo: 15 * time.Minute, want: townhealth.Degraded},
		"missing state file is unknown": {missing: true, want: townhealth.VerdictUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _ := healthTown(t, now)
			stateFile := StateFile(d.config.TownRoot)
			if tc.missing {
				if err := os.Remove(stateFile); err != nil {
					t.Fatal(err)
				}
			} else if err := SaveState(d.config.TownRoot, startState(4242, now.Add(-tc.startedAgo), "abc123")); err != nil {
				t.Fatal(err)
			}
			d.writeTownHealth()

			r, err := townhealth.Read(d.config.TownRoot)
			if err != nil {
				t.Fatal(err)
			}
			got := healthField(t, r, "daemon")
			if got.Verdict != tc.want {
				t.Errorf("daemon = %+v, want %s", got, tc.want)
			}
		})
	}
}

// TestWriteTownHealth_EscalationReadsTheSetEscalateListShows pins the health
// field to the set `gt escalate list` displays, over the two ways the two
// readers disagreed: a delivery carrier is not an escalation, and an
// escalation outside the wisps table is one (gt-9k2bx).
func TestWriteTownHealth_EscalationReadsTheSetEscalateListShows(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, bd := healthTown(t, now)
	// The mail carriers routed for an escalation carry gt:escalation so ack and
	// close can find them, and they stay open long after the escalation is
	// done. This one is two days old; counting it is what made the status line
	// read oldest_2d while `gt escalate list` showed nothing older than a day.
	bd.wispsByLabel["gt:escalation"] = append(bd.wispsByLabel["gt:escalation"], &beads.Issue{
		ID: "hq-wisp-msg", Status: "open", Labels: []string{"gt:escalation", "gt:message"},
		CreatedAt: now.Add(-48 * time.Hour).Format(time.RFC3339),
	})
	// An escalation outside the wisps table, which a wisps-only query misses.
	bd.issuesByLabel["gt:escalation"] = []*beads.Issue{{
		ID: "hq-esc", Status: "open", Labels: []string{"gt:escalation"},
		CreatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
	}}

	d.writeTownHealth()

	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	// hq-esc at 2h, not hq-wisp-msg at 48h (a carrier) and not the 90m wisp
	// alone (the issues-plane escalation counts).
	if got := healthField(t, r, "escalation"); got.Value != "oldest 2h" || got.Verdict != townhealth.Degraded {
		t.Errorf("escalation = %+v, want DEGRADED oldest 2h — the carriers `gt escalate list` filters must not count", got)
	}

	read := bd.read(t, "gt:escalation")
	if read.opts.Ephemeral || !read.opts.IncludeInfra {
		t.Errorf("escalation read used Ephemeral=%v IncludeInfra=%v, want the both-plane read `gt escalate list` runs",
			read.opts.Ephemeral, read.opts.IncludeInfra)
	}
}

// TestWriteTownHealth_EscalationSkipsAnEscalationWaitingOnAHuman pins the
// escalation field to the overseer beat: an escalation acked needed-human
// waits on a person, so its age does not age the town, while any other ack,
// or none, still does; an unreadable ack history reads UNKNOWN (gt-6ycqqe).
func TestWriteTownHealth_EscalationSkipsAnEscalationWaitingOnAHuman(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	esc := func(id string, age time.Duration) *beads.Issue {
		return &beads.Issue{ID: id, Status: "open", Labels: []string{"gt:escalation"}, CreatedAt: now.Add(-age).Format(time.RFC3339)}
	}
	only := func(id string, d attention.Disposition) map[string]attention.Disposition {
		return map[string]attention.Disposition{id: d}
	}
	for _, tc := range []struct {
		name    string
		issues  []*beads.Issue
		acks    map[string]attention.Disposition
		dir     bool
		value   string
		verdict townhealth.Verdict
	}{
		{"acked needed-human reads none open", []*beads.Issue{esc("hq-5h", 5*time.Hour)}, only("hq-5h", attention.DispositionNeededHuman), false, "none open", townhealth.Green},
		{"acked noise still ages", []*beads.Issue{esc("hq-5h", 5*time.Hour)}, only("hq-5h", attention.DispositionNoise), false, "oldest 5h", townhealth.Red},
		{"acked fixed-by-overseer still ages", []*beads.Issue{esc("hq-5h", 5*time.Hour)}, only("hq-5h", attention.DispositionFixedByOverseer), false, "oldest 5h", townhealth.Red},
		{"unacked still ages", []*beads.Issue{esc("hq-5h", 5*time.Hour)}, nil, false, "oldest 5h", townhealth.Red},
		{"needed-human beside an unacked escalation", []*beads.Issue{esc("hq-5h", 5*time.Hour), esc("hq-2h", 2*time.Hour)}, only("hq-5h", attention.DispositionNeededHuman), false, "oldest 2h", townhealth.Degraded},
		{"unreadable ack history reads UNKNOWN", []*beads.Issue{esc("hq-5h", 5*time.Hour)}, nil, true, "?", townhealth.VerdictUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, bd := healthTown(t, now)
			bd.wispsByLabel["gt:escalation"] = nil // only the escalations this case names
			bd.issuesByLabel["gt:escalation"] = tc.issues
			if tc.dir {
				if err := os.MkdirAll(attention.AcksHistoryPath(d.config.TownRoot), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for id, disp := range tc.acks {
				it := attention.Item{Key: "esc:" + id, Kind: attention.KindEscalation}
				if err := attention.AcknowledgeItem(d.config.TownRoot, it, now, disp); err != nil {
					t.Fatalf("acking %s: %v", id, err)
				}
			}
			d.writeTownHealth()
			r, err := townhealth.Read(d.config.TownRoot)
			if err != nil {
				t.Fatal(err)
			}
			if got := healthField(t, r, "escalation"); got.Value != tc.value || got.Verdict != tc.verdict {
				t.Errorf("escalation = %s %q, want %s %q", got.Verdict, got.Value, tc.verdict, tc.value)
			}
		})
	}
}

func TestWriteTownHealth_FailedReadsAreUnknown(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, bd := healthTown(t, now)
	bd.failFor = "gt:ready-to-land"
	if err := os.WriteFile(filepath.Join(d.config.TownRoot, ".runtime", "agents", "gastown", "polecat.opal.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.townHealthSources = func(s *healthSources) {
		s.ping = func() (time.Duration, error) { return 0, errors.New("connection refused") }
		s.execTax = func(context.Context) (time.Duration, error) { return 9 * time.Millisecond, nil }
		s.load1 = func(context.Context) (townhealth.HostLoad, error) {
			return townhealth.HostLoad{Average: 2, Cores: 8}, nil
		}
		s.backupRoot = func() (string, error) { return "", errors.New("no home") }
		s.slots = func() (slot.Report, error) { return slot.Report{}, nil }
	}

	d.writeTownHealth()

	r, err := townhealth.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got := healthField(t, r, "dolt"); got.Value != "unreachable" || got.Verdict != townhealth.Red {
		t.Errorf("dolt = %+v, want red unreachable", got)
	}
	for _, key := range []string{"landing/gastown", "backup", "seat"} {
		if got := healthField(t, r, key); got.Tag != townhealth.Unknown {
			t.Errorf("%s = %+v, want UNKNOWN", key, got)
		}
	}
	if r.Landed != nil {
		t.Errorf("Landed = %d with a rig unread, want nil", *r.Landed)
	}
}

// A backup root that is missing, or is not a directory, is not an empty one:
// the backup field names the path, and only a readable empty root reads "none"
// (gt-n5mipp).
func TestWriteTownHealth_BackupRootMissingAndEmptyReadAsDifferentTexts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	for name, tc := range map[string]struct {
		root    string
		tag     townhealth.Tag
		verdict townhealth.Verdict
		value   string
		detail  string
	}{
		"missing root":   {root: missing, tag: townhealth.Unknown, verdict: townhealth.VerdictUnknown, value: "?", detail: "backup root " + missing + " not readable"},
		"root is a file": {root: notADir, tag: townhealth.Unknown, verdict: townhealth.VerdictUnknown, value: "?", detail: "backup root " + notADir + " not readable"},
		"empty root":     {root: t.TempDir(), tag: townhealth.Recorded, verdict: townhealth.Red, value: "none", detail: "no complete backup"},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := healthTown(t, now)
			d.townHealthSources = func(s *healthSources) {
				stubHealthProbes(s, d.config.TownRoot, now)
				s.backupRoot = func() (string, error) { return tc.root, nil }
			}

			d.writeTownHealth()

			r, err := townhealth.Read(d.config.TownRoot)
			if err != nil {
				t.Fatal(err)
			}
			got := healthField(t, r, "backup")
			if got.Tag != tc.tag || got.Verdict != tc.verdict || got.Value != tc.value || !strings.Contains(got.Detail, tc.detail) {
				t.Errorf("backup = %+v, want %s %s %q with detail containing %q", got, tc.tag, tc.verdict, tc.value, tc.detail)
			}
		})
	}
}

// The walk drops the record of a polecat whose directory is gone, so a record
// that outlived its seat cannot report that seat dead forever (gt-u7voe).
func TestHealthSourcesSeatsIgnoreRecordsWhosePolecatIsGone(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	town := t.TempDir()
	sampled := func() *intent.Progress {
		return &intent.Progress{SampledAt: now.Add(-time.Minute), ChangedAt: now.Add(-45 * time.Minute)}
	}
	seat := func(rig, role, name string) string {
		t.Helper()
		p := intent.Seat{Rig: rig, Role: role, Name: name}.Path(town)
		writeJSONFile(t, p, intent.Record{Progress: sampled()})
		return p
	}
	removed := seat("gastown", "polecat", "jasper") // record kept, polecat removed
	seat("gastown", "polecat", "opal")              // record kept, polecat still there
	seat("", "mayor", "")                           // town-level seat, no polecat directory
	seat("gastown", "witness", "")                  // rig seat, no polecat directory
	if err := os.MkdirAll(filepath.Join(town, "gastown", "polecats", "opal"), 0o755); err != nil {
		t.Fatal(err)
	}

	src := &healthSources{d: &Daemon{config: &Config{TownRoot: town}}, evidence: time.Hour, now: now}
	got, err := src.Seats()
	if err != nil {
		t.Fatalf("Seats: %v", err)
	}
	var keys []string
	for _, s := range got {
		keys = append(keys, s.Rig+"/"+s.Name)
	}
	want := []string{"/mayor", "gastown/polecat/opal", "gastown/witness"}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("Seats = %v, want %v", keys, want)
	}
	if _, err := os.Stat(removed); err != nil {
		t.Fatalf("Seats deleted the record of a removed seat: %v", err)
	}
}

// A seat the patrol tick retired to stop is where the town wants it, so its
// last sample is not stall evidence and it is not listed — a record stuck at
// desired=run is what made townhealth report an idle polecat dead forever
// (gt-613vw).
func TestHealthSourcesSeatsSkipStoppedSeats(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	town := t.TempDir()
	progress := &intent.Progress{SampledAt: now.Add(-time.Minute), DeadSamples: 796}
	stop := intent.Record{Desired: intent.DesiredStop, Progress: progress}
	run := intent.Record{Progress: progress}
	for _, s := range []struct {
		name string
		rec  intent.Record
	}{{"opal", stop}, {"jasper", run}} {
		writeJSONFile(t, intent.Seat{Rig: "gastown", Role: "polecat", Name: s.name}.Path(town), s.rec)
		if err := os.MkdirAll(filepath.Join(town, "gastown", "polecats", s.name), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	src := &healthSources{d: &Daemon{config: &Config{TownRoot: town}}, evidence: time.Hour, now: now}
	got, err := src.Seats()
	if err != nil {
		t.Fatalf("Seats: %v", err)
	}
	if len(got) != 1 || got[0].Name != "polecat/jasper" {
		t.Fatalf("Seats = %+v, want only gastown/polecat/jasper", got)
	}
}

// Dispatch is where the ticker's park reaches the health record: the tracker
// holds the seat read's error (spec_seats.go, parked) and this is the only
// place the daemon hands it to townhealth. A parked ticker records no tick, so
// without the assignment the field reads it as a dispatcher gone silent — and
// the park and the field were each tested alone, which left that deletion
// invisible (gt-9w94c).
func TestHealthSourcesDispatchReportsParkedSeats(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeSpecSeatTown(t, root, specSeatPool("claude-sonnet", 2))
	d, _, _ := specSeatDaemon(t, root)
	if !specSeatTick(d) {
		t.Fatal("the first tick did not start on a seat file that parses")
	}
	src := &healthSources{d: d}

	rec, err := src.Dispatch()
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if rec.Parked != "" {
		t.Errorf("Parked = %q with the seat file readable, want none", rec.Parked)
	}

	// The body stops one character short of the closing brace: the read
	// fails, the ticker parks, and the park is all the record carries — no
	// tick ran on it.
	writeSpecSeatBody(t, root, `{"type": "town-settings", "version": 1, "polecat_pool": {"seats":`)
	if specSeatTick(d) {
		t.Fatal("the ticker ticked on a seat file that does not parse")
	}
	rec, err = src.Dispatch()
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if !strings.Contains(rec.Parked, "seat settings could not be read") {
		t.Errorf("Parked = %q, want the seat read error the ticker parked on", rec.Parked)
	}

	// A file that parses again lifts the park, so the field is not sticky.
	writeSpecSeatTown(t, root, specSeatPool("claude-sonnet", 2))
	if !specSeatTick(d) {
		t.Fatal("the ticker did not resume after the seat file parsed again")
	}
	rec, err = src.Dispatch()
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if rec.Parked != "" {
		t.Errorf("Parked = %q after a read worked again, want none", rec.Parked)
	}
}

func TestSeatHomeMapsPolecatDirectoriesOnly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		rig, stem string
		want      string
		known     bool
	}{
		{"gastown", "polecat.opal", "/town/gastown/polecats/opal", true},
		{"gastown", "witness", "", false},
		{"gastown", "refinery", "", false},
		{"gastown", "crew.moss", "", false},
		{"", "polecat.opal", "", false},
	}
	for _, c := range cases {
		got, known := seatHome("/town", c.rig, c.stem)
		if got != c.want || known != c.known {
			t.Errorf("seatHome(%q, %q) = %q, %v; want %q, %v", c.rig, c.stem, got, known, c.want, c.known)
		}
	}
}
