package cmd

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// liveFlagsParts is the fixture pieces 2 to 8 return, one value per field.
func liveFlagsParts() liveParts {
	return liveParts{
		tracker:             liveTrackerFlags{tracker: true, trackerDSNSecret: "tracker-dsn", trackerBackup: true, trackerBackupImage: "dump:1"},
		dashboard:           liveDashboardFlags{dashboard: true, dashboardCPURequest: "100m", bdGatewayURL: "http://bd.example"},
		sizes:               liveSizes{cpu: "4", cpuRequest: "2", memory: "8Gi", hostGateway: "192.168.64.1", forgeHost: "forge.example"},
		hostPaths:           liveHostPaths{doltBackup: "/d", townStateBackup: "/t", cloudReports: "/r", cloudReleases: "/l"},
		relays:              liveRelays{proxyImage: "proxy@sha256:1", gatewayProxyCPU: "1", registryProxyCPU: "1", polecatImage: "polecat@sha256:2"},
		mountedSecrets:      []string{"hm-config"},
		mountedSecretsGiven: true,
		gateway:             liveGatewayFlags{bdGatewayReplicas: 2, bdGatewayCPURequest: "1", bdGatewayMaxConcurrent: 8, bdGatewayTokenSecret: "bd-tokens", daemonBdGatewayURL: "http://gw.example"},
	}
}

// TestLiveFlagsAssembleRoundTrip holds the assembled flags to the recorded file:
// what saveRenderFlags writes, loadRenderFlags reads back equal, fixed values
// included.
func TestLiveFlagsAssembleRoundTrip(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string { return map[string]string{"XDG_CONFIG_HOME": "/xdg"}[key] }
	noHome := func() (string, error) { return "", errors.New("no home") }
	want, err := assembleLiveFlags(liveFlagsParts(), getenv, noHome)
	if err != nil {
		t.Fatalf("assembleLiveFlags: %v", err)
	}
	path := filepath.Join(t.TempDir(), "render-flags.json")
	if err := saveRenderFlags(path, want); err != nil {
		t.Fatalf("saveRenderFlags: %v", err)
	}
	got, ok, err := loadRenderFlags(path)
	if err != nil || !ok {
		t.Fatalf("loadRenderFlags = ok %t, err %v; want the saved record", ok, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("loaded flags = %+v, want the assembled %+v", got, want)
	}
	if got.configDir != "/xdg/gt" || got.openShellConfigDir != "/xdg/openshell" || !got.daemonBdGatewayURLSet {
		t.Errorf("configDir %q, openShellConfigDir %q, daemonBdGatewayURLSet %t: want /xdg/gt, /xdg/openshell and true", got.configDir, got.openShellConfigDir, got.daemonBdGatewayURLSet)
	}
}

// TestLiveFlagsAssembleRefusesNoConfigDir: with XDG_CONFIG_HOME unset and no
// HOME, the config directory cannot be found, so assembly refuses rather than
// writing a flag set with an empty directory.
func TestLiveFlagsAssembleRefusesNoConfigDir(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		home func() (string, error)
		want string
	}{
		{"no XDG and no HOME", func() (string, error) { return "", errors.New("no home") }, "HOME cannot be found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := assembleLiveFlags(liveFlagsParts(), func(string) string { return "" }, tc.home)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("assembleLiveFlags err = %v, want an error naming %q", err, tc.want)
			}
			if !reflect.DeepEqual(got, clusterRenderFlags{}) {
				t.Errorf("assembleLiveFlags flags = %+v on refusal, want the zero flags", got)
			}
		})
	}
}
