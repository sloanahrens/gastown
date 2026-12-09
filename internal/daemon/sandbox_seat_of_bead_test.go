package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/session"
)

// TestSandboxSeatsOfBead: the polecats holding the bead, sorted and once each;
// no seat for another rig, bead, empty bead or unsafe name; an unreadable record
// is skipped; a missing registry names none; an unlistable one is an error (gt-vmaxkv).
func TestSandboxSeatsOfBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		recs    []session.SandboxRecord
		bead    string
		setup   func(t *testing.T, town string)
		want    []string
		wantErr bool
	}{
		{"match", []session.SandboxRecord{{Session: "sbx-toast", Rig: "gastown", Polecat: "toast", WorkBead: "gt-abc"}, {Session: "sbx-furiosa", Rig: "gastown", Polecat: "furiosa", WorkBead: "gt-abc"}, {Session: "sbx-toast-2", Rig: "gastown", Polecat: "toast", WorkBead: "gt-abc"}}, "gt-abc", nil, []string{"furiosa", "toast"}, false},
		{"other rig", []session.SandboxRecord{{Session: "sbx-toast", Rig: "other", Polecat: "toast", WorkBead: "gt-abc"}}, "gt-abc", nil, nil, false},
		{"other bead", []session.SandboxRecord{{Session: "sbx-toast", Rig: "gastown", Polecat: "toast", WorkBead: "gt-zzz"}}, "gt-abc", nil, nil, false},
		{"empty bead", []session.SandboxRecord{{Session: "sbx-toast", Rig: "gastown", Polecat: "toast"}}, "", nil, nil, false},
		{"unsafe name", []session.SandboxRecord{{Session: "sbx-bad", Rig: "gastown", Polecat: "../x", WorkBead: "gt-abc"}}, "gt-abc", nil, nil, false},
		{"unreadable record", []session.SandboxRecord{{Session: "sbx-toast", Rig: "gastown", Polecat: "toast", WorkBead: "gt-abc"}}, "gt-abc", func(t *testing.T, town string) {
			outboxPollRawRecord(t, town, "sbx-broken", "{not json\n")
		}, []string{"toast"}, false},
		{"missing directory", nil, "gt-abc", nil, nil, false},
		{"a file where the directory should be", nil, "gt-abc", func(t *testing.T, town string) {
			if err := os.MkdirAll(filepath.Dir(session.SandboxRegistryDir(town)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(session.SandboxRegistryDir(town), []byte("not a directory\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			for _, rec := range tc.recs {
				if err := session.WriteSandboxRecord(town, rec); err != nil {
					t.Fatal(err)
				}
			}
			if tc.setup != nil {
				tc.setup(t, town)
			}
			got, err := sandboxSeatsOfBead(town, "gastown", tc.bead)
			if (err != nil) != tc.wantErr || !slices.Equal(got, tc.want) {
				t.Errorf("seats of bead %q = %q, %v; want %q, error %t", tc.bead, got, err, tc.want, tc.wantErr)
			}
		})
	}
}
