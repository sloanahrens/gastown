package beads

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRigOnTracker: a rig is on the tracker when its route names that backend,
// off it when the route names another or the table names no such rig, and a
// table that cannot be read is an error rather than a rig with nothing to
// revoke.
func TestRigOnTracker(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	beadsDir := filepath.Join(town, ".beads")
	if err := os.MkdirAll(beadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	table := `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"tracker"}
{"prefix":"bd-","path":"beads/mayor/rig"}
{"prefix":"dl-","path":"dolt/mayor/rig","backend":"dolt"}
`
	if err := os.WriteFile(filepath.Join(beadsDir, RoutesFileName), []byte(table), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		rig  string
		want bool
	}{
		{"a tracker rig", "gastown", true},
		{"a rig whose route names no backend", "beads", false},
		{"a rig whose route names dolt", "dolt", false},
		{"a rig the table does not name", "other", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RigOnTracker(town, tt.rig)
			if err != nil {
				t.Fatalf("RigOnTracker(%q) error = %v", tt.rig, err)
			}
			if got != tt.want {
				t.Errorf("RigOnTracker(%q) = %v, want %v", tt.rig, got, tt.want)
			}
		})
	}

	// A town with no route table names no tracker rig.
	if got, err := RigOnTracker(t.TempDir(), "gastown"); err != nil || got {
		t.Errorf("RigOnTracker with no route table = %v, %v; want false, nil", got, err)
	}

	// An empty rig name names no rig, even on a tracker route whose path has an empty first segment.
	emptyPath := t.TempDir()
	if err := os.MkdirAll(filepath.Join(emptyPath, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	emptyRoute := `{"prefix":"x-","path":"/mayor/rig","backend":"tracker"}` + "\n"
	if err := os.WriteFile(filepath.Join(emptyPath, ".beads", RoutesFileName), []byte(emptyRoute), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := RigOnTracker(emptyPath, ""); err != nil || got {
		t.Errorf("RigOnTracker(\"\") = %v, %v; want false, nil", got, err)
	}

	// A town with no root names no rig, and reads no table.
	if got, err := RigOnTracker("", "gastown"); err != nil || got {
		t.Errorf("RigOnTracker with no town root = %v, %v; want false, nil", got, err)
	}

	// A backend that is neither dolt nor tracker is an error naming it, and that
	// holds when another route of the same rig is on the tracker: the rig's
	// other routes are checked too, so the unknown one cannot be skipped.
	unknown := t.TempDir()
	if err := os.MkdirAll(filepath.Join(unknown, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	unknownTable := `{"prefix":"zz-","path":"zebra/mayor/rig","backend":"sqlite"}
{"prefix":"zy-","path":"zebra/mayor/other","backend":"tracker"}
`
	if err := os.WriteFile(filepath.Join(unknown, ".beads", RoutesFileName), []byte(unknownTable), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Run("an unknown backend is an error naming it", func(t *testing.T) {
		t.Parallel()
		got, err := RigOnTracker(unknown, "zebra")
		if err == nil || !strings.Contains(err.Error(), `"sqlite"`) {
			t.Errorf("RigOnTracker(\"zebra\") = %v, %v; want an error naming \"sqlite\"", got, err)
		}
	})

	// routes.jsonl that is a directory cannot be read.
	if err := os.RemoveAll(filepath.Join(beadsDir, RoutesFileName)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(beadsDir, RoutesFileName), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := RigOnTracker(town, "gastown"); err == nil {
		t.Error("RigOnTracker read an unreadable route table as a rig off the tracker")
	}
}
