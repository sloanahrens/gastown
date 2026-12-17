package cmd

import (
	"slices"
	"strings"
	"testing"
)

// TestSlingTrackerPour: a formula pour on a tracker rig cooks the vars and runs
// no mol bond, since the tracker's bd shim refuses mol (gt-v8ah0d). A Dolt rig
// pours and bonds as before. A backend that is neither fails the pour, naming
// it, before any bd call.
func TestSlingTrackerPour(t *testing.T) {
	t.Parallel()
	const bead = "gt-abc123"
	tests := []struct {
		name     string
		route    string
		wantBond bool
		wantErr  string
	}{
		{
			name:  "a tracker rig cooks and pours no molecule",
			route: `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"tracker"}`,
		},
		{
			name:     "a Dolt rig pours and bonds",
			route:    `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"dolt"}`,
			wantBond: true,
		},
		{
			name:    "an unknown backend fails the pour naming it",
			route:   `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"sqlite"}`,
			wantErr: `"sqlite"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := formulaTown(t, tt.route, `{"prefix":"hq-","path":"."}`)
			bd := formulaBDFake(`{"result_id":"gt-abc123","id_mapping":{"mol-polecat-work":"gt-wisp-288"}}`)

			result, err := formulaBDVia(bd.open).instantiate("mol-polecat-work", bead, "Test Bug Fix", "", townRoot, nil)
			log := bd.log()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("instantiate error = %v, want one naming %s", err, tt.wantErr)
				}
				if result != nil {
					t.Errorf("result = %+v on a refused pour, want nil", result)
				}
				if log != "" {
					t.Errorf("bd was called on a refused pour:\n%s", log)
				}
				return
			}
			if err != nil {
				t.Fatalf("instantiate failed: %v", err)
			}
			if result.BeadToHook != bead {
				t.Errorf("BeadToHook = %q, want the base bead %s", result.BeadToHook, bead)
			}
			if !slices.Contains(result.FormulaVars, "issue="+bead) {
				t.Errorf("FormulaVars = %v, want issue=%s among them", result.FormulaVars, bead)
			}
			if logLineWith(log, "cook mol-polecat-work") == "" {
				t.Errorf("formula not cooked:\n%s", log)
			}
			bond := logLineWith(log, "mol bond ")
			if !tt.wantBond {
				if bond != "" {
					t.Errorf("pour on a tracker rig ran %q; want no bd mol", bond)
				}
				if result.WispRootID != "" {
					t.Errorf("WispRootID = %q on a tracker rig, want empty", result.WispRootID)
				}
				return
			}
			if bond == "" {
				t.Errorf("pour on a Dolt rig ran no mol bond:\n%s", log)
			}
			if result.WispRootID != "gt-wisp-288" {
				t.Errorf("WispRootID = %q, want gt-wisp-288", result.WispRootID)
			}
		})
	}
}
