package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/landings"
	"github.com/steveyegge/gastown/internal/slot"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// coldStartHealth builds the daemon's health sources as a rolled town has them:
// every record the daemon before the roll persisted is on disk, and every
// record this daemon keeps in memory is empty — no previous report, no
// dispatch tick, no seat-settings read, no landing-infra observation. The
// first tick of a freshly started daemon computes from this result, so the
// cold-start tables read today's behaviour without touching production code
// (gt-ogxa07). A table adds rows about fields; it leaves this helper alone
// (gt-53pe0n).
func coldStartHealth(t *testing.T) townhealth.Inputs {
	t.Helper()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	// A rolled town has its identity file, so the config field judges the town
	// rather than the fixture. healthTown leaves it absent because the test it
	// serves pins a town with no config at all.
	writeJSONFile(t, filepath.Join(d.config.TownRoot, "mayor", "town.json"), map[string]any{
		"type": "town", "version": 2, "name": "gt",
		"owner": "operator@example.com", "public_name": "gt",
		"dolt": map[string]any{"port": 3307},
	})
	// The rolled daemon overwrote the previous process's state as it started:
	// started now, the start written as the heartbeat, count 0, so the first
	// tick reads a young process as fresh rather than as one that never beat
	// (startState, gt-v9oug).
	if err := SaveState(d.config.TownRoot, startState(1, now, "cold-start")); err != nil {
		t.Fatal(err)
	}
	src := &healthSources{d: d, evidence: townhealth.DefaultThresholds().SeatEvidence}
	stubHealthProbes(src, d.config.TownRoot, now)
	// A roll drains the landing passes before it restarts the daemon
	// (gt-u98suh), so no slot lock is held at the first tick.
	src.slots = func() (slot.Report, error) { return slot.Report{}, nil }
	th := townhealth.DefaultThresholds()
	th.DeadSamples = PatrolScanDeadSamples(d.patrol())
	// The nil previous report is the empty in-memory record: no tick has
	// computed a report yet.
	return src.inputs(now, th, nil)
}

// TestTownHealthColdStartProcessFields pins what the town health reads on the
// first tick of a freshly rolled daemon for the process fields, all of which
// are answered from the daemon itself or a live probe rather than bd. It
// records today's behaviour; a field that reads UNKNOWN here is a cold-start
// defect and is named in the bead notes (gt-ogxa07).
func TestTownHealthColdStartProcessFields(t *testing.T) {
	t.Parallel()
	in := coldStartHealth(t)
	r := townhealth.Compute(context.Background(), in)

	for _, want := range []struct {
		key     string
		tag     townhealth.Tag
		verdict townhealth.Verdict
		value   string
		detail  string
	}{
		{key: "dolt", tag: townhealth.Live, verdict: townhealth.Green, value: "p50 4ms"},
		{key: "exec-tax", tag: townhealth.Live, verdict: townhealth.Green, value: "9ms/exec"},
		{key: "host", tag: townhealth.Live, verdict: townhealth.Green, value: "load 2 on 8 cores"},
		{key: "daemon", tag: townhealth.Recorded, verdict: townhealth.Green, value: "heartbeat 0ms ago"},
		{key: "tick:git_hygiene", tag: townhealth.Recorded, verdict: townhealth.Green, value: "50m/12h"},
		{key: "tick:events_prune", tag: townhealth.Recorded, verdict: townhealth.Green, value: "50m/1h"},
		{key: "slot", tag: townhealth.Recorded, verdict: townhealth.Green, value: "free"},
		{key: "dispatch", tag: townhealth.Recorded, verdict: townhealth.Green, value: "no ticks",
			detail: "no tick in the last 10m; the daemon is younger than that"},
	} {
		got := healthField(t, r, want.key)
		if got.Tag != want.tag || got.Verdict != want.verdict || got.Value != want.value || got.Detail != want.detail {
			t.Errorf("%s = %s %s %q %q, want %s %s %q %q",
				want.key, got.Tag, got.Verdict, got.Value, got.Detail,
				want.tag, want.verdict, want.value, want.detail)
		}
	}
}

// TestTownHealthColdStartRecordedFields pins what the town health reads on the
// first tick of a freshly rolled daemon for the fields a persisted record or a
// bd read answers: landing, main, backup, config, seat, escalation and the
// three person fields. Each of them answers here rather than reading UNKNOWN,
// so this records today's values and names none as a cold-start defect
// (gt-53pe0n). The fixture's rig names no promote_target, and a town where no
// rig promotes grows no promote field, so the test pins that absence. Every
// field here answers, so the NEW and UNKNOWN rows the criterion names are
// pinned by TestTownHealthColdStartRecordedFieldsNewOrUnknown.
func TestTownHealthColdStartRecordedFields(t *testing.T) {
	t.Parallel()
	in := coldStartHealth(t)
	r := townhealth.Compute(context.Background(), in)

	for _, want := range []struct {
		key     string
		tag     townhealth.Tag
		verdict townhealth.Verdict
		value   string
		detail  string
	}{
		{key: "landing/gastown", tag: townhealth.Recorded, verdict: townhealth.Green, value: "1 pending, oldest 1m"},
		{key: "escalation", tag: townhealth.Live, verdict: townhealth.Degraded, value: "oldest 1h",
			detail: "oldest open escalation 1h old"},
		{key: "backup", tag: townhealth.Recorded, verdict: townhealth.Red, value: "none",
			detail: "no complete backup"},
		{key: "main/gastown", tag: townhealth.Recorded, verdict: townhealth.Red, value: "red",
			detail: "main red at bbbb"},
		{key: "config", tag: townhealth.Live, verdict: townhealth.Green, value: "valid"},
		{key: "needs-overseer", tag: townhealth.Live, verdict: townhealth.Green, value: "0"},
		{key: "needs-operator", tag: townhealth.Live, verdict: townhealth.Green, value: "0"},
		{key: "needs-human", tag: townhealth.Live, verdict: townhealth.Degraded, value: "1",
			detail: "1 waiting for operator, oldest 2h"},
		{key: "seat:mayor", tag: townhealth.Recorded, verdict: townhealth.Red, value: "frozen",
			detail: "frozen by the supervisor"},
		{key: "seat/gastown:polecat/opal", tag: townhealth.Recorded, verdict: townhealth.Degraded, value: "stalled 44m",
			detail: "no progress for 44m"},
	} {
		got := healthField(t, r, want.key)
		if got.Tag != want.tag || got.Verdict != want.verdict || got.Value != want.value || got.Detail != want.detail {
			t.Errorf("%s = %s %s %q %q, want %s %s %q %q",
				want.key, got.Tag, got.Verdict, got.Value, got.Detail,
				want.tag, want.verdict, want.value, want.detail)
		}
	}
	for _, f := range r.Fields {
		if f.Name == townhealth.FieldPromote {
			t.Errorf("promote = %s %s %q, want no promote field: the fixture's rig names no promote_target",
				f.Verdict, f.Value, f.Detail)
		}
	}
}

// TestTownHealthColdStartRecordedFieldsNewOrUnknown pins the NEW and UNKNOWN
// rows the recorded-fields criterion names beside green, for the main field: a
// rig that has not landed reads NEW, so a rig just added does not hold the
// town back, and a rig that landed with no post-landing verdict stays UNKNOWN
// rather than hiding a check that recorded nothing (om finding 79b32a51eb45
// on gt-53pe0n). The table above answers every field its fixture reads, so
// the two states here had no row there.
func TestTownHealthColdStartRecordedFieldsNewOrUnknown(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		landed  bool
		tag     townhealth.Tag
		verdict townhealth.Verdict
		value   string
		detail  string
	}{
		{
			name: "a rig that has not landed reads NEW",
			tag:  townhealth.New, verdict: townhealth.Green,
			value: "no landing yet", detail: "no post-landing verdict recorded yet",
		},
		{
			name:   "a landing with no post-landing verdict reads UNKNOWN",
			landed: true,
			tag:    townhealth.Unknown, verdict: townhealth.VerdictUnknown,
			value: "?", detail: "landed, but no post-landing verdict recorded",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
			d, _ := healthTown(t, now)
			town := d.config.TownRoot
			// A rig with no post-land check reads its missing verdict as n/a,
			// so both rows configure one (gt-fn9e6.34).
			writeTownFile(t, town, filepath.Join("gastown", "settings", "config.json"),
				`{"type":"rig-settings","version":1,"merge_queue":{"post_land_command":"make gate"}}`)
			// The fixture records a red verdict, so both rows clear it.
			if err := os.Remove(RedMainStatePath(town, "gastown")); err != nil {
				t.Fatal(err)
			}
			if !tt.landed {
				path, err := landings.Path(town, "gastown")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			src := &healthSources{d: d, evidence: townhealth.DefaultThresholds().SeatEvidence}
			stubHealthProbes(src, town, now)
			r := townhealth.Compute(context.Background(), src.inputs(now, townhealth.DefaultThresholds(), nil))

			got := healthField(t, r, "main/gastown")
			if got.Tag != tt.tag || got.Verdict != tt.verdict || got.Value != tt.value || got.Detail != tt.detail {
				t.Errorf("main/gastown = %s %s %q %q, want %s %s %q %q",
					got.Tag, got.Verdict, got.Value, got.Detail,
					tt.tag, tt.verdict, tt.value, tt.detail)
			}
		})
	}
}

// TestTownHealthColdStartProcessFieldsWithNoRecords pins the other branch of
// the process table: the same eight fields on a first tick with neither the
// state file nor the patrol last-run record the previous daemon writes. A
// field answered by a record reads UNKNOWN with the record it misses, never a
// green value, so the green table above is the passing side of a check whose
// failing side is observable (gt-ghomyi, om finding 9c04902dad2d on gt-ogxa07).
// The New tag never applies to these fields: only the main field carries it,
// for a rig that has not landed.
func TestTownHealthColdStartProcessFieldsWithNoRecords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	d, _ := healthTown(t, now)
	for _, path := range []string{StateFile(d.config.TownRoot), patrolLastRunPath(d.config.TownRoot)} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	src := &healthSources{d: d, evidence: townhealth.DefaultThresholds().SeatEvidence}
	stubHealthProbes(src, d.config.TownRoot, now)
	// Slots stay free as coldStartHealth leaves them: a roll drains the
	// landing passes before it restarts the daemon (gt-u98suh).
	src.slots = func() (slot.Report, error) { return slot.Report{}, nil }
	th := townhealth.DefaultThresholds()
	th.DeadSamples = PatrolScanDeadSamples(d.patrol())
	r := townhealth.Compute(context.Background(), src.inputs(now, th, nil))

	for _, want := range []struct {
		key     string
		tag     townhealth.Tag
		verdict townhealth.Verdict
		value   string
		detail  string
	}{
		{key: "dolt", tag: townhealth.Live, verdict: townhealth.Green, value: "p50 4ms"},
		{key: "exec-tax", tag: townhealth.Live, verdict: townhealth.Green, value: "9ms/exec"},
		{key: "host", tag: townhealth.Live, verdict: townhealth.Green, value: "load 2 on 8 cores"},
		{key: "daemon", tag: townhealth.Unknown, verdict: townhealth.VerdictUnknown, value: "?", detail: "no heartbeat recorded"},
		{key: "tick:git_hygiene", tag: townhealth.Unknown, verdict: townhealth.VerdictUnknown, value: "?", detail: "never recorded firing"},
		{key: "tick:events_prune", tag: townhealth.Unknown, verdict: townhealth.VerdictUnknown, value: "?", detail: "never recorded firing"},
		{key: "slot", tag: townhealth.Recorded, verdict: townhealth.Green, value: "free"},
		{key: "dispatch", tag: townhealth.Unknown, verdict: townhealth.VerdictUnknown, value: "?",
			detail: "the daemon's start time is unknown"},
	} {
		got := healthField(t, r, want.key)
		if got.Tag != want.tag || got.Verdict != want.verdict || got.Value != want.value || got.Detail != want.detail {
			t.Errorf("%s = %s %s %q %q, want %s %s %q %q",
				want.key, got.Tag, got.Verdict, got.Value, got.Detail,
				want.tag, want.verdict, want.value, want.detail)
		}
	}
}
