package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// seatWith returns a seat root whose outbox holds what place puts at
// result.json; a nil place leaves the outbox empty.
func seatWith(place func(t *testing.T, path string)) func(t *testing.T) string {
	return func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		dir := filepath.Join(root, outbox.Dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if place != nil {
			place(t, filepath.Join(dir, outbox.ResultFile))
		}
		return root
	}
}

// file puts content at result.json.
func file(content string) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// mkdirAt puts a directory where result.json would be.
func mkdirAt(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxFileSeatNotSubmitted(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		root func(t *testing.T) string
		head string
		// wantReason is a substring of the refusal reason; "" says the seat
		// counts as submitted.
		wantReason string
	}{
		{
			name: "submitted at the worktree head",
			root: seatWith(file(`{"status":"done","submission":{"head":"abc123"}}`)),
			head: "abc123",
		},
		{
			// The submission head is empty too: an empty head must not match it.
			name:       "empty worktree head",
			root:       seatWith(file(`{"status":"done","submission":{"head":""}}`)),
			wantReason: "the worktree head is empty",
		},
		{
			name:       "reader refuses",
			root:       seatWith(nil),
			head:       "abc123",
			wantReason: "result.json is absent",
		},
		{
			name:       "status deferred",
			root:       seatWith(file(`{"status":"deferred","submission":{"head":"abc123"}}`)),
			head:       "abc123",
			wantReason: `status is "deferred", not done`,
		},
		{
			name:       "no submission",
			root:       seatWith(file(`{"status":"done"}`)),
			head:       "abc123",
			wantReason: "no submission head",
		},
		{
			name:       "empty submission head",
			root:       seatWith(file(`{"status":"done","submission":{"head":""}}`)),
			head:       "abc123",
			wantReason: "no submission head",
		},
		{
			name:       "different submission head",
			root:       seatWith(file(`{"status":"done","submission":{"head":"def456"}}`)),
			head:       "abc123",
			wantReason: `submission head "def456" is not the worktree head "abc123"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reason := sandboxFileSeatNotSubmitted(tc.root(t), tc.head)
			if tc.wantReason == "" {
				if reason != "" {
					t.Fatalf("reason = %q, want none", reason)
				}
				return
			}
			if !strings.Contains(reason, tc.wantReason) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tc.wantReason)
			}
		})
	}
}

func TestSandboxSessionEndFileSeatSubmitted(t *testing.T) {
	t.Parallel()
	seamErr := errors.New("seam failed")
	cases := []struct {
		name string
		// fileSeat is the fake seam; t builds any seat root it answers.
		fileSeat   func(t *testing.T) (string, string, error)
		wantHead   string
		wantSubmit bool
	}{
		{
			name: "submitted at the head",
			fileSeat: func(t *testing.T) (string, string, error) {
				return seatWith(file(`{"status":"done","submission":{"head":"abc123"}}`))(t), "abc123", nil
			},
			wantHead:   "abc123",
			wantSubmit: true,
		},
		{
			name: "different submission head",
			fileSeat: func(t *testing.T) (string, string, error) {
				return seatWith(file(`{"status":"done","submission":{"head":"def456"}}`))(t), "abc123", nil
			},
		},
		{
			// A root of "" is no file-mode seat. This row does not discriminate
			// the root guard, which is defense in depth (see its comment in
			// fileSeatSubmitted); it pins the empty-root answer as the amended
			// acceptance says, not that the guard is what produces it.
			name: "no file-mode seat",
			fileSeat: func(*testing.T) (string, string, error) {
				return "", "", nil
			},
		},
		{
			// A valid submitted seat root comes back with an error: without the
			// error refusal the answer would be the head and true.
			name: "seam error",
			fileSeat: func(t *testing.T) (string, string, error) {
				return seatWith(file(`{"status":"done","submission":{"head":"abc123"}}`))(t), "abc123", seamErr
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := sandboxSessionEnd{fileSeat: func() (string, string, error) { return tc.fileSeat(t) }}
			head, submitted := e.fileSeatSubmitted()
			if head != tc.wantHead || submitted != tc.wantSubmit {
				t.Errorf("head, submitted = %q, %v; want %q, %v", head, submitted, tc.wantHead, tc.wantSubmit)
			}
		})
	}
}

func TestReadFileSeatResult(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		root   func(t *testing.T) string
		status string
		head   string
		// wantReason is a substring of the refusal reason; "" for a valid result.
		wantReason string
	}{
		{
			name:   "submitted result",
			root:   seatWith(file(`{"bead_id":"gt-9krf6w","status":"done","submission":{"head":"0123abcd"}}`)),
			status: "done",
			head:   "0123abcd",
		},
		{
			name:   "result without a submission",
			root:   seatWith(file(`{"bead_id":"gt-9krf6w","status":"deferred"}`)),
			status: "deferred",
		},
		{
			name:       "absent",
			root:       seatWith(nil),
			wantReason: "result.json is absent",
		},
		{
			name:       "directory in place",
			root:       seatWith(mkdirAt),
			wantReason: "not a regular file",
		},
		{
			// The padding keeps the object valid, so without the cap the row
			// would succeed.
			name:       "over 64 KiB",
			root:       seatWith(file(`{"status":"done","pad":"` + strings.Repeat("x", 64<<10) + `"}`)),
			wantReason: "more than the 65536-byte cap",
		},
		{
			name:       "text that is not JSON",
			root:       seatWith(file("status: done\n")),
			wantReason: "does not decode as one JSON object",
		},
		{
			name:       "null",
			root:       seatWith(file("null")),
			wantReason: "is null, not one JSON object",
		},
		{
			name: "seat root is a file",
			root: func(t *testing.T) string {
				t.Helper()
				root := filepath.Join(t.TempDir(), "seat")
				if err := os.WriteFile(root, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				return root
			},
			wantReason: "not a directory",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, head, reason := readFileSeatResult(tc.root(t))
			if tc.wantReason == "" {
				if reason != "" {
					t.Fatalf("reason = %q, want none", reason)
				}
				if status != tc.status || head != tc.head {
					t.Errorf("status, head = %q, %q; want %q, %q", status, head, tc.status, tc.head)
				}
				return
			}
			if !strings.Contains(reason, tc.wantReason) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tc.wantReason)
			}
			if status != "" || head != "" {
				t.Errorf("refused result returned status %q and head %q, want none", status, head)
			}
		})
	}
}

// fileSeat returns a temp root holding marker at .gt/task/MODE and dir, the
// working directory under its sandbox town root; markerDir puts a directory at
// the marker path instead, and an empty marker writes none.
func fileSeat(t *testing.T, marker string, markerDir bool) (root, dir string) {
	t.Helper()
	root = t.TempDir()
	taskDir := filepath.Join(root, taskfile.SeatTaskDir)
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(taskDir, taskfile.ModeFile)
	switch {
	case markerDir:
		if err := os.Mkdir(markerPath, 0o755); err != nil {
			t.Fatal(err)
		}
	case marker != "":
		if err := os.WriteFile(markerPath, []byte(marker), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir = filepath.Join(root, taskfile.SeatTownDir, "work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return root, dir
}

func TestFileSeatFrom(t *testing.T) {
	t.Parallel()
	getwdErr, headErr := errors.New("getwd failed"), errors.New("head failed")
	seat := func(marker string, markerDir bool) func(*testing.T) (string, string) {
		return func(t *testing.T) (string, string) { return fileSeat(t, marker, markerDir) }
	}
	cases := []struct {
		name       string
		setup      func(*testing.T) (string, string)
		getwd      error
		headOf     error
		wantSeat   bool
		wantHead   string
		wantErr    error
		wantErrSub string
		wantCalls  int
	}{
		{"seat root with a head", seat(taskfile.ModeFiles, false), nil, nil, true, "abc123", nil, "", 1},
		{"getwd error", seat(taskfile.ModeFiles, false), getwdErr, nil, false, "", getwdErr, "", 0},
		{"unreadable marker", seat("", true), nil, nil, false, "", nil, "cannot be read", 0},
		// The walk reaches the filesystem root: no marker may sit above the temp dir.
		{"no file-mode seat", seat("", false), nil, nil, false, "", nil, "", 0},
		{"headOf error", seat(taskfile.ModeFiles, false), nil, headErr, true, "abc123", headErr, "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, dir := tc.setup(t)
			var calls int
			getwd := func() (string, error) {
				if tc.getwd != nil {
					return "", tc.getwd
				}
				return dir, nil
			}
			headOf := func(string) (string, error) {
				calls++
				return "abc123", tc.headOf
			}
			gotRoot, gotHead, err := fileSeatFrom(getwd, headOf)
			wantRoot := ""
			if tc.wantSeat {
				wantRoot = root
			}
			if gotRoot != wantRoot || gotHead != tc.wantHead {
				t.Errorf("root, head = %q, %q; want %q, %q", gotRoot, gotHead, wantRoot, tc.wantHead)
			}
			if calls != tc.wantCalls {
				t.Errorf("headOf called %d times, want %d", calls, tc.wantCalls)
			}
			switch {
			case tc.wantErr != nil && !errors.Is(err, tc.wantErr):
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			case tc.wantErrSub != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErrSub)):
				t.Errorf("err = %v, want it to contain %q", err, tc.wantErrSub)
			case tc.wantErr == nil && tc.wantErrSub == "" && err != nil:
				t.Errorf("err = %v, want none", err)
			}
		})
	}
}
