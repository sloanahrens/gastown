package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestAlertClockLast covers both reads the clock serves: an item stamped
// through this clock, or through a second clock on the same directory, reads
// back its instant; a missing file or a file that does not hold one RFC3339
// line reads as never raised.
func TestAlertClockLast(t *testing.T) {
	t.Parallel()

	const key = "squash-deferral"
	raised := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	stamp := func(t *testing.T, c alertClock) {
		t.Helper()
		if err := c.stamp(key, raised); err != nil {
			t.Fatalf("stamp: %v", err)
		}
	}

	tests := []struct {
		name   string
		setup  func(t *testing.T, c alertClock)
		want   time.Time
		wantOK bool
	}{
		{"a stamp reads back the same instant", stamp, raised, true},
		{"a second clock on the same directory reads the stamp", func(t *testing.T, c alertClock) {
			stamp(t, alertClock{dir: c.dir})
		}, raised, true},
		{"a missing file is never raised", func(t *testing.T, c alertClock) {}, time.Time{}, false},
		{"a file holding garbage is never raised", func(t *testing.T, c alertClock) {
			if err := os.MkdirAll(c.dir, 0o700); err != nil {
				t.Fatalf("creating the clock directory: %v", err)
			}
			if err := os.WriteFile(filepath.Join(c.dir, key), []byte("not a timestamp\n"), 0o600); err != nil {
				t.Fatalf("writing the garbage file: %v", err)
			}
		}, time.Time{}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := alertClock{dir: filepath.Join(t.TempDir(), "alert-clock")}
			tc.setup(t, c)

			got, ok := c.last(key)
			if ok != tc.wantOK {
				t.Fatalf("last(%q) ok = %v (read %v), want %v", key, ok, got, tc.wantOK)
			}
			if ok && !got.Equal(tc.want) {
				t.Errorf("last(%q) = %v, want %v", key, got, tc.want)
			}
		})
	}
}

// TestAlertClockStampFailures drives both refusals stamp has: a directory it
// cannot create and an entry it cannot replace. Each error reaches the caller,
// so a rule cannot believe it recorded a raise the write did not make.
func TestAlertClockStampFailures(t *testing.T) {
	t.Parallel()

	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("writing the blocking file: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "alert-clock")
	if err := os.MkdirAll(filepath.Join(dir, "key"), 0o700); err != nil {
		t.Fatalf("creating the blocking directory: %v", err)
	}

	tests := []struct {
		name string
		dir  string
	}{
		{"a clock under a regular file cannot be created", filepath.Join(blocker, "alert-clock")},
		{"an entry that is a directory cannot be replaced", dir},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := (alertClock{dir: tc.dir}).stamp("key", time.Time{}); err == nil {
				t.Fatalf("stamp %s: got nil, want an error", tc.name)
			}
		})
	}
}

// TestAlertClockStampPermissions pins the modes stamp promises: the clock
// directory is created at 0700 on first use, and the entry is written at 0600,
// so the last-raised state is not readable by another account on the host.
func TestAlertClockStampPermissions(t *testing.T) {
	t.Parallel()

	const key = "backpressure"
	c := alertClock{dir: filepath.Join(t.TempDir(), "alert-clock")}
	if err := c.stamp(key, time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)); err != nil {
		t.Fatalf("stamp: %v", err)
	}

	checks := []struct {
		name string
		path string
		want os.FileMode
	}{
		{"the directory is created 0700", c.dir, 0o700},
		{"the file is written 0600", filepath.Join(c.dir, key), 0o600},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			info, err := os.Stat(tc.path)
			if err != nil {
				t.Fatalf("stat %s: %v", tc.path, err)
			}
			if got := info.Mode().Perm(); got != tc.want {
				t.Errorf("%s mode = %o, want %o", tc.name, got, tc.want)
			}
		})
	}
}

// TestAlertClockRefusesAnUnsafeKey: a key that could name a file outside the
// clock's directory, or no file at all, is refused before anything is written,
// and a refused key reads as never raised even when a valid stamp sits where
// the key would resolve. A colon is a legal file name and is stored under the
// key as given.
func TestAlertClockRefusesAnUnsafeKey(t *testing.T) {
	t.Parallel()

	raised := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	line := raised.Format(time.RFC3339) + "\n"

	tests := []struct {
		name string
		key  string
		// planted is a path under the test's base holding a valid stamp, where
		// a read that follows the key would find one.
		planted string
		// wantFile is the only entry the clock writes; empty means refused.
		wantFile string
	}{
		{"a key with a slash is refused", "squash/defer", "alert-clock/squash/defer", ""},
		{"a key that climbs out of the directory is refused", "../escaped", "escaped", ""},
		{"a key with a backslash is refused", `squash\defer`, `alert-clock/squash\defer`, ""},
		{"the parent directory is refused", "..", "", ""},
		{"the directory itself is refused", ".", "", ""},
		{"an empty key is refused", "", "", ""},
		{"a colon in a per-rig key is stored under that key", "followup-backpressure:gastown", "", "followup-backpressure:gastown"},
		{"a colon in a squash key is stored under that key", "squash-defer:gt", "", "squash-defer:gt"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			dir := filepath.Join(base, "alert-clock")
			c := alertClock{dir: dir}
			if tc.planted != "" {
				p := filepath.Join(base, tc.planted)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatalf("creating the planted directory: %v", err)
				}
				if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
					t.Fatalf("writing the planted stamp: %v", err)
				}
			}

			before := alertClockTree(t, base)
			err := c.stamp(tc.key, raised)
			got, ok := c.last(tc.key)

			if tc.wantFile == "" {
				if err == nil {
					t.Fatalf("stamp(%q) = nil, want an error", tc.key)
				}
				if ok {
					t.Errorf("last(%q) = %v, want never raised", tc.key, got)
				}
				if after := alertClockTree(t, base); !slices.Equal(after, before) {
					t.Errorf("stamp(%q) changed the tree to %v, want %v", tc.key, after, before)
				}
				return
			}

			if err != nil {
				t.Fatalf("stamp(%q): %v", tc.key, err)
			}
			if !ok || !got.Equal(raised) {
				t.Errorf("last(%q) = %v, %v; want %v, true", tc.key, got, ok, raised)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("reading the clock directory: %v", err)
			}
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			if !slices.Equal(names, []string{tc.wantFile}) {
				t.Errorf("clock entries = %v, want only %q", names, tc.wantFile)
			}
		})
	}
}

// TestAlertClockDue covers the once-per-window rule: an item never raised is
// due and stamped; a raise inside the window is not due and leaves the stamp
// alone; a raise a full window after the stamp is due again. A stamp that
// cannot be written still reports due with the write error, so the caller
// raises the item and logs the failure rather than suppressing it.
func TestAlertClockDue(t *testing.T) {
	t.Parallel()

	const (
		key   = "followup-backpressure"
		every = 24 * time.Hour
	)
	raised := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)

	type call struct {
		after   time.Duration // offset from raised
		wantDue bool
		wantErr bool
		// wantStamp is the instant the clock holds after the call; zero means
		// nothing is stamped.
		wantStamp time.Time
	}

	tests := []struct {
		name       string
		unwritable bool
		calls      []call
	}{
		{
			name: "first call is due and stamps, 23 hours later is not due and does not stamp, 24 hours after the stamp is due",
			calls: []call{
				{after: 0, wantDue: true, wantStamp: raised},
				{after: 23 * time.Hour, wantDue: false, wantStamp: raised},
				{after: 24 * time.Hour, wantDue: true, wantStamp: raised.Add(24 * time.Hour)},
			},
		},
		{
			name:       "an unwritable directory is due with the write error and nothing is stamped",
			unwritable: true,
			calls: []call{
				{after: 0, wantDue: true, wantErr: true},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "alert-clock")
			if tc.unwritable {
				// A regular file at the clock's path makes the directory create fail.
				if err := os.WriteFile(dir, []byte("x"), 0o600); err != nil {
					t.Fatalf("writing the blocking file: %v", err)
				}
			}
			c := alertClock{dir: dir}

			for i, step := range tc.calls {
				now := raised.Add(step.after)
				due, err := c.due(key, now, every)
				if due != step.wantDue {
					t.Fatalf("call %d: due(%v) = %v, want %v", i, now, due, step.wantDue)
				}
				if (err != nil) != step.wantErr {
					t.Fatalf("call %d: due(%v) error = %v, want an error: %v", i, now, err, step.wantErr)
				}

				got, ok := c.last(key)
				if step.wantStamp.IsZero() {
					if ok {
						t.Fatalf("call %d: clock holds %v, want nothing stamped", i, got)
					}
					continue
				}
				if !ok || !got.Equal(step.wantStamp) {
					t.Fatalf("call %d: clock holds %v (stamped %v), want %v", i, got, ok, step.wantStamp)
				}
			}
		})
	}
}

// alertClockTree lists every path under root relative to it, so a test can
// tell whether a call created or wrote anything under that root.
func alertClockTree(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}
	return paths
}
