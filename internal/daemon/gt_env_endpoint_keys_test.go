package daemon

import (
	"slices"
	"testing"
)

// TestDoltEndpointKeys pins which variables name a Dolt endpoint. The gateway
// variables are absent from doltEndpointKeys on purpose: a daemon environment
// that names only a gateway must not count as naming a Dolt endpoint, or
// pluginChildEnv skips the town's endpoint resolution (gt-vhhqzk).
func TestDoltEndpointKeys(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"BD_GATEWAY_URL", "BD_GATEWAY_TOKEN_FILE"} {
		if slices.Contains(doltEndpointKeys, key) {
			t.Errorf("doltEndpointKeys holds the gateway variable %s", key)
		}
	}
	for _, tc := range []struct {
		name string
		env  []string
		want bool
	}{
		{
			name: "gateway URL and token file only",
			env:  []string{"BD_GATEWAY_URL=https://gw.example", "BD_GATEWAY_TOKEN_FILE=/run/tok"},
			want: false,
		},
		{
			name: "gateway URL only",
			env:  []string{"BD_GATEWAY_URL=https://gw.example"},
			want: false,
		},
		{
			name: "no variables",
			env:  nil,
			want: false,
		},
		{
			name: "server host set",
			env:  []string{"BEADS_DOLT_SERVER_HOST=dolt.internal"},
			want: true,
		},
		{
			name: "server port set",
			env:  []string{"BEADS_DOLT_SERVER_PORT=3307"},
			want: true,
		},
		{
			name: "legacy port set",
			env:  []string{"BEADS_DOLT_PORT=3307"},
			want: true,
		},
		{
			name: "empty server host names no server",
			env:  []string{"BEADS_DOLT_SERVER_HOST="},
			want: false,
		},
		{
			name: "gateway alongside a server host",
			env:  []string{"BD_GATEWAY_URL=https://gw.example", "BEADS_DOLT_SERVER_HOST=dolt.internal"},
			want: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := namesDoltEndpoint(tc.env); got != tc.want {
				t.Errorf("namesDoltEndpoint(%q) = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}
