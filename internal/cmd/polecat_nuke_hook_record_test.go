package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// nukeHookRecord answers readAgentHookBeadWith for seat ember in a town, its
// rig at town/gastown, with the production record read.
func nukeHookRecord(town string) (hook, warn string) {
	var out bytes.Buffer
	hook = readAgentHookBeadWith(&out, &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")},
		"gastown", "ember", seatfacts.Read)
	return hook, out.String()
}

// TestAgentBeadRetireHookBeadAnswers: a record that answers returns its work
// bead (gt-cleg72).
func TestAgentBeadRetireHookBeadAnswers(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if _, err := intent.Update(town, polecatIntentSeat("gastown", "ember"), func(r *intent.Record) error { r.TurnState, r.WorkBead = "done", "gt-record"; return nil }); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	hook, warn := nukeHookRecord(town)
	if hook != "gt-record" || warn != "" {
		t.Errorf("hook = %q (warning %q), want the record's gt-record and no warning", hook, warn)
	}
}

// TestAgentBeadRetireHookBeadSilentAndUnreadable: a silent record answers no
// work bead, and an unreadable record warns naming the seat and answers no
// work bead; neither reads an agent bead (gt-cleg72).
func TestAgentBeadRetireHookBeadSilentAndUnreadable(t *testing.T) {
	t.Parallel()
	t.Run("silent", func(t *testing.T) {
		t.Parallel()
		hook, warn := nukeHookRecord(t.TempDir())
		if hook != "" || warn != "" {
			t.Errorf("hook = %q (warning %q), want no work bead and no warning", hook, warn)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		path := polecatIntentSeat("gastown", "ember").Path(town)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("creating the record directory: %v", err)
		}
		if err := os.WriteFile(path, []byte(`{"turn_state": "done"`), 0o644); err != nil {
			t.Fatalf("writing the malformed record: %v", err)
		}
		hook, warn := nukeHookRecord(town)
		if hook != "" {
			t.Errorf("hook = %q, want no work bead", hook)
		}
		if !strings.Contains(warn, "gastown/polecats/ember") {
			t.Errorf("warning %q does not name the seat", warn)
		}
	})
}
