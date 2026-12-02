package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// nukeHookRecord answers readAgentHookBeadWith for seat ember in town, recording the bead read.
func nukeHookRecord(town, beadHook string) (hook string, beadRead bool, warn string) {
	var out bytes.Buffer
	hook = readAgentHookBeadWith(&out, "gastown/polecats/ember",
		func() (seatfacts.Facts, error) { return seatfacts.Read(town, polecatIntentSeat("gastown", "ember")) },
		func() string { beadRead = true; return beadHook })
	return hook, beadRead, out.String()
}

// TestNukeHookRecordUsed: a record's work bead is answered with no bead read (gt-xom1x3).
func TestNukeHookRecordUsed(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if _, err := intent.Update(town, polecatIntentSeat("gastown", "ember"), func(r *intent.Record) error { r.TurnState, r.WorkBead = "done", "gt-record"; return nil }); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	hook, beadRead, warn := nukeHookRecord(town, "gt-bead")
	if hook != "gt-record" || beadRead || warn != "" {
		t.Errorf("hook = %q (bead read %v, warning %q), want the record's gt-record and no bead read", hook, beadRead, warn)
	}
}

// TestNukeHookRecordSilent: a seat with no recorded facts answers the bead's hook (gt-xom1x3).
func TestNukeHookRecordSilent(t *testing.T) {
	t.Parallel()
	if hook, beadRead, warn := nukeHookRecord(t.TempDir(), "gt-bead"); hook != "gt-bead" || !beadRead || warn != "" {
		t.Errorf("hook = %q (bead read %v, warning %q), want the bead's gt-bead with no warning", hook, beadRead, warn)
	}
}

// TestNukeHookRecordUnreadable: an unreadable record warns and answers the bead's hook (gt-xom1x3).
func TestNukeHookRecordUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := polecatIntentSeat("gastown", "ember").Path(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating the record directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"turn_state": "done"`), 0o644); err != nil {
		t.Fatalf("writing the malformed record: %v", err)
	}
	hook, beadRead, warn := nukeHookRecord(town, "gt-bead")
	if hook != "gt-bead" || !beadRead {
		t.Errorf("hook = %q (bead read %v), want the bead's gt-bead", hook, beadRead)
	}
	if !strings.Contains(warn, "gastown/polecats/ember") {
		t.Errorf("warning %q does not name the seat", warn)
	}
}
