package config

import (
	"slices"
	"testing"
)

// TestDoltEndpointEnvKeys pins the DoltEndpointEnvKeys decision: the list is
// the set a startup boundary unsets and ConfiguredDoltEnv re-fills from the
// town's endpoint, so the bd gateway variables are absent from it and every key
// ConfiguredDoltEnv returns is listed (gt-lvkfjf). The test drives
// configuredDoltEnvFor, the body ConfiguredDoltEnv selects a mode for, in both
// modes: the exported wrapper reads the process environment to choose one, and
// a hermetic test does not touch it.
func TestDoltEndpointEnvKeys(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"BD_GATEWAY_URL", "BD_GATEWAY_TOKEN_FILE"} {
		if slices.Contains(DoltEndpointEnvKeys, key) {
			t.Fatalf("DoltEndpointEnvKeys lists %s, a gateway variable; a startup boundary unsets and re-fills every listed key, so the bd child would receive the endpoint's port in its place", key)
		}
	}

	tests := []struct {
		name       string
		townJSON   string
		configYAML string
		wantKeys   int // keys configuredDoltEnvFor returns; the loop below must see them all
	}{
		{
			name:     "town endpoint names a host and a port",
			townJSON: testTownJSON + `,"dolt":{"host":"127.0.0.1","port":5507}}`,
			wantKeys: 3,
		},
		{
			name:       "config.yaml names a port only",
			configYAML: "listener:\n  port: 5507\n",
			wantKeys:   2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := writeDoltTown(t, tc.townJSON, tc.configYAML)
			for _, inContainer := range []bool{false, true} {
				env := configuredDoltEnvFor(root, inContainer)
				if len(env) != tc.wantKeys {
					t.Fatalf("ConfiguredDoltEnv (inContainer=%v) has %d keys, want %d", inContainer, len(env), tc.wantKeys)
				}
				for key := range env {
					if !slices.Contains(DoltEndpointEnvKeys, key) {
						t.Errorf("ConfiguredDoltEnv returns %s (inContainer=%v), which DoltEndpointEnvKeys does not list; a startup boundary would unset it and never restore it", key, inContainer)
					}
				}
			}
		})
	}
}
