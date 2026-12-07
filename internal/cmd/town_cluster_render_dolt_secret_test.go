package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestRenderDoltSecret holds --bd-gateway-dolt-credential-secret: a live render
// with a bd image sets Values from the trimmed flag, and a refused flag writes nothing.
func TestRenderDoltSecret(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, secret, want, refused string
		noBdImage, rehearsal        bool
	}{
		{name: "the flag sets the Secret the gateway mounts", secret: " my-dolt-creds ", want: "my-dolt-creds"},
		{name: "no flag leaves the Secret empty"},
		{name: "a rehearsal refuses the flag", secret: "my-dolt-creds", rehearsal: true, refused: "is for a live render"},
		{name: "no bd image refuses the flag", secret: "my-dolt-creds", noBdImage: true, refused: "needs a bd image"},
		{name: "a blank flag is refused", secret: "  ", refused: "is empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := clusterRenderFixture(t)
			if !tc.noBdImage {
				f = withBdImage(t, f)
			}
			if tc.rehearsal {
				f.rehearsal, f.forgeHost, f.confirmStopped = true, "", false
			}
			f.bdGatewayDoltCredentialSecret = tc.secret
			var out bytes.Buffer
			if tc.refused != "" {
				requireErrorNames(t, runClusterRender(clusterRenderTestDeps(t, &out), f), "--bd-gateway-dolt-credential-secret", tc.refused)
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
			if v.BdGatewayDoltCredentialSecret != tc.want {
				t.Errorf("Values.BdGatewayDoltCredentialSecret = %q, want %q", v.BdGatewayDoltCredentialSecret, tc.want)
			}
		})
	}
}

// TestRenderDoltSecretReplay holds the recorded Dolt Secret: a record replays it
// when the flag is not named, and a record without the key loads it empty.
func TestRenderDoltSecretReplay(t *testing.T) {
	t.Parallel()
	recorded := renderFlagsFixture()
	recorded.bdGatewayDoltCredentialSecret = "my-dolt-creds"
	path := filepath.Join(t.TempDir(), "render-flags.json")
	if err := saveRenderFlags(path, recorded); err != nil {
		t.Fatalf("saveRenderFlags: %v", err)
	}
	rec, ok, err := loadRenderFlags(path)
	if err != nil || !ok {
		t.Fatalf("loadRenderFlags = (%t, %v), want the saved record", ok, err)
	}
	replay, err := clusterRenderFlags{}.withRecorded(rec, func(string) bool { return false })
	if err != nil || replay.bdGatewayDoltCredentialSecret != "my-dolt-creds" {
		t.Errorf("replay with no flag named = %q (%v), want the recorded %q", replay.bdGatewayDoltCredentialSecret, err, "my-dolt-creds")
	}
	if err := os.WriteFile(path, []byte(`{"dir": "/repo/gastown", "out": "/repo/manifests"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, ok, err := loadRenderFlags(path)
	if err != nil || !ok || loaded.bdGatewayDoltCredentialSecret != "" {
		t.Errorf("a record with no Dolt key = %q (ok %t, %v), want empty", loaded.bdGatewayDoltCredentialSecret, ok, err)
	}
}
