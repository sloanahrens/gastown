package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/taskfile"
)

// seatTownWithRig returns a worktree inside a file-mode seat whose sandbox town
// holds the seat's rig, gastown. settings is the rig's settings/config.json and
// "" writes no file; dir makes settings/config.json a directory, which cannot
// be read as a file.
func seatTownWithRig(t *testing.T, settings string, dir bool) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, seatTaskPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, seatTaskPath, taskfile.ModeFile), []byte(taskfile.ModeFiles+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(root, seatTownDir, "work")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	rigSettings := filepath.Join(root, seatTownDir, "gastown", "settings", "config.json")
	if err := os.MkdirAll(filepath.Dir(rigSettings), 0o755); err != nil {
		t.Fatal(err)
	}
	var err error
	switch {
	case dir:
		err = os.Mkdir(rigSettings, 0o755)
	case settings != "":
		err = os.WriteFile(rigSettings, []byte(settings), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return worktree
}

// TestSeatPresubmitCommand: a seat reads its pre-submit command from its own
// rig settings. A seat whose settings name none, or have no file, gets "". A
// cwd outside any seat gets "" with no error, and a settings file that cannot
// be read or decoded is an error naming it.
func TestSeatPresubmitCommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		settings string // the rig's settings/config.json; "" writes none
		dir      bool   // settings/config.json is a directory
		outside  bool   // cwd is not inside a seat
		want     string
		wantErr  string // a substring the error names
	}{
		{name: "the seat's settings carry the command", settings: `{"merge_queue":{"seat_presubmit_command":"make presubmit"}}`, want: "make presubmit"},
		{name: "merge_queue with no such key gives the empty command", settings: `{"merge_queue":{"test_command":"make test"}}`},
		{name: "no settings file gives the empty command"},
		{name: "a cwd outside a seat gives the empty command", outside: true},
		{name: "a settings file that is not JSON is named", settings: "{not json", wantErr: filepath.Join("settings", "config.json")},
		{name: "an unreadable settings file is named", dir: true, wantErr: filepath.Join("settings", "config.json")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cwd := t.TempDir()
			if !tc.outside {
				cwd = seatTownWithRig(t, tc.settings, tc.dir)
			}
			got, err := seatPresubmitCommand(cwd)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("seatPresubmitCommand: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("seatPresubmitCommand error = %v, want one naming %q", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("seatPresubmitCommand = %q, want %q", got, tc.want)
			}
		})
	}
}
