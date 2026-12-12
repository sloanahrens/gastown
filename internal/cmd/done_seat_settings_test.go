package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/taskfile"
)

// seatCase describes the sandbox town of a file-mode seat: its rig directories
// and the ways a settings path can fail to be a readable file.
type seatCase struct {
	rigs         map[string]string // rig dir -> its settings/config.json; "" writes no file
	configDir    bool              // gastown's settings/config.json is a directory
	settingsFile bool              // gastown's settings is a regular file
	townFile     bool              // the seat's town path is a regular file
	outsideTown  bool              // cwd sits beside the town, outside the seat's sandbox
	rigConfig    string            // gastown's rig-root config.json; "" writes none
	cwdRig       string            // the rig directory holding cwd; "" is gastown, "." the town root
}

// seatTree stages a file-mode seat and returns its root and a worktree inside
// its sandbox town.
func seatTree(t *testing.T, c seatCase) (root, cwd string) {
	t.Helper()
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, seatTaskPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, seatTaskPath, taskfile.ModeFile), []byte(taskfile.ModeFiles+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c.outsideTown {
		cwd = filepath.Join(root, "work")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		return root, cwd
	}
	town := filepath.Join(root, seatTownDir)
	cwdRig := c.cwdRig
	if cwdRig == "" {
		cwdRig = "gastown"
	}
	if c.townFile {
		if err := os.WriteFile(town, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return root, filepath.Join(town, cwdRig, "work")
	}
	cwd = filepath.Join(town, cwdRig, "work")
	if cwdRig == "." {
		cwd = town
	}
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	for rig, contents := range c.rigs {
		dir := filepath.Join(town, rig)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if contents != "" {
			if err := os.MkdirAll(filepath.Join(dir, "settings"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "settings", "config.json"), []byte(contents), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	rigDir := filepath.Join(town, "gastown")
	if c.configDir {
		if err := os.MkdirAll(filepath.Join(rigDir, "settings", "config.json"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if c.settingsFile {
		if err := os.MkdirAll(rigDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rigDir, "settings"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if c.rigConfig != "" {
		if err := os.MkdirAll(rigDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rigDir, "config.json"), []byte(c.rigConfig), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, cwd
}

// TestSeatPresubmitCommand: a seat reads its pre-submit command from its own
// rig settings. A seat whose settings name none, or have no file, gets "". A
// cwd outside any seat gets "" with no error, and a settings file that cannot
// be read or decoded is an error naming it.
func TestSeatPresubmitCommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		seat    seatCase
		outside bool // cwd is not inside a seat
		want    string
		wantErr string // the path a refusal names, relative to the seat root
	}{
		{
			name: "the seat's settings carry the command",
			seat: seatCase{rigs: map[string]string{"gastown": `{"merge_queue":{"seat_presubmit_command":"make presubmit"}}`}},
			want: "make presubmit",
		},
		{
			name: "merge_queue with no such key gives the empty command",
			seat: seatCase{rigs: map[string]string{"gastown": `{"merge_queue":{"test_command":"make test"}}`}},
		},
		{
			name: "no settings file gives the empty command",
			seat: seatCase{rigs: map[string]string{"gastown": ""}},
		},
		{
			name:    "a cwd outside a seat gives the empty command",
			outside: true,
		},
		{
			name:    "a settings file that is not JSON is named",
			seat:    seatCase{rigs: map[string]string{"gastown": "{not json"}},
			wantErr: filepath.Join(seatTownDir, "gastown", "settings", "config.json"),
		},
		{
			name:    "a settings file that cannot be read is named",
			seat:    seatCase{configDir: true},
			wantErr: filepath.Join(seatTownDir, "gastown", "settings", "config.json"),
		},
		{
			name:    "a settings path that is not a directory is named",
			seat:    seatCase{settingsFile: true},
			wantErr: filepath.Join(seatTownDir, "gastown", "settings", "config.json"),
		},
		{
			name:    "a seat town that is a file is named through the settings path",
			seat:    seatCase{townFile: true},
			wantErr: filepath.Join(seatTownDir, "gastown", "settings", "config.json"),
		},
		{
			name:    "a marker that does not cover cwd is named",
			seat:    seatCase{outsideTown: true},
			wantErr: filepath.Join(seatTaskPath, taskfile.ModeFile),
		},
		{
			name: "the rig holding cwd is read, not an earlier rig by name",
			seat: seatCase{rigs: map[string]string{
				"beads":   `{"merge_queue":{"seat_presubmit_command":"make beads"}}`,
				"gastown": `{"merge_queue":{"seat_presubmit_command":"make presubmit"}}`,
			}},
			want: "make presubmit",
		},
		{
			name: "another rig's command is not the seat's",
			seat: seatCase{rigs: map[string]string{
				"beads":   `{"merge_queue":{"seat_presubmit_command":"make beads"}}`,
				"gastown": `{"merge_queue":{}}`,
			}},
		},
		{
			name: "a cwd in another rig directory reads that rig",
			seat: seatCase{cwdRig: "beads", rigs: map[string]string{
				"beads":   `{"merge_queue":{"seat_presubmit_command":"make beads"}}`,
				"gastown": `{"merge_queue":{"seat_presubmit_command":"make presubmit"}}`,
			}},
			want: "make beads",
		},
		{
			name: "a cwd at the town root gives the empty command",
			seat: seatCase{cwdRig: ".", rigs: map[string]string{"gastown": `{"merge_queue":{"seat_presubmit_command":"make presubmit"}}`}},
		},
		{
			name: "a cwd in a town-level directory gives the empty command",
			seat: seatCase{cwdRig: "mayor", rigs: map[string]string{"mayor": `{"merge_queue":{"seat_presubmit_command":"make mayor"}}`, "gastown": `{"merge_queue":{"seat_presubmit_command":"make presubmit"}}`}},
		},
		{
			name: "a rig-root floor command is not the seat's",
			seat: seatCase{
				rigs:      map[string]string{"gastown": `{"merge_queue":{}}`},
				rigConfig: `{"type":"rig","name":"gastown","merge_queue":{"seat_presubmit_command":"make presubmit"}}`,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cwd := t.TempDir()
			wantErr := tc.wantErr
			if !tc.outside {
				root, seatCwd := seatTree(t, tc.seat)
				cwd = seatCwd
				if wantErr != "" {
					wantErr = filepath.Join(root, wantErr)
				}
			}
			got, err := seatPresubmitCommand(cwd)
			if wantErr == "" && err != nil {
				t.Fatalf("seatPresubmitCommand: %v", err)
			}
			if wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
				t.Fatalf("seatPresubmitCommand error = %v, want one naming %q", err, wantErr)
			}
			if got != tc.want {
				t.Fatalf("seatPresubmitCommand = %q, want %q", got, tc.want)
			}
		})
	}
}
