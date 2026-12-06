package cmd

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"testing"
	"time"
)

// driftFlagsNoteStat stats the record at a fixed time and fails the test on any other path.
func driftFlagsNoteStat(t *testing.T, record string) func(string) (fs.FileInfo, error) {
	return func(path string) (fs.FileInfo, error) {
		if path != record {
			t.Errorf("stat of %q, want only the recorded flags at %q", path, record)
			return nil, os.ErrNotExist
		}
		return noteFileInfo{modTime: time.Date(2026, 12, 3, 9, 15, 0, 0, time.UTC)}, nil
	}
}

// TestClusterDriftFlagsNoteBeforeTheFirstRead holds the note to one line before the first read.
func TestClusterDriftFlagsNoteBeforeTheFirstRead(t *testing.T) {
	t.Parallel()
	d, out, town := driftTestSeams(t, nil)
	record := renderFlagsPathIn(town)
	d.render.stat = driftFlagsNoteStat(t, record)
	notes := &bytes.Buffer{}
	d.notes = notes
	answer := driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), nil)
	first, seen := true, ""
	d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if first {
			seen, first = notes.String(), false
		}
		return answer(ctx, dir, env, name, args...)
	}
	if err := runClusterDrift(context.Background(), d); err != nil {
		t.Fatalf("exit with %v, want 0 for a cluster in step; printed:\n%s", err, out.String())
	}
	want := "recorded render flags: " + record + ", modified 2026-12-03T09:15:00Z\n"
	if seen != want || notes.String() != want {
		t.Errorf("notes before the first read = %q and after the run = %q, want %q both", seen, notes.String(), want)
	}
	if bytes.Contains(out.Bytes(), []byte("recorded render flags")) {
		t.Errorf("stdout = %q, want the note only on notes, never on out", out.String())
	}
}

// TestClusterDriftFlagsNoteRefusals holds each refused record to no note on notes.
func TestClusterDriftFlagsNoteRefusals(t *testing.T) {
	t.Parallel()
	damage := map[string]func(record string) error{
		"no recorded file": os.Remove,
		"record refused":   func(record string) error { return os.WriteFile(record, []byte(`{"unrecorded_flag": true}`), 0o600) },
		"record unreadable": func(record string) error {
			if err := os.Remove(record); err != nil {
				return err
			}
			return os.Mkdir(record, 0o755)
		},
	}
	for name, damageRecord := range damage {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftTestSeams(t, nil)
			record := renderFlagsPathIn(town)
			if err := damageRecord(record); err != nil {
				t.Fatalf("making the record %s: %v", name, err)
			}
			d.render.stat = driftFlagsNoteStat(t, record)
			notes := &bytes.Buffer{}
			d.notes = notes
			d.kubectl = driftNoRead(t)
			if err := runClusterDrift(context.Background(), d); err == nil {
				t.Fatalf("run exited 0 with the record %s; printed:\n%s", name, out.String())
			}
			if notes.Len() != 0 {
				t.Errorf("notes = %q, want nothing for the record %s", notes.String(), name)
			}
		})
	}
}

// TestClusterDriftFlagsNoteNeedsAStat holds a run without the stat seam to no note.
func TestClusterDriftFlagsNoteNeedsAStat(t *testing.T) {
	t.Parallel()
	d, _, town := driftTestSeams(t, nil)
	d.render.stat = nil
	notes := &bytes.Buffer{}
	d.notes = notes
	d.kubectl = driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), nil)
	if err := runClusterDrift(context.Background(), d); err != nil {
		t.Fatalf("exit with %v, want 0 for a cluster in step", err)
	}
	if notes.Len() != 0 {
		t.Errorf("notes = %q, want nothing without a stat seam", notes.String())
	}
}
