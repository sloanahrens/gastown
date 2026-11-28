package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeClaim puts a claim file on disk with no lock held, the state a spawn
// killed after writing its claim leaves behind.
func writeClaim(t *testing.T, town, session, content string) {
	t.Helper()
	must(t, os.MkdirAll(SandboxRegistryDir(town), 0o755))
	must(t, os.WriteFile(sandboxClaimPath(town, session), []byte(content), 0o600))
}

// TestOpenshellHalfMadeTake: takeDeadClaim takes only a free claim that names
// this session and gateway; a missing, held or foreign claim reports false with
// a nil error, and a bad name or a claim it cannot read or decode is an error.
// Every refused row holds nothing and leaves the claim file and lock as it found
// them (gt-cqa7p9).
func TestOpenshellHalfMadeTake(t *testing.T) {
	t.Parallel()
	const session = "gt-box"
	const gateway = "gw-one"
	cases := []struct {
		name    string
		session string
		setup   func(t *testing.T, town string) (release func())
		taken   bool
		wantErr string
		present bool
		held    bool // setup's own lock is held during the call
		noProbe bool // the lock path cannot be probed for free
	}{
		{name: "free matching claim", setup: func(t *testing.T, town string) func() {
			writeClaim(t, town, session, `{"session":"gt-box","gateway":"gw-one"}`)
			return nil
		}, taken: true, present: true},
		{name: "no claim", setup: func(t *testing.T, town string) func() {
			must(t, os.MkdirAll(SandboxRegistryDir(town), 0o755))
			return nil
		}},
		{name: "held by another writer", setup: func(t *testing.T, town string) func() {
			c, err := writeSandboxClaim(town, session, gateway)
			must(t, err)
			return func() { must(t, c.Unlock()) }
		}, present: true, held: true},
		{name: "another session", setup: func(t *testing.T, town string) func() {
			writeClaim(t, town, session, `{"session":"gt-other","gateway":"gw-one"}`)
			return nil
		}, present: true},
		{name: "another gateway", setup: func(t *testing.T, town string) func() {
			writeClaim(t, town, session, `{"session":"gt-box","gateway":"gw-two"}`)
			return nil
		}, present: true},
		{name: "unreadable claim", setup: func(t *testing.T, town string) func() {
			must(t, os.MkdirAll(sandboxClaimPath(town, session), 0o755))
			return nil
		}, wantErr: "reading the sandbox claim", present: true},
		{name: "undecodable claim", setup: func(t *testing.T, town string) func() {
			writeClaim(t, town, session, "{")
			return nil
		}, wantErr: "decoding the sandbox claim", present: true},
		{name: "registry is a file", setup: func(t *testing.T, town string) func() {
			must(t, os.WriteFile(filepath.Join(town, ".runtime"), nil, 0o600))
			return nil
		}, wantErr: "reading the sandbox claim", noProbe: true},
		{name: "bad session name", session: "../gt-box", wantErr: "bad session name", noProbe: true},
		{name: "lock cannot be opened", setup: func(t *testing.T, town string) func() {
			writeClaim(t, town, session, `{"session":"gt-box","gateway":"gw-one"}`)
			// A lock path that is a symlink to itself fails the open with a link
			// loop on macOS as well as Linux; a directory there fails only on Linux.
			lockPath := sandboxClaimLockPath(town, session)
			must(t, os.Symlink(lockPath, lockPath))
			return nil
		}, wantErr: "locking the sandbox claim", present: true, noProbe: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			name := session
			if tc.session != "" {
				name = tc.session
			}
			release := func() {}
			if tc.setup != nil {
				if r := tc.setup(t, town); r != nil {
					release = r
				}
			}
			c, taken, err := takeDeadClaim(town, name, gateway)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("takeDeadClaim = %v, want an error naming %q", err, tc.wantErr)
				}
				if c != nil || taken {
					t.Fatalf("an errored take = (%v, %v), want no claim and not taken", c, taken)
				}
			} else {
				must(t, err)
				if taken != tc.taken || taken != (c != nil) {
					t.Fatalf("takeDeadClaim = (%v, %v), want taken %v with a claim exactly then", c, taken, tc.taken)
				}
			}
			if _, err := os.Stat(sandboxClaimPath(town, name)); (err == nil) != tc.present {
				t.Fatalf("claim present = %v after the take, want %v (stat: %v)", err == nil, tc.present, err)
			}
			if tc.taken {
				if want := sandboxClaimPath(town, name); c.path != want {
					t.Errorf("claim path = %q, want %q", c.path, want)
				}
				requireSandboxLockHeld(t, town, name)
				must(t, c.Unlock())
			}
			if tc.held {
				requireSandboxLockHeld(t, town, name)
			}
			release()
			if !tc.noProbe {
				requireSandboxLockFree(t, town, name)
			}
		})
	}
}
