package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/outbox"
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
