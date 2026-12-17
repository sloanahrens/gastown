package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestClusterRenderTrackerToken holds --bd-gateway-tracker-token-secret: a live render
// with a bd image and --tracker sets Values from the trimmed flag, and a refused
// flag writes nothing.
func TestClusterRenderTrackerToken(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, secret, want, refused   string
		tracker, noBdImage, rehearsal bool
	}{
		{name: "the flag sets the tracker token Secret", secret: " my-tracker-token ", want: "my-tracker-token", tracker: true},
		{name: "no flag leaves the tracker token Secret empty", tracker: true},
		{name: "a rehearsal refuses the flag", secret: "my-tracker-token", refused: "is for a live render", rehearsal: true},
		{name: "no tracker refuses the flag", secret: "my-tracker-token", refused: "needs --tracker"},
		{name: "a blank flag is refused", secret: "  ", refused: "is empty", tracker: true},
		{name: "no bd image refuses the flag", secret: "my-tracker-token", refused: "needs a bd image", tracker: true, noBdImage: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := clusterRenderFixture(t)
			if !tc.noBdImage {
				f = withBdImage(t, f)
			}
			if tc.tracker {
				f.tracker = true
				f.trackerDSNSecret = "gt-trackerd-dsn"
				f.proxyImage = clusterRenderDaemonDigest
			}
			if tc.rehearsal {
				f.rehearsal, f.forgeHost, f.confirmStopped = true, "", false
			}
			f.bdGatewayTrackerTokenSecret = tc.secret
			var out bytes.Buffer
			if tc.refused != "" {
				requireErrorNames(t, runClusterRender(clusterRenderTestDeps(t, &out), f), "--bd-gateway-tracker-token-secret", tc.refused)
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
			if v.BdGatewayTrackerTokenSecret != tc.want {
				t.Errorf("Values.BdGatewayTrackerTokenSecret = %q, want %q", v.BdGatewayTrackerTokenSecret, tc.want)
			}
		})
	}
}

// TestClusterRenderTrackerTokenReplay holds the recorded tracker token: a record replays
// it when the flag is not named, a named flag wins, and a record without the key
// loads it empty.
func TestClusterRenderTrackerTokenReplay(t *testing.T) {
	t.Parallel()
	recorded := renderFlagsFixture()
	recorded.bdGatewayTrackerTokenSecret = "my-tracker-token"
	path := filepath.Join(t.TempDir(), "render-flags.json")
	if err := saveRenderFlags(path, recorded); err != nil {
		t.Fatalf("saveRenderFlags: %v", err)
	}
	rec, ok, err := loadRenderFlags(path)
	if err != nil || !ok {
		t.Fatalf("loadRenderFlags = (%t, %v), want the saved record", ok, err)
	}
	replay, err := clusterRenderFlags{}.withRecorded(rec, func(string) bool { return false })
	if err != nil || replay.bdGatewayTrackerTokenSecret != "my-tracker-token" {
		t.Errorf("replay with no flag named = %q (%v), want the recorded %q", replay.bdGatewayTrackerTokenSecret, err, "my-tracker-token")
	}
	named, err := clusterRenderFlags{bdGatewayTrackerTokenSecret: "typed-token"}.withRecorded(rec, func(flag string) bool { return flag == "bd-gateway-tracker-token-secret" })
	if err != nil || named.bdGatewayTrackerTokenSecret != "typed-token" {
		t.Errorf("replay with the flag named = %q (%v), want the flag's %q", named.bdGatewayTrackerTokenSecret, err, "typed-token")
	}
	if err := os.WriteFile(path, []byte(`{"dir": "/repo/gastown", "out": "/repo/manifests"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, ok, err := loadRenderFlags(path)
	if err != nil || !ok || loaded.bdGatewayTrackerTokenSecret != "" {
		t.Errorf("a record with no tracker token key = %q (ok %t, %v), want empty", loaded.bdGatewayTrackerTokenSecret, ok, err)
	}
}
