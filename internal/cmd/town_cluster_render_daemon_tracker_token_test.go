package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestClusterRenderDaemonTrackerToken holds --daemon-tracker-token-secret: a live render
// with --tracker sets Values from the trimmed flag, and a refused flag writes nothing.
func TestClusterRenderDaemonTrackerToken(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, secret, want, refused      string
		tracker, noTrackerURL, rehearsal bool
	}{
		{name: "the flag sets the daemon tracker token Secret", secret: " my-daemon-token ", want: "my-daemon-token", tracker: true},
		{name: "no flag leaves the daemon tracker token Secret empty", tracker: true},
		{name: "a rehearsal refuses the flag", secret: "my-daemon-token", refused: "is for a live render", rehearsal: true},
		{name: "no tracker refuses the flag", secret: "my-daemon-token", refused: "needs --tracker"},
		{name: "no daemon tracker URL refuses the flag", secret: "my-daemon-token", refused: "is set with --no-daemon-tracker-url", tracker: true, noTrackerURL: true},
		{name: "a blank flag is refused", secret: "  ", refused: "is empty", tracker: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := clusterRenderFixture(t)
			if tc.tracker {
				f.tracker = true
				f.trackerDSNSecret = "gt-trackerd-dsn"
				f.proxyImage = clusterRenderDaemonDigest
			}
			f.noDaemonTrackerURL = tc.noTrackerURL
			if tc.rehearsal {
				f.rehearsal, f.forgeHost, f.confirmStopped = true, "", false
			}
			f.daemonTrackerTokenSecret = tc.secret
			var out bytes.Buffer
			if tc.refused != "" {
				requireErrorNames(t, runClusterRender(clusterRenderTestDeps(t, &out), f), "--daemon-tracker-token-secret", tc.refused)
				if got := outState(f.out); got != "absent" {
					t.Errorf("the refused render left %s: %s", f.out, got)
				}
				return
			}
			town := clusterRenderTestTown(t)
			v, _, _, err := clusterRenderValues(clusterRenderDepsAt(t, town, &out), f, func() (string, error) { return town, nil })
			if err != nil {
				t.Fatalf("clusterRenderValues: %v", err)
			}
			if v.DaemonTrackerTokenSecret != tc.want {
				t.Errorf("Values.DaemonTrackerTokenSecret = %q, want %q", v.DaemonTrackerTokenSecret, tc.want)
			}
		})
	}
}

// TestClusterRenderDaemonTrackerTokenReplay holds the recorded daemon tracker token: a
// record replays it when the flag is not named, a named flag wins, and a record
// without the key loads it empty.
func TestClusterRenderDaemonTrackerTokenReplay(t *testing.T) {
	t.Parallel()
	recorded := renderFlagsFixture()
	recorded.daemonTrackerTokenSecret = "my-daemon-token"
	path := filepath.Join(t.TempDir(), "render-flags.json")
	if err := saveRenderFlags(path, recorded); err != nil {
		t.Fatalf("saveRenderFlags: %v", err)
	}
	rec, ok, err := loadRenderFlags(path)
	if err != nil || !ok {
		t.Fatalf("loadRenderFlags = (%t, %v), want the saved record", ok, err)
	}
	replay, err := clusterRenderFlags{}.withRecorded(rec, func(string) bool { return false })
	if err != nil || replay.daemonTrackerTokenSecret != "my-daemon-token" {
		t.Errorf("replay with no flag named = %q (%v), want the recorded %q", replay.daemonTrackerTokenSecret, err, "my-daemon-token")
	}
	named, err := clusterRenderFlags{daemonTrackerTokenSecret: "typed-token"}.withRecorded(rec, func(flag string) bool { return flag == "daemon-tracker-token-secret" })
	if err != nil || named.daemonTrackerTokenSecret != "typed-token" {
		t.Errorf("replay with the flag named = %q (%v), want the flag's %q", named.daemonTrackerTokenSecret, err, "typed-token")
	}
	if err := os.WriteFile(path, []byte(`{"dir": "/repo/gastown", "out": "/repo/manifests"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, ok, err := loadRenderFlags(path)
	if err != nil || !ok || loaded.daemonTrackerTokenSecret != "" {
		t.Errorf("a record with no daemon tracker token key = %q (ok %t, %v), want empty", loaded.daemonTrackerTokenSecret, ok, err)
	}
}
