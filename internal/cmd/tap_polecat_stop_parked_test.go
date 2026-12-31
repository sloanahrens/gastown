package cmd

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// parkedFailingReader fails the test if the stop hook reads stdin.
type parkedFailingReader struct{ t *testing.T }

func (r parkedFailingReader) Read([]byte) (int, error) {
	r.t.Error("stdin was read before the file checks passed")
	return 0, io.EOF
}

// parkedSeat returns a seat root whose outbox holds the named files.
func parkedSeat(files ...string) func(t *testing.T) string {
	return func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		dir := filepath.Join(root, outbox.Dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
}

// parkedLoop returns a seat whose outbox holds name as a self-pointing symlink,
// so Stat fails with a loop error: neither present nor absent.
func parkedLoop(name string, files ...string) func(t *testing.T) string {
	return func(t *testing.T) string {
		t.Helper()
		root := parkedSeat(files...)(t)
		if err := os.Symlink(name, filepath.Join(root, outbox.Dir, name)); err != nil {
			t.Fatal(err)
		}
		return root
	}
}

func TestParkedSeatStop(t *testing.T) {
	t.Parallel()
	open := session.BackendOpenShell
	notes := parkedSeat(outbox.NotesFile)
	cases := []struct {
		name    string
		backend string
		seat    func(t *testing.T) string // nil: empty seat root
		seatErr error
		stdin   string
		// stdinFails: the reader fails the test if read.
		stdinFails bool
		block      bool // exit 2 with the message, not nil
	}{
		{name: "notes and no result block", backend: open, seat: notes, stdin: `{}`, block: true},
		{name: "stop_hook_active absent blocks", backend: open, seat: notes, stdin: `{"session_id": "x"}`, block: true},
		{name: "stop_hook_active false blocks", backend: open, seat: notes, stdin: `{"stop_hook_active": false}`, block: true},
		{name: "result.json present", backend: open, seat: parkedSeat(outbox.NotesFile, outbox.ResultFile), stdinFails: true},
		{name: "no notes.md", backend: open, seat: parkedSeat(), stdinFails: true},
		{name: "tmux backend", backend: session.BackendTmux, seat: notes, stdinFails: true},
		{name: "host session, no backend", backend: "", seat: notes, stdinFails: true},
		{name: "empty seat root", backend: open, stdinFails: true},
		{name: "seat-root error", backend: open, seat: notes, seatErr: errors.New("marker unreadable"), stdinFails: true},
		{name: "stop_hook_active true", backend: open, seat: notes, stdin: `{"stop_hook_active": true}`},
		{name: "stdin not json", backend: open, seat: notes, stdin: `not json`},
		{name: "stdin null", backend: open, seat: notes, stdin: `null`},
		{name: "stop_hook_active not a bool", backend: open, seat: notes, stdin: `{"stop_hook_active": "true"}`},
		{name: "outbox is a regular file", backend: open, seat: func(t *testing.T) string {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Dir(filepath.Join(root, outbox.Dir)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, outbox.Dir), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			return root
		}, stdinFails: true},
		{name: "notes.md stat cannot say", backend: open, seat: parkedLoop(outbox.NotesFile), stdinFails: true},
		{name: "result.json stat cannot say", backend: open, seat: parkedLoop(outbox.ResultFile, outbox.NotesFile), stdinFails: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := ""
			if tc.seat != nil {
				root = tc.seat(t)
			}
			getenv := func(key string) string {
				if key != "GT_SESSION_BACKEND" {
					t.Errorf("read %s, want only GT_SESSION_BACKEND", key)
				}
				return tc.backend
			}
			var stdin io.Reader = strings.NewReader(tc.stdin)
			if tc.stdinFails {
				stdin = parkedFailingReader{t}
			}
			var stderr strings.Builder
			err := parkedSeatStop(getenv, func() (string, error) { return root, tc.seatErr }, stdin, &stderr)
			if !tc.block {
				if err != nil || stderr.Len() != 0 {
					t.Errorf("err = %v, stderr = %q; want nil and no output", err, stderr.String())
				}
				return
			}
			if code, ok := IsSilentExit(err); !ok || code != 2 {
				t.Fatalf("err = %v, want SilentExitError code 2", err)
			}
			if got := stderr.String(); got != parkedSeatMessage+"\n" {
				t.Errorf("stderr = %q, want the parked-seat message", got)
			}
		})
	}
}

// TestTapPolecatStopRunEParkedSeat drives the Stop command's RunE through the
// injected env and caller-cwd seams: a files-mode seat parked on notes blocks,
// and a seat root that cannot be resolved lets the stop through.
func TestTapPolecatStopRunEParkedSeat(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"GT_POLECAT":         "nux",
		"GT_SESSION_BACKEND": session.BackendOpenShell,
	}
	getenv := func(key string) string { return env[key] }
	seatErr := errors.New("caller directory is gone")
	// parkedSeatTownDir builds a parked files-mode seat (notes, no result) and
	// returns its sandbox town root, the directory the hook is run from.
	parkedSeatTownDir := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		marker := filepath.Join(root, taskfile.SeatTaskDir, taskfile.ModeFile)
		if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, []byte(taskfile.ModeFiles), 0o644); err != nil {
			t.Fatal(err)
		}
		outboxDir := filepath.Join(root, outbox.Dir)
		if err := os.MkdirAll(outboxDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outboxDir, outbox.NotesFile), []byte("question"), 0o644); err != nil {
			t.Fatal(err)
		}
		townDir := filepath.Join(root, taskfile.SeatTownDir)
		if err := os.MkdirAll(townDir, 0o755); err != nil {
			t.Fatal(err)
		}
		return townDir
	}
	cases := []struct {
		name    string
		cwd     func(t *testing.T) func() (string, error)
		wantErr error // non-nil: parkedSeatRootFrom(cwd) returns it and RunE does not block
		block   bool  // silent exit 2 with the message, not nil
	}{
		{
			name: "parked seat blocks",
			cwd: func(t *testing.T) func() (string, error) {
				townDir := parkedSeatTownDir(t)
				return func() (string, error) { return townDir, nil }
			},
			block: true,
		},
		{
			// The same parked seat as the blocking row, with only cwd erroring:
			// reading the directory without checking its error would resolve the
			// seat and block, so this row isolates the error return.
			name: "unresolvable seat root lets the stop through",
			cwd: func(t *testing.T) func() (string, error) {
				townDir := parkedSeatTownDir(t)
				return func() (string, error) { return townDir, seatErr }
			},
			wantErr: seatErr,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cwd := tc.cwd(t)
			if tc.wantErr != nil {
				if got, err := parkedSeatRootFrom(cwd); got != "" || !errors.Is(err, tc.wantErr) {
					t.Fatalf("parkedSeatRootFrom(cwd) = %q, %v; want empty and %v", got, err, tc.wantErr)
				}
			}
			cmd := &cobra.Command{}
			cmd.SetIn(strings.NewReader("{}"))
			var stderr strings.Builder
			cmd.SetErr(&stderr)
			err := tapPolecatStopRunE(getenv, cwd)(cmd, nil)
			if !tc.block {
				if err != nil || stderr.Len() != 0 || cmd.SilenceErrors {
					t.Errorf("err = %v, stderr = %q, SilenceErrors = %v; want nil, no output, false", err, stderr.String(), cmd.SilenceErrors)
				}
				return
			}
			if code, ok := IsSilentExit(err); !ok || code != 2 {
				t.Fatalf("err = %v, want SilentExitError code 2", err)
			}
			if got := stderr.String(); got != parkedSeatMessage+"\n" {
				t.Errorf("stderr = %q, want the parked-seat message", got)
			}
			if !cmd.SilenceErrors {
				t.Error("cmd.SilenceErrors = false, want true")
			}
		})
	}
}
