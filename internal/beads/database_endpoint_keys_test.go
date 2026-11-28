package beads

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestEndpointEnvKeys pins the bdEndpointEnvKeys decision: the list is the set
// addResolvedDoltConnectionEnv strips and re-adds, so the gateway variables are
// absent from it and survive every branch it takes (gt-9noolf).
func TestEndpointEnvKeys(t *testing.T) {
	t.Parallel()

	const (
		gatewayURL   = "http://gateway.example:8443"
		gatewayToken = "/run/secrets/bd-gateway-token"
	)
	wantGateway := map[string]string{"BD_GATEWAY_URL": gatewayURL, "BD_GATEWAY_TOKEN_FILE": gatewayToken}
	for key := range wantGateway {
		if slices.Contains(bdEndpointEnvKeys, key) {
			t.Fatalf("bdEndpointEnvKeys lists %s, a gateway variable; the list is the strip set, so a listed gateway variable would be deleted from the child", key)
		}
	}

	// envWith is the handed-in environment: PATH, extra, then the gateway variables.
	envWith := func(extra ...string) []string {
		return append(append([]string{"PATH=/usr/bin"}, extra...), "BD_GATEWAY_URL="+gatewayURL, "BD_GATEWAY_TOKEN_FILE="+gatewayToken)
	}
	tests := []struct {
		name          string
		townDolt      string            // the town.json dolt object; "" writes no town
		env           []string          // the environment addResolvedDoltConnectionEnv is handed
		base          []string          // the caller's inherited environment
		wantEndpoint  map[string]string // endpoint key -> value the result must hold exactly once
		wantAbsent    []string          // endpoint keys the result must not hold
		wantUnchanged bool              // the result must equal env entry for entry
	}{
		{
			name:          "no endpoint named returns env unchanged",
			env:           envWith(),
			base:          []string{"PATH=/usr/bin"},
			wantUnchanged: true,
		},
		{
			name:         "inherited endpoint replaces the stale one and keeps the gateway variables",
			env:          envWith("BEADS_DOLT_SERVER_HOST=10.0.0.9", "BEADS_DOLT_SERVER_PORT=9999", "BEADS_DOLT_PORT=9999"),
			base:         []string{"BEADS_DOLT_SERVER_HOST=127.0.0.5", "BEADS_DOLT_SERVER_PORT=4407"},
			wantEndpoint: map[string]string{"BEADS_DOLT_SERVER_HOST": "127.0.0.5", "BEADS_DOLT_SERVER_PORT": "4407"},
			wantAbsent:   []string{"BEADS_DOLT_PORT"},
		},
		{
			name:         "town endpoint replaces the stale one and keeps the gateway variables",
			townDolt:     `{"host":"127.0.0.1","port":4407}`,
			env:          envWith("BEADS_DOLT_SERVER_HOST=10.0.0.9", "BEADS_DOLT_PORT=9999"),
			base:         []string{"BEADS_DOLT_SERVER_HOST=192.0.2.1"},
			wantEndpoint: map[string]string{"BEADS_DOLT_SERVER_HOST": "127.0.0.1", "BEADS_DOLT_SERVER_PORT": "4407", "BEADS_DOLT_PORT": "4407"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			if tc.townDolt != "" {
				if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
					t.Fatal(err)
				}
				townJSON := `{"type":"town","version":2,"name":"t","created_at":"2026-01-01T00:00:00Z","dolt":` + tc.townDolt + `}`
				if err := os.WriteFile(filepath.Join(townRoot, "mayor", "town.json"), []byte(townJSON), 0644); err != nil {
					t.Fatal(err)
				}
			}
			beadsDir := filepath.Join(townRoot, "rig", ".beads")
			if err := os.MkdirAll(beadsDir, 0755); err != nil {
				t.Fatal(err)
			}

			got := addResolvedDoltConnectionEnv(tc.env, tc.base, beadsDir)
			if tc.wantUnchanged && !slices.Equal(got, tc.env) {
				t.Fatalf("returned %d entries, want the input's %d unchanged", len(got), len(tc.env))
			}
			gotEnv := envMap(got)
			for key, want := range wantGateway {
				if gotEnv[key] != want {
					t.Fatalf("%s = %q, want %q", key, gotEnv[key], want)
				}
			}
			for key, want := range tc.wantEndpoint {
				if gotEnv[key] != want {
					t.Fatalf("%s = %q, want %q", key, gotEnv[key], want)
				}
				if n := countEnvPrefix(got, key+"="); n != 1 {
					t.Fatalf("%s entries = %d, want 1", key, n)
				}
			}
			for _, key := range tc.wantAbsent {
				if n := countEnvPrefix(got, key+"="); n != 0 {
					t.Fatalf("%s entries = %d, want 0", key, n)
				}
			}
		})
	}
}
