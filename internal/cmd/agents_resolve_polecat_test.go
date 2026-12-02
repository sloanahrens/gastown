package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/constants"
)

// A recorded polecat answers with its record's id, plain and --json; a failed JSON write is returned.
//
//testpolicy:allow parallel — the test sets the --json flag variable, which resolvePolecatRecord reads
func TestAgentsResolvePolecatFound(t *testing.T) {
	town := recordTown(t)
	writeRecord(t, town, "gastown", constants.RolePolecat, "flint", recordTimes)
	const wantID = "gt-gastown-polecat-flint"
	resolve := func(out *bytes.Buffer) (bool, error) {
		cmd := &cobra.Command{}
		cmd.SetOut(out)
		return resolvePolecatRecord(cmd, town, constants.RolePolecat, "")
	}
	var out bytes.Buffer
	if handled, err := resolve(&out); err != nil || !handled || out.String() != wantID+"\n" {
		t.Fatalf("handled %v, error %v, output %q; want %q", handled, err, out.String(), wantID)
	}
	//testpolicy:allow no-global-swap — resolvePolecatRecord reads the --json flag variable; it is not an argument
	agentsResolveJSON = true
	//testpolicy:allow no-global-swap — restores the flag variable swapped above
	t.Cleanup(func() { agentsResolveJSON = false })
	out.Reset()
	if handled, err := resolve(&out); err != nil || !handled {
		t.Fatalf("--json: handled %v, error %v", handled, err)
	}
	want := agentsResolveResult{ID: wantID, Source: string(agentSourceIntentRecord), Status: "open"}
	var got agentsResolveResult
	if err := json.NewDecoder(&out).Decode(&got); err != nil || got != want {
		t.Fatalf("decoded %+v (error %v), want %+v", got, err, want)
	}
	sentinel := errors.New("output is closed")
	cmd := &cobra.Command{}
	cmd.SetOut(nomatchBadWriter{err: sentinel})
	if handled, err := resolvePolecatRecord(cmd, town, constants.RolePolecat, ""); handled || !errors.Is(err, sentinel) {
		t.Fatalf("encode error: handled %v, error %v; want the writer's error", handled, err)
	}
}

// No town root, no record, or an unreadable record is an error with no id printed; the no-record
// diagnostic is the not-found answer.
func TestAgentsResolvePolecatError(t *testing.T) {
	t.Parallel()
	town := recordTown(t)
	malformed := recordTown(t)
	placeFile(t, filepath.Join(malformed, ".runtime", "agents", "gastown", "polecat.flint.json"), "{not json")
	tests := []struct {
		name    string
		cwd     string
		rig     string
		handled bool
		wantErr string
	}{
		{"no town root", t.TempDir(), "", false, "no town root"},
		{"no record", town, "", true, `no recorded seat found for role "polecat"`},
		{"no record in a named rig", town, "gastown", true, `no recorded seat found for role "polecat" in rig "gastown"`},
		{"record that cannot be read", malformed, "", false, "polecat.flint.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&out)
			handled, err := resolvePolecatRecord(cmd, tt.cwd, constants.RolePolecat, tt.rig)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
			if handled != tt.handled || out.Len() != 0 {
				t.Fatalf("handled %v, output %q; want handled %v and no answer", handled, out.String(), tt.handled)
			}
		})
	}
}

// A crew role is left to the caller's agent-bead path: not handled, no answer.
func TestAgentsResolvePolecatOtherRole(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	handled, err := resolvePolecatRecord(cmd, t.TempDir(), constants.RoleCrew, "")
	if err != nil || handled || out.Len() != 0 {
		t.Fatalf("handled %v, error %v, output %q; want not handled, no error, no answer", handled, err, out.String())
	}
}
