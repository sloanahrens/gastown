package cmd

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
)

// writeNuxIntentRecord writes the intent record of polecat nux in town, edited by update.
func writeNuxIntentRecord(t *testing.T, town string, update func(*intent.Record)) {
	t.Helper()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"}, func(r *intent.Record) error {
		update(r)
		return nil
	}); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
}

// TestPolecatGitStateRecordAgent: a seat is probed with the agent its intent record names.
func TestPolecatGitStateRecordAgent(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeNuxIntentRecord(t, town, func(r *intent.Record) { r.TurnState, r.Agent = "working", "codex-record" })
	reads := polecatGitStateReadsFor(town, "gastown", "nux")
	reads.probe = func(agent, _ string) (polecat.LiveGitState, bool) {
		if agent != "codex-record" {
			t.Errorf("probe asked about agent %q, want the record's codex-record", agent)
		}
		return polecat.LiveGitState{}, true
	}
	if err := reportPolecatGitState(io.Discard, "gastown", "nux", "/stale/host/clone", "gt-nux", reads, false); err != nil {
		t.Fatalf("reportPolecatGitState: %v", err)
	}
}

// TestPolecatGitStateRecordUnreadable: a record that cannot be parsed is an error, never a silent seat.
func TestPolecatGitStateRecordUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeNuxIntentRecord(t, town, func(*intent.Record) {})
	if err := os.WriteFile(intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"}.Path(town), []byte(`{"turn_state": "done"`), 0o644); err != nil {
		t.Fatalf("writing the malformed record: %v", err)
	}
	if _, err := polecatGitStateReadsFor(town, "gastown", "nux").agent(); err == nil || !strings.Contains(err.Error(), "reading its intent facts") {
		t.Errorf("agent read error = %v, want the unreadable record's error", err)
	}
}

// TestAgentBeadRetireGitStateSilentAndError: the agent comes from the intent record alone. A
// silent record is a host seat with an empty agent and no error; an unreadable record is an error.
func TestAgentBeadRetireGitStateSilentAndError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, town string)
		wantErr string
	}{
		{
			name:  "no record is a host seat",
			setup: func(*testing.T, string) {},
		},
		{
			name: "a record naming only an agent is silent",
			setup: func(t *testing.T, town string) {
				writeNuxIntentRecord(t, town, func(r *intent.Record) { r.Agent = "codex-record" })
			},
		},
		{
			name: "an unreadable record is an error",
			setup: func(t *testing.T, town string) {
				path := intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"}.Path(town)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatalf("creating the intent record directory: %v", err)
				}
				if err := os.WriteFile(path, []byte(`{"turn_state": "done"`), 0o644); err != nil {
					t.Fatalf("writing the malformed record: %v", err)
				}
			},
			wantErr: "reading its intent facts",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			tc.setup(t, town)
			agent, err := polecatGitStateReadsFor(town, "gastown", "nux").agent()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("agent() error = %v, want one naming %q", err, tc.wantErr)
				}
				// The failed read is reported against the seat record, never the agent bead.
				var out bytes.Buffer
				reads := polecatGitStateReadsFor(town, "gastown", "nux")
				reads.probe = func(string, string) (polecat.LiveGitState, bool) {
					t.Error("the sandbox probe ran with an unreadable record")
					return polecat.LiveGitState{}, false
				}
				if err := reportPolecatGitState(&out, "gastown", "nux", "/stale/host/clone", "gt-nux", reads, false); err != nil {
					t.Fatalf("reportPolecatGitState: %v", err)
				}
				if got := out.String(); !strings.Contains(got, "could not read the polecat's seat record") || strings.Contains(got, "agent bead") {
					t.Errorf("report = %q, want the seat record named and no agent bead", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("agent() error = %v, want none", err)
			}
			if agent != "" {
				t.Errorf("agent() = %q, want the empty host-seat name", agent)
			}
		})
	}
}

// TestAgentBeadRetireGitStateAgent: a record that names an agent answers it, trimmed of surrounding space.
func TestAgentBeadRetireGitStateAgent(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeNuxIntentRecord(t, town, func(r *intent.Record) { r.TurnState, r.Agent = "working", "  codex-record  " })
	agent, err := polecatGitStateReadsFor(town, "gastown", "nux").agent()
	if err != nil {
		t.Fatalf("agent(): %v", err)
	}
	if agent != "codex-record" {
		t.Errorf("agent() = %q, want %q", agent, "codex-record")
	}
}
