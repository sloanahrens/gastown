package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/constants"
)

// A recorded polecat answers with its record's id, plain and --json; a failed JSON write is returned.
func TestAgentsResolvePolecatFound(t *testing.T) {
	t.Parallel()
	town := recordTown(t)
	writeRecord(t, town, "gastown", constants.RolePolecat, "flint", recordTimes)
	const wantID = "gt-gastown-polecat-flint"
	resolve := func(out *bytes.Buffer, asJSON bool) (bool, error) {
		cmd := &cobra.Command{}
		cmd.SetOut(out)
		return resolvePolecatRecord(cmd, town, constants.RolePolecat, "", asJSON, false)
	}
	var out bytes.Buffer
	if handled, err := resolve(&out, false); err != nil || !handled || out.String() != wantID+"\n" {
		t.Fatalf("handled %v, error %v, output %q; want %q", handled, err, out.String(), wantID)
	}
	out.Reset()
	if handled, err := resolve(&out, true); err != nil || !handled {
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
	if handled, err := resolvePolecatRecord(cmd, town, constants.RolePolecat, "", false, false); handled || !errors.Is(err, sentinel) {
		t.Fatalf("write error: handled %v, error %v; want the writer's error", handled, err)
	}
	if handled, err := resolvePolecatRecord(cmd, town, constants.RolePolecat, "", true, false); handled || !errors.Is(err, sentinel) {
		t.Fatalf("--json encode error: handled %v, error %v; want the writer's error", handled, err)
	}
}

// No town root, no record, a rig that is a path, or an unreadable record is an error with no id
// printed; the no-record diagnostic is the not-found answer.
func TestAgentsResolvePolecatError(t *testing.T) {
	t.Parallel()
	town := recordTown(t)
	malformed := recordTown(t)
	placeFile(t, filepath.Join(malformed, ".runtime", "agents", "gastown", "polecat.flint.json"), "{not json")
	// notTown is a child of the test's temp directory, and neither it nor any
	// directory above it in the temp root holds a mayor/town.json, so it is not
	// a town root.
	notTown := filepath.Join(t.TempDir(), "not-a-town")
	if err := os.Mkdir(notTown, 0o755); err != nil {
		t.Fatalf("creating the no-town-root fixture: %v", err)
	}
	tests := []struct {
		name    string
		cwd     string
		rig     string
		handled bool
		wantErr string
	}{
		{"no town root", notTown, "", false, "no town root"},
		{"no record", town, "", true, `no recorded seat found for role "polecat"`},
		{"no record in a named rig", town, "gastown", true, `no recorded seat found for role "polecat" in rig "gastown"`},
		{"rig that is a path", town, "../x", false, `invalid --rig "../x"`},
		{"record that cannot be read", malformed, "", false, "polecat.flint.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&out)
			handled, err := resolvePolecatRecord(cmd, tt.cwd, constants.RolePolecat, tt.rig, false, false)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
			if handled != tt.handled || out.Len() != 0 {
				t.Fatalf("handled %v, output %q; want handled %v and no answer", handled, out.String(), tt.handled)
			}
		})
	}
}

// A no-record answer in --json writes the error object and exits 1 silently, through noAgentMatch.
func TestAgentsResolvePolecatJSONNotFound(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	handled, err := resolvePolecatRecord(cmd, recordTown(t), constants.RolePolecat, "", true, false)
	if code, ok := IsSilentExit(err); !handled || !ok || code != 1 {
		t.Fatalf("handled %v, error %v; want handled and a silent exit 1", handled, err)
	}
	var got struct {
		Error string `json:"error"`
	}
	if decodeErr := json.NewDecoder(&out).Decode(&got); decodeErr != nil {
		t.Fatalf("decoding the error object: %v", decodeErr)
	}
	if want := `no recorded seat found for role "polecat"`; got.Error != want {
		t.Fatalf("error object = %q, want %q", got.Error, want)
	}
}

// A crew role is left to the caller's agent-bead path: not handled, no answer.
func TestAgentsResolvePolecatOtherRole(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	handled, err := resolvePolecatRecord(cmd, t.TempDir(), constants.RoleCrew, "", false, false)
	if err != nil || handled || out.Len() != 0 {
		t.Fatalf("handled %v, error %v, output %q; want not handled, no error, no answer", handled, err, out.String())
	}
}

// A polecat resolve whose record lookup fails returns the error and prints nothing.
func TestAgentsResolvePolecatRecordError(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	err := agentsResolve(cmd, constants.RolePolecat, "../x", false, false)
	if err == nil || !strings.Contains(err.Error(), `invalid --rig "../x"`) || out.Len() != 0 {
		t.Fatalf("error %v, output %q; want the invalid --rig error and no answer", err, out.String())
	}
}
