package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// liveFlagsParts is the fixture pieces 2 to 8 return, one value per field.
func liveFlagsParts() liveParts {
	return liveParts{
		tracker:             liveTrackerFlags{tracker: true, trackerDSNSecret: "tracker-dsn", trackerBackup: true, trackerBackupImage: "dump:1"},
		dashboard:           liveDashboardFlags{dashboard: true, dashboardCPURequest: "100m", dashboardMemoryRequest: "512Mi", bdGatewayURL: "http://bd.example"},
		sizes:               liveSizes{cpu: "4", cpuRequest: "2", memory: "8Gi", hostGateway: "192.168.64.1", forgeHost: "forge.example"},
		hostPaths:           liveHostPaths{doltBackup: k8sdaemon.DoltBackupPath, townStateBackup: "/t", cloudReports: "/r", cloudReleases: "/l"},
		relays:              liveRelays{proxyImage: "proxy@sha256:1", gatewayProxyCPU: "1", registryProxyCPU: "1", polecatImage: "polecat@sha256:2"},
		peopleEaterImage:    "pe@sha256:3",
		mountedSecrets:      []string{"hm-config"},
		mountedSecretsGiven: true,
		gateway:             liveGatewayFlags{bdGatewayReplicas: 2, bdGatewayCPURequest: "1", bdGatewayMemoryRequest: "2Gi", bdGatewayMemoryLimit: "8Gi", bdGatewayGoMemLimit: "7GiB", bdGatewayChildMemoryLimit: "512MiB", bdGatewayMaxConcurrent: 8, bdGatewayHeapProfileBytes: 4096, bdGatewayTokenSecret: "bd-tokens", bdGatewayDoltCredentialSecret: "dolt-creds", bdGatewayReservedActorsSecret: "reserved-actors", bdGatewayDoltSQLCredentialSecret: "dolt-sql-cred", bdGatewayRequireDoltSQLCredential: true, daemonBdGatewayURL: "http://gw.example"},
	}
}

// liveFlagsWant is the flags the fixture parts must assemble into: every field
// written out from the fixture values and the fixed values of the Goal, so a
// dropped join or a wrong fixed value differs from this literal.
func liveFlagsWant(configDir, openShellConfigDir string) clusterRenderFlags {
	return clusterRenderFlags{
		dir:                               "",
		out:                               "",
		namespace:                         "",
		rehearsal:                         false,
		cpu:                               "4",
		cpuRequest:                        "2",
		memory:                            "8Gi",
		hostGateway:                       "192.168.64.1",
		confirmStopped:                    true,
		withHelper:                        false,
		proxyImage:                        "proxy@sha256:1",
		gatewayProxyCPU:                   "1",
		registryProxyCPU:                  "1",
		polecatImage:                      "polecat@sha256:2",
		configDir:                         configDir,
		openShellConfigDir:                openShellConfigDir,
		forgeHost:                         "forge.example",
		doltBackupHostPath:                k8sdaemon.DoltBackupPath,
		townStateBackupHostPath:           "/t",
		cloudReportsHostPath:              "/r",
		cloudReleasesHostPath:             "/l",
		mountedSecrets:                    []string{"hm-config"},
		mountedSecretsGiven:               true,
		dashboard:                         true,
		dashboardClaudeDir:                "",
		bdGatewayURL:                      "http://bd.example",
		bdGatewayTokenSecret:              "bd-tokens",
		bdGatewayDoltCredentialSecret:     "dolt-creds",
		bdGatewayReservedActorsSecret:     "reserved-actors",
		bdGatewayDoltSQLCredentialSecret:  "dolt-sql-cred",
		bdGatewayRequireDoltSQLCredential: true,
		bdGatewayMaxConcurrent:            8,
		bdGatewayHeapProfileBytes:         4096,
		bdGatewayCPURequest:               "1",
		bdGatewayMemoryRequest:            "2Gi",
		bdGatewayMemoryLimit:              "8Gi",
		bdGatewayGoMemLimit:               "7GiB",
		bdGatewayChildMemoryLimit:         "512MiB",
		dashboardCPURequest:               "100m",
		dashboardMemoryRequest:            "512Mi",
		daemonClaudeDir:                   "",
		tracker:                           true,
		trackerDSNSecret:                  "tracker-dsn",
		trackerBackup:                     true,
		trackerBackupImage:                "dump:1",
		peopleEaterImage:                  "pe@sha256:3",
		daemonBdGatewayURL:                "http://gw.example",
		daemonBdGatewayURLSet:             true,
		bdGatewayServicePolicyApplied:     true,
		bdGatewayReplicas:                 2,
		includeStatic:                     false,
		cluster:                           clusterControl,
		sbxManifests:                      "",
		sbxChart:                          "",
		sbxValues:                         "",
		helm:                              "",
	}
}

// liveFlagsDiff names every field where got and want differ.
func liveFlagsDiff(t *testing.T, got, want clusterRenderFlags) {
	t.Helper()
	g, w := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := 0; i < g.NumField(); i++ {
		gotText, wantText := fmt.Sprintf("%#v", g.Field(i)), fmt.Sprintf("%#v", w.Field(i))
		if gotText != wantText {
			t.Errorf("%s = %s, want %s", g.Type().Field(i).Name, gotText, wantText)
		}
	}
}

// TestLiveFlagsAssemble holds the assembled flags to the literal the fixture
// parts and the fixed values make, then round-trips that literal through the
// recorded-flags writer and reader; the two rows drive both config-directory
// paths, the XDG home and the ~/.config fallback.
func TestLiveFlagsAssemble(t *testing.T) {
	t.Parallel()
	noHome := func() (string, error) { return "", errors.New("no home") }
	cases := []struct {
		name               string
		getenv             func(string) string
		home               func() (string, error)
		configDir          string
		openShellConfigDir string
	}{
		{"XDG config home", func(key string) string {
			return map[string]string{"XDG_CONFIG_HOME": "/xdg"}[key]
		}, noHome, "/xdg/gt", "/xdg/openshell"},
		{"home fallback", func(string) string { return "" }, func() (string, error) { return "/home/u", nil }, "/home/u/.config/gt", "/home/u/.config/openshell"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := liveFlagsWant(tc.configDir, tc.openShellConfigDir)
			got, err := assembleLiveFlags(liveFlagsParts(), tc.getenv, tc.home)
			if err != nil {
				t.Fatalf("assembleLiveFlags: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				liveFlagsDiff(t, got, want)
			}
			path := filepath.Join(t.TempDir(), "render-flags.json")
			if err := saveRenderFlags(path, want); err != nil {
				t.Fatalf("saveRenderFlags: %v", err)
			}
			loaded, ok, err := loadRenderFlags(path)
			if err != nil || !ok {
				t.Fatalf("loadRenderFlags = ok %t, err %v; want the saved record", ok, err)
			}
			if !reflect.DeepEqual(loaded, want) {
				liveFlagsDiff(t, loaded, want)
			}
		})
	}
}

// TestLiveFlagsAssembleRefusal drives each config-directory read error: the
// first subdirectory's failure and the second's each return the error and the
// zero flags.
func TestLiveFlagsAssembleRefusal(t *testing.T) {
	t.Parallel()
	noXDG := func(string) string { return "" }
	noHome := func() (string, error) { return "", errors.New("no home") }
	// homeThenNoHome answers once, then fails, so only the second config
	// directory read is the one that fails.
	homeThenNoHome := func() func() (string, error) {
		calls := 0
		return func() (string, error) {
			calls++
			if calls == 1 {
				return "/home/u", nil
			}
			return "", errors.New("no home")
		}
	}()
	cases := []struct {
		name    string
		home    func() (string, error)
		wantSub string
	}{
		{"first config dir", noHome, ".config/gt"},
		{"second config dir", homeThenNoHome, ".config/openshell"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := assembleLiveFlags(liveFlagsParts(), noXDG, tc.home)
			if err == nil {
				t.Fatalf("assembleLiveFlags = %#v, nil; want the config-directory error", got)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error = %q, want it to name %q", err, tc.wantSub)
			}
			if !reflect.DeepEqual(got, clusterRenderFlags{}) {
				t.Errorf("flags = %#v, want the zero value", got)
			}
		})
	}
}

// liveFlagsSecret is a value a refusal row puts in a flag validate prints; the
// error must not carry it, since it stands for a value read from a Deployment.
const liveFlagsSecret = "SECRET-IMAGE-VALUE"

// TestLiveFlagsGatewayMemoryFromDeployment drives a gateway Deployment fixture
// through liveGateway and assembleLiveFlags: the memory request, limit,
// GOMEMLIMIT and --child-memory-limit reach clusterRenderFlags, and a gateway
// without the child limit assembles it empty.
func TestLiveFlagsGatewayMemoryFromDeployment(t *testing.T) {
	t.Parallel()
	daemonObj := liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`)
	xdg := func(key string) string { return map[string]string{"XDG_CONFIG_HOME": "/xdg"}[key] }
	noHome := func() (string, error) { return "", errors.New("no home") }
	cases := []struct {
		name, command, resources, extra, wantRequest, wantLimit, wantGoMemLimit, wantChild string
	}{
		{name: "the three values reach the render flags", command: `["bdgw","serve","--max-concurrent","32"]`, resources: `{"requests":{"memory":"2Gi"},"limits":{"memory":"8Gi"}}`, extra: `,"env":[{"name":"GOMEMLIMIT","value":"7GiB"}]`, wantRequest: "2Gi", wantLimit: "8Gi", wantGoMemLimit: "7GiB"},
		{name: "the child limit reaches the assembled flags", command: `["bdgw","serve","--max-concurrent","32","--child-memory-limit","512MiB"]`, resources: `{"requests":{"memory":"2Gi"},"limits":{"memory":"8Gi"}}`, extra: `,"env":[{"name":"GOMEMLIMIT","value":"7GiB"}]`, wantRequest: "2Gi", wantLimit: "8Gi", wantGoMemLimit: "7GiB", wantChild: "512MiB"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			live := `{"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"` + k8sdaemon.BdGatewayName + `","command":` + tc.command + tc.extra + `,"resources":` + tc.resources + `}],"volumes":[{"name":"` + liveBdGatewayTokenSecretVolume + `","secret":{"secretName":"` + defaultBdGatewayTokenSecret + `"}}]}}}}`
			gatewayFlags, err := liveGateway(liveDecoded(t, live), daemonObj, "gt")
			if err != nil {
				t.Fatalf("liveGateway() error = %v, want none", err)
			}
			parts := liveFlagsParts()
			parts.gateway = gatewayFlags
			got, err := assembleLiveFlags(parts, xdg, noHome)
			if err != nil {
				t.Fatalf("assembleLiveFlags() error = %v, want none", err)
			}
			if got.bdGatewayMemoryRequest != tc.wantRequest || got.bdGatewayMemoryLimit != tc.wantLimit || got.bdGatewayGoMemLimit != tc.wantGoMemLimit || got.bdGatewayChildMemoryLimit != tc.wantChild {
				t.Errorf("render flags memory = %q, %q, %q; child limit %q; want %q, %q, %q; child limit %q", got.bdGatewayMemoryRequest, got.bdGatewayMemoryLimit, got.bdGatewayGoMemLimit, got.bdGatewayChildMemoryLimit, tc.wantRequest, tc.wantLimit, tc.wantGoMemLimit, tc.wantChild)
			}
		})
	}
}

// TestLiveFlagsAssembleRefusesARecordTheRenderWould drives each refusal. A live
// dashboard with no gateway flags is refused with its own message naming the
// flags; each validate refusal returns errLiveFlagsInvalid. Every row returns the
// zero flags, and its error carries neither the secret value nor the placeholder
// --out.
func TestLiveFlagsAssembleRefusesARecordTheRenderWould(t *testing.T) {
	t.Parallel()
	xdg := func(key string) string { return map[string]string{"XDG_CONFIG_HOME": "/xdg"}[key] }
	noHome := func() (string, error) { return "", errors.New("no home") }
	cases := []struct {
		name    string
		mutate  func(*liveParts)
		wantErr error
		wantSub string
	}{
		{"tracker with no relay image", func(p *liveParts) { p.relays.proxyImage = "" }, errLiveFlagsInvalid, ""},
		{"a flag the render requires", func(p *liveParts) { p.sizes.cpu = "" }, errLiveFlagsInvalid, ""},
		{"a flag whose value validate prints", func(p *liveParts) { p.hostPaths.doltBackup = liveFlagsSecret }, errLiveFlagsInvalid, ""},
		{"dashboard with no gateway", func(p *liveParts) { p.gateway = liveGatewayFlags{} }, nil, "--bd-gateway-replicas"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parts := liveFlagsParts()
			tc.mutate(&parts)
			got, err := assembleLiveFlags(parts, xdg, noHome)
			if err == nil {
				t.Fatalf("assembleLiveFlags = %#v, nil; want the refusal", got)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("error = %q, want %q", err, tc.wantErr)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error = %q, want it to name %q", err, tc.wantSub)
			}
			for _, leak := range []string{liveFlagsSecret, liveFlagsValidateOut} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error = %q, want no %q in it", err, leak)
				}
			}
			if !reflect.DeepEqual(got, clusterRenderFlags{}) {
				t.Errorf("flags = %#v, want the zero value", got)
			}
		})
	}
}
