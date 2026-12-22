package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestClusterRenderReservedActors holds --bd-gateway-reserved-actors-secret: a live
// render with a bd image sets Values from the trimmed flag, and no flag leaves it empty.
func TestClusterRenderReservedActors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, secret, want string
	}{
		{name: "the flag sets the Secret the gateway reads its reserved actors from", secret: " my-reserved ", want: "my-reserved"},
		{name: "no flag leaves the Secret empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := withBdImage(t, clusterRenderFixture(t))
			f.bdGatewayReservedActorsSecret = tc.secret
			var out bytes.Buffer
			town := clusterRenderTestTown(t)
			v, _, _, err := clusterRenderValues(clusterRenderDepsAt(t, town, &out), f, func() (string, error) { return town, nil })
			if err != nil {
				t.Fatalf("clusterRenderValues: %v", err)
			}
			if v.BdGatewayReservedActorsSecret != tc.want {
				t.Errorf("Values.BdGatewayReservedActorsSecret = %q, want %q", v.BdGatewayReservedActorsSecret, tc.want)
			}
		})
	}
}

// TestClusterRenderReservedActorsReplay holds the recorded reserved-actors Secret: a
// record replays it when the flag is not named, a named flag wins over it, and a
// record without the key loads it empty.
func TestClusterRenderReservedActorsReplay(t *testing.T) {
	t.Parallel()
	recorded := renderFlagsFixture()
	recorded.bdGatewayReservedActorsSecret = "my-reserved"
	path := filepath.Join(t.TempDir(), "render-flags.json")
	if err := saveRenderFlags(path, recorded); err != nil {
		t.Fatalf("saveRenderFlags: %v", err)
	}
	rec, ok, err := loadRenderFlags(path)
	if err != nil || !ok {
		t.Fatalf("loadRenderFlags = (%t, %v), want the saved record", ok, err)
	}
	replay, err := clusterRenderFlags{}.withRecorded(rec, func(string) bool { return false })
	if err != nil || replay.bdGatewayReservedActorsSecret != "my-reserved" {
		t.Errorf("replay with no flag named = %q (%v), want the recorded %q", replay.bdGatewayReservedActorsSecret, err, "my-reserved")
	}
	named := clusterRenderFlags{bdGatewayReservedActorsSecret: "other-reserved"}
	win, err := named.withRecorded(rec, func(flag string) bool { return flag == "bd-gateway-reserved-actors-secret" })
	if err != nil || win.bdGatewayReservedActorsSecret != "other-reserved" {
		t.Errorf("replay with the flag named = %q (%v), want the named %q", win.bdGatewayReservedActorsSecret, err, "other-reserved")
	}
	if err := os.WriteFile(path, []byte(`{"dir": "/repo/gastown", "out": "/repo/manifests"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, ok, err := loadRenderFlags(path)
	if err != nil || !ok || loaded.bdGatewayReservedActorsSecret != "" {
		t.Errorf("a record with no reserved-actors key = %q (ok %t, %v), want empty", loaded.bdGatewayReservedActorsSecret, ok, err)
	}
}
