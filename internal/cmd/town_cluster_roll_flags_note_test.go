package cmd

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

// flagsNoteStore is the fixture's landing hold, keeping notes at Create.
type flagsNoteStore struct {
	inner    *rollStore
	notes    *bytes.Buffer
	atCreate string
	created  bool
}

func (s *flagsNoteStore) Create(ctx context.Context, content string) error {
	s.atCreate, s.created = s.notes.String(), true
	return s.inner.Create(ctx, content)
}

func (s *flagsNoteStore) Read(ctx context.Context) (string, bool, error) { return s.inner.Read(ctx) }
func (s *flagsNoteStore) Remove(ctx context.Context) error               { return s.inner.Remove(ctx) }

// flagsNoteRoll is the four-Deployment fixture with notes wired; it returns the record path.
func flagsNoteRoll(t *testing.T, dryRun bool) (*clusterRollFixture, *bytes.Buffer, *flagsNoteStore, string) {
	t.Helper()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	f := newClusterRollFixture(t, d.render, clusterRollAnswering(t, driftAnswering(t, m, driftGatewayProbeMoved)))
	record := renderFlagsPathIn(town)
	f.deps.apply.render.stat = driftFlagsNoteStat(t, record)
	notes := &bytes.Buffer{}
	f.deps.apply.notes = notes
	store := &flagsNoteStore{inner: f.store, notes: notes}
	f.deps.store = store
	f.deps.dryRun = dryRun
	return f, notes, store, record
}

// TestClusterRollFlagsNote: a dry run and a real roll each write the record's note to notes once, the real roll before the hold.
func TestClusterRollFlagsNote(t *testing.T) {
	t.Parallel()
	for name, dryRun := range map[string]bool{"dry run": true, "real roll": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, notes, store, record := flagsNoteRoll(t, dryRun)
			want := "recorded render flags: " + record + ", modified 2026-12-03T09:15:00Z\n"
			if err := runTownClusterRoll(f.deps); err != nil {
				t.Fatalf("roll: %v\nprinted:\n%s", err, f.out.String())
			}
			if notes.String() != want {
				t.Errorf("notes = %q, want %q once", notes.String(), want)
			}
			if dryRun {
				if len(f.events.calls) != 0 {
					t.Errorf("calls = %v, want no hold taken", f.events.calls)
				}
			} else if !store.created || store.atCreate != want {
				t.Errorf("notes at the hold = %q (created %v), want %q before it", store.atCreate, store.created, want)
			}
			if strings.Contains(f.out.String(), "recorded render flags") {
				t.Errorf("out = %q, want the note only on notes", f.out.String())
			}
		})
	}
}

// TestClusterRollFlagsNoteRefusals: no record, or a refused one, writes no note and takes no hold.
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
			f, notes, store, record := flagsNoteRoll(t, false)
			if err := damageRecord(record); err != nil {
				t.Fatalf("making the record %s: %v", name, err)
			}
			if err := runTownClusterRoll(f.deps); err == nil {
				t.Fatalf("roll exited 0 with the record %s; printed:\n%s", name, f.out.String())
			}
			if notes.Len() != 0 {
				t.Errorf("notes = %q, want nothing for the record %s", notes.String(), name)
			}
			if store.created || len(f.events.calls) != 0 {
				t.Errorf("calls = %v, want no hold taken for the record %s", f.events.calls, name)
			}
		})
	}
}
