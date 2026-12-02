package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
)

// writePoolSeatRefsRecord writes the intent record of polecat ember in town with
// the two beads a seat's record names: the last source issue and the work bead.
func writePoolSeatRefsRecord(t *testing.T, town, lastWorkBead, workBead string) {
	t.Helper()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}, func(r *intent.Record) error {
		r.TurnState, r.ExitType, r.CleanupStatus = "done", "COMPLETED", "clean"
		r.WorkBead, r.LastWorkBead, r.Agent = workBead, lastWorkBead, "claude-sonnet"
		return nil
	}); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
}

// TestPoolSeatBatchRecordRefsNames: a record naming a hook bead and a different
// source issue answers both, the source issue first; two equal names answer one.
func TestPoolSeatBatchRecordRefsNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		lastWorkBead string
		workBead     string
		want         []string
	}{
		{name: "distinct names", lastWorkBead: "gt-last", workBead: "gt-landing", want: []string{"gt-last", "gt-landing"}},
		{name: "equal names", lastWorkBead: "gt-same", workBead: "gt-same", want: []string{"gt-same"}},
		{name: "hook bead only", workBead: "gt-landing", want: []string{"gt-landing"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writePoolSeatRefsRecord(t, town, tc.lastWorkBead, tc.workBead)
			if got := poolSeatRecordRefs(town, "gastown", "ember"); !slices.Equal(got, tc.want) {
				t.Errorf("poolSeatRecordRefs() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestPoolSeatBatchRecordRefsUnreadable: a record that cannot be parsed answers nil.
func TestPoolSeatBatchRecordRefsUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}.Path(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating the record's directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"turn_state": "done"`), 0o644); err != nil {
		t.Fatalf("writing the malformed record: %v", err)
	}
	if got := poolSeatRecordRefs(town, "gastown", "ember"); got != nil {
		t.Errorf("poolSeatRecordRefs() = %q, want nil", got)
	}
}

// TestPoolSeatBatchRecordRefsSilent: a seat with no record answers nil.
func TestPoolSeatBatchRecordRefsSilent(t *testing.T) {
	t.Parallel()
	if got := poolSeatRecordRefs(t.TempDir(), "gastown", "ember"); got != nil {
		t.Errorf("poolSeatRecordRefs() = %q, want nil", got)
	}
}
