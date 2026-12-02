package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// rejectedAgentFields runs rejectedBeadFields over one bead assigned to
// gastown/ember, whose identity bead names sbx-bead, with read answering the
// seat's record (nil: the town's own read); it returns the row's fields, the
// store's read count and the error.
func rejectedAgentFields(t *testing.T, town string, read func(string, string, string) (string, error)) (rejectedBeadFields, int, error) {
	t.Helper()
	store := &fakeCommentStore{issues: map[string]*beads.Issue{
		"gt-r":                     {ID: "gt-r", Priority: 2, Assignee: "gastown/polecats/ember"},
		"gt-gastown-polecat-ember": {ID: "gt-gastown-polecat-ember", Description: "agent: sbx-bead"},
	}}
	b := newTailBeadsFromStore(func(string) (tailStore, error) { return store, nil }, tailTitleCacheSize)
	b.seatAgent = read
	key := rejectedBeadKey{Rig: "gastown", Bead: "gt-r"}
	got, err := b.rejectedBeadFields(town, []rejectedBeadKey{key})
	return got[key], store.multi, err
}

// TestTailRejectedAgentRecordRecord: a recorded agent draws with no bead read.
func TestTailRejectedAgentRecordRecord(t *testing.T) {
	t.Parallel()
	f, reads, err := rejectedAgentFields(t, t.TempDir(), func(string, string, string) (string, error) { return "sbx-record", nil })
	if err != nil || f.Agent != "sbx-record" || reads != 1 {
		t.Fatalf("agent %q after %d reads, %v; want sbx-record after the one bead read, nil", f.Agent, reads, err)
	}
}

// TestTailRejectedAgentRecordSilent: a record naming no agent draws the bead's.
func TestTailRejectedAgentRecordSilent(t *testing.T) {
	t.Parallel()
	f, _, err := rejectedAgentFields(t, t.TempDir(), nil)
	if err != nil || f.Agent != "sbx-bead" {
		t.Fatalf("agent %q, %v; want the identity bead's sbx-bead, nil", f.Agent, err)
	}
}

// TestTailRejectedAgentRecordUnreadable: an unreadable record is the error.
func TestTailRejectedAgentRecordUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// A directory where the record's file should be makes it unreadable.
	if err := os.MkdirAll(filepath.Join(town, ".runtime", "agents", "gastown", "polecat.ember.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	f, _, err := rejectedAgentFields(t, town, nil)
	if err == nil || f != (rejectedBeadFields{}) {
		t.Fatalf("fields %+v, %v; want zero fields and an unreadable-record error", f, err)
	}
}
