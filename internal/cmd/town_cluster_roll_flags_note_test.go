package cmd

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// flagsNoteRoll is the four-Deployment fixture with notes wired; it returns the record path.
func flagsNoteRoll(t *testing.T) (*clusterRollFixture, *bytes.Buffer, string) {
	t.Helper()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	f := newClusterRollFixture(t, d.render, driftAnswering(t, m, driftGatewayProbeMoved))
	record := renderFlagsPathIn(town)
	f.deps.apply.render.stat = driftFlagsNoteStat(t, record)
	notes := &bytes.Buffer{}
	f.deps.apply.notes = notes
	return f, notes, record
}

// TestClusterRollFlagsNote: the dry run writes the record's note to notes once, and not to the output.
func TestClusterRollFlagsNote(t *testing.T) {
	t.Parallel()
	f, notes, record := flagsNoteRoll(t)
	want := "recorded render flags: " + record + ", modified 2026-12-03T09:15:00Z\n"
	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("roll: %v\nprinted:\n%s", err, f.out.String())
	}
	if notes.String() != want {
		t.Errorf("notes = %q, want %q once", notes.String(), want)
	}
	if strings.Contains(f.out.String(), "recorded render flags") {
		t.Errorf("out = %q, want the note only on notes", f.out.String())
	}
}

// TestClusterRollFlagsNoteRefusals: no record, or a refused one, writes no note.
func TestClusterRollFlagsNoteRefusals(t *testing.T) {
	t.Parallel()
	damage := map[string]func(record string) error{
		"no recorded file": os.Remove,
		"record refused": func(record string) error {
			return os.WriteFile(record, []byte(`{"unrecorded_flag": true}`), 0o600)
		},
	}
	for name, damageRecord := range damage {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, notes, record := flagsNoteRoll(t)
			if err := damageRecord(record); err != nil {
				t.Fatalf("making the record %s: %v", name, err)
			}
			if err := runTownClusterRoll(f.deps); err == nil {
				t.Fatalf("roll exited 0 with the record %s; printed:\n%s", name, f.out.String())
			}
			if notes.Len() != 0 {
				t.Errorf("notes = %q, want nothing for the record %s", notes.String(), name)
			}
		})
	}
}
