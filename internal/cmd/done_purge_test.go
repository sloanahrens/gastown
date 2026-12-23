package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestClosedWispDeleteAge verifies the grace period read for
// purgeClosedEphemeralBeads (gt-1q46): default when unconfigured, the
// configured lifecycle.reaper.delete_age when present, and a fallback to
// the default when the configured value can't be parsed as a duration.
func TestClosedWispDeleteAge(t *testing.T) {
	t.Parallel()
	t.Run("no config file", func(t *testing.T) {
		townRoot := t.TempDir()
		if got := closedWispDeleteAge(townRoot); got != defaultClosedWispDeleteAge {
			t.Errorf("closedWispDeleteAge() = %q, want default %q", got, defaultClosedWispDeleteAge)
		}
	})

	t.Run("configured delete_age", func(t *testing.T) {
		townRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
			t.Fatalf("mkdir mayor: %v", err)
		}
		daemonJSON := `{"type":"daemon-patrol-config","version":1,"patrols":{"wisp_reaper":{"enabled":true,"delete_age":"24h"}}}`
		if err := os.WriteFile(filepath.Join(townRoot, "mayor", "daemon.json"), []byte(daemonJSON), 0644); err != nil {
			t.Fatalf("write daemon.json: %v", err)
		}
		if got := closedWispDeleteAge(townRoot); got != "24h" {
			t.Errorf("closedWispDeleteAge() = %q, want %q", got, "24h")
		}
	})

	t.Run("invalid delete_age falls back to default", func(t *testing.T) {
		townRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
			t.Fatalf("mkdir mayor: %v", err)
		}
		daemonJSON := `{"type":"daemon-patrol-config","version":1,"patrols":{"wisp_reaper":{"enabled":true,"delete_age":"not-a-duration"}}}`
		if err := os.WriteFile(filepath.Join(townRoot, "mayor", "daemon.json"), []byte(daemonJSON), 0644); err != nil {
			t.Fatalf("write daemon.json: %v", err)
		}
		if got := closedWispDeleteAge(townRoot); got != defaultClosedWispDeleteAge {
			t.Errorf("closedWispDeleteAge() = %q, want default %q", got, defaultClosedWispDeleteAge)
		}
	})
}

// TestPurgeClosedEphemeralBeadsPassesOlderThan is the regression test for
// gt-1q46: MR beads are ephemeral wisps (label gt:merge-request) that get
// CLOSED with a valuable reason (a supersede or rejection verdict) moments
// before gt done's self-clean nuke runs purgeClosedEphemeralBeads. Without
// an --older-than grace period, that unconditional `bd purge --force`
// deletes the just-closed MR bead outright, destroying the verdict instead
// of merely closing it. This asserts the grace-period flag actually reaches
// the `bd purge` invocation.
func TestPurgeClosedEphemeralBeadsPassesOlderThan(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
		t.Fatalf("mkdir mayor: %v", err)
	}
	daemonJSON := `{"type":"daemon-patrol-config","version":1,"patrols":{"wisp_reaper":{"enabled":true,"delete_age":"48h"}}}`
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "daemon.json"), []byte(daemonJSON), 0644); err != nil {
		t.Fatalf("write daemon.json: %v", err)
	}

	var bd recordingPurger
	purgeClosedEphemeralBeads(&bd, townRoot, townRoot)

	if len(bd.olderThan) != 1 || bd.olderThan[0] != "48h" {
		t.Errorf("purge grace periods = %q, want exactly 48h", bd.olderThan)
	}
}

// recordingPurger records the grace period each purge was asked for.
type recordingPurger struct{ olderThan []string }

func (p *recordingPurger) PurgeClosedEphemeral(olderThan string) (string, error) {
	p.olderThan = append(p.olderThan, olderThan)
	return "0", nil
}

// failingPurger fails every purge, standing in for the Dolt serialization
// conflict a concurrent client's commit produces.
type failingPurger struct{}

func (failingPurger) PurgeClosedEphemeral(string) (string, error) {
	return "", errors.New("serialization failure: concurrent commit")
}

// writeRouteTable writes the route table of the town at townRoot.
func writeRouteTable(t *testing.T, townRoot, routes string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(townRoot, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, ".beads", "routes.jsonl"), []byte(routes), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPurgeClosedEphemeralBeadsTrackerRig: trackerd reaps a tracker rig's
// wisps, and the bdshim has no purge, so that rig's purge is skipped with one
// line. A dolt rig, the town root and a town whose route table cannot be read
// still purge. Each row reads its own buffer through the writer seam.
func TestPurgeClosedEphemeralBeadsTrackerRig(t *testing.T) {
	t.Parallel()
	const skipLine = "Skipping wisp purge: trackerd reaps this rig's wisps hourly\n"
	town := t.TempDir()
	writeRouteTable(t, town, `{"path":"agentlab/mayor/rig","prefix":"al-","backend":"tracker"}`+"\n"+
		`{"path":"gastown/mayor/rig","prefix":"gt-"}`+"\n")
	broken := t.TempDir()
	// A directory where the route file belongs fails the read, not the parse.
	if err := os.MkdirAll(filepath.Join(broken, ".beads", "routes.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		townRoot  string
		dir       string
		wantCalls int
		wantOut   string
	}{
		{"tracker rig is skipped", town, filepath.Join(town, "agentlab"), 0, skipLine},
		{"dolt rig still purges", town, filepath.Join(town, "gastown"), 1, ""},
		{"town root still purges", town, town, 1, ""},
		{"unreadable route table still purges", broken, filepath.Join(broken, "agentlab"), 1, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var bd recordingPurger
			var buf bytes.Buffer
			purgeClosedEphemeralBeadsTo(&buf, &bd, tt.townRoot, tt.dir)
			if len(bd.olderThan) != tt.wantCalls {
				t.Errorf("purge calls = %d, want %d", len(bd.olderThan), tt.wantCalls)
			}
			if got := buf.String(); got != tt.wantOut {
				t.Errorf("output = %q, want %q", got, tt.wantOut)
			}
		})
	}
}

// TestIsTrackerRigDir has one row per branch of isTrackerRigDir. The rows cover
// the relative path from the town root (a directory is a rig only when it lies
// inside the town and names a tracker route) and the route table, which a
// broken table leaves unreadable.
func TestIsTrackerRigDir(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeRouteTable(t, town, `{"path":"agentlab/mayor/rig","prefix":"al-","backend":"tracker"}`+"\n"+
		`{"path":"gastown/mayor/rig","prefix":"gt-"}`+"\n")
	broken := t.TempDir()
	if err := os.MkdirAll(filepath.Join(broken, ".beads", "routes.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()

	tests := []struct {
		name     string
		townRoot string
		dir      string
		want     bool
	}{
		{"tracker rig dir", town, filepath.Join(town, "agentlab"), true},
		{"dir nested under a tracker rig", town, filepath.Join(town, "agentlab", "mayor", "rig"), true},
		{"dolt rig dir", town, filepath.Join(town, "gastown"), false},
		{"town root", town, town, false},
		{"parent of the town root", town, filepath.Dir(town), false},
		{"dir outside the town", town, filepath.Join(outside, "agentlab"), false},
		{"sibling sharing a name prefix", town, filepath.Join(town, "agentlab2"), false},
		{"relative town root with absolute dir", "town", filepath.Join(town, "agentlab"), false},
		{"unreadable route table", broken, filepath.Join(broken, "agentlab"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isTrackerRigDir(tt.townRoot, tt.dir); got != tt.want {
				t.Errorf("isTrackerRigDir(%q, %q) = %v, want %v", tt.townRoot, tt.dir, got, tt.want)
			}
		})
	}
}
