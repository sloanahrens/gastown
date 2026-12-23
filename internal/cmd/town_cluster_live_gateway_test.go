package cmd

import (
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// TestLiveGatewayFlags holds liveGateway to the Deployment flags it records, the
// zero flags a nil object answers, and each refusal it makes.
func TestLiveGatewayFlags(t *testing.T) {
	t.Parallel()
	const (
		serve     = `["bdgw","serve","--max-concurrent","32"]`
		cpu       = `{"requests":{"cpu":"750m"}}`
		namespace = "gt"
	)
	// A valid daemon whose in-cluster URL answers empty, so these rows read the Deployment alone.
	daemonObj := liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`)
	deployment := func(replicas, container, volumes string) string {
		return `{"spec":{"replicas":` + replicas + `,"template":{"spec":{"containers":[` + container + `],"volumes":[` + volumes + `]}}}}`
	}
	gateway := func(command, resources string) string {
		return `{"name":"` + k8sdaemon.BdGatewayName + `","command":` + command + `,"resources":` + resources + `}`
	}
	gatewayWithEnv := func(command, resources, env string) string {
		return `{"name":"` + k8sdaemon.BdGatewayName + `","command":` + command + `,"resources":` + resources + `,"env":` + env + `}`
	}
	secretVolume := func(name string) string {
		return `{"name":"` + liveBdGatewayTokenSecretVolume + `","secret":{"secretName":"` + name + `"}}`
	}
	doltVolume := func(name string) string {
		return `{"name":"` + k8sdaemon.BdGatewayDoltCredentialSecretVolume + `","secret":{"secretName":"` + name + `"}}`
	}
	trackerVolume := func(name string) string {
		return `{"name":"` + k8sdaemon.BdGatewayTrackerTokenSecretVolume + `","secret":{"secretName":"` + name + `"}}`
	}
	reservedVolume := func(name string) string {
		return `{"name":"` + k8sdaemon.BdGatewayReservedActorsSecretVolume + `","secret":{"secretName":"` + name + `"}}`
	}
	sqlVolume := func(name string) string {
		return `{"name":"` + k8sdaemon.BdGatewayDoltSQLCredentialSecretVolume + `","secret":{"secretName":"` + name + `"}}`
	}
	cases := []struct {
		name, live, wantErr string
		want                liveGatewayFlags
	}{
		{name: "the live values are read and the default token Secret answers empty", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32}},
		{name: "another token Secret is kept", live: deployment("1", gateway(serve, cpu), secretVolume("other-tokens")), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32, bdGatewayTokenSecret: "other-tokens"}},
		{name: "a Dolt credential Secret volume records its name", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+","+doltVolume("dolt-creds")), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32, bdGatewayDoltCredentialSecret: "dolt-creds"}},
		{name: "a gateway without the Dolt credential volume records empty", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32}},
		{name: "a Dolt credential volume with no secretName is refused", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+`,{"name":"`+k8sdaemon.BdGatewayDoltCredentialSecretVolume+`","secret":{}}`), wantErr: `the "bd-gateway-dolt-credential-secret" volume has no secretName`},
		{name: "a Dolt credential volume listed twice is refused", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+","+doltVolume("dolt-creds")+","+doltVolume("dolt-creds")), wantErr: `volumes names "bd-gateway-dolt-credential-secret" twice`},
		{name: "a gateway that mounts the tracker token Secret records its name", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+","+trackerVolume("tracker-tokens")), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32, bdGatewayTrackerTokenSecret: "tracker-tokens"}},
		{name: "a gateway without the tracker token volume records empty", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32}},
		{name: "a tracker token volume with no secretName is refused", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+`,{"name":"`+k8sdaemon.BdGatewayTrackerTokenSecretVolume+`","secret":{}}`), wantErr: `the "bd-gateway-tracker-token-secret" volume has no secretName`},
		{name: "a tracker token volume listed twice is refused", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+","+trackerVolume("tracker-tokens")+","+trackerVolume("tracker-tokens")), wantErr: `volumes names "bd-gateway-tracker-token-secret" twice`},
		{name: "a gateway that mounts the reserved-actors Secret records its name", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+","+reservedVolume("reserved-actors")), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32, bdGatewayReservedActorsSecret: "reserved-actors"}},
		{name: "a gateway without the reserved-actors volume records empty", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32}},
		{name: "a reserved-actors volume with no secretName is refused", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+`,{"name":"`+k8sdaemon.BdGatewayReservedActorsSecretVolume+`","secret":{}}`), wantErr: `the "bd-gateway-reserved-actors-secret" volume has no secretName`},
		{name: "a reserved-actors volume listed twice is refused", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+","+reservedVolume("reserved-actors")+","+reservedVolume("reserved-actors")), wantErr: `volumes names "bd-gateway-reserved-actors-secret" twice`},
		{name: "a gateway that mounts the sql credential Secret records its name", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+","+sqlVolume("dolt-sql-cred")), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32, bdGatewayDoltSQLCredentialSecret: "dolt-sql-cred"}},
		{name: "a gateway without the sql credential volume records empty", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32}},
		{name: "a sql credential volume with no secretName is refused", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+`,{"name":"`+k8sdaemon.BdGatewayDoltSQLCredentialSecretVolume+`","secret":{}}`), wantErr: `the "bd-gateway-dolt-sql-credential-secret" volume has no secretName`},
		{name: "a sql credential volume listed twice is refused", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)+","+sqlVolume("dolt-sql-cred")+","+sqlVolume("dolt-sql-cred")), wantErr: `volumes names "bd-gateway-dolt-sql-credential-secret" twice`},
		{name: "no cpu request answers empty", live: deployment("1", gateway(serve, `{}`), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayMaxConcurrent: 32}},
		{name: "the memory request, limit and GOMEMLIMIT are read", live: deployment("1", gatewayWithEnv(serve, `{"requests":{"cpu":"750m","memory":"2Gi"},"limits":{"memory":"8Gi"}}`, `[{"name":"GOMEMLIMIT","value":"7GiB"}]`), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMemoryRequest: "2Gi", bdGatewayMemoryLimit: "8Gi", bdGatewayGoMemLimit: "7GiB", bdGatewayMaxConcurrent: 32}},
		{name: "a gateway with no memory settings records all three empty", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32}},
		{name: "a GOMEMLIMIT entry with no string value records empty and the rest stays", live: deployment("1", gatewayWithEnv(serve, `{"requests":{"memory":"2Gi"}}`, `[{"name":"GOMEMLIMIT","value":7}]`), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayMemoryRequest: "2Gi", bdGatewayMaxConcurrent: 32}},
		{name: "an env list with entries but no GOMEMLIMIT records it empty", live: deployment("1", gatewayWithEnv(serve, `{"requests":{"memory":"2Gi"}}`, `[{"name":"OTHER","value":"7GiB"}]`), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayMemoryRequest: "2Gi", bdGatewayMaxConcurrent: 32}},
		{name: "a container with limits but no requests records the limit and an empty request", live: deployment("1", gateway(serve, `{"limits":{"memory":"8Gi"}}`), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayMemoryLimit: "8Gi", bdGatewayMaxConcurrent: 32}},
		{name: "a nil gateway answers the zero flags", live: `null`},
		{name: "a Deployment without the bd-gateway container is refused", live: deployment("1", `{"name":"daemon"}`, secretVolume(defaultBdGatewayTokenSecret)), wantErr: `no "bd-gateway" container`},
		{name: "a containers field that is not a list is refused", live: `{"spec":{"replicas":1,"template":{"spec":{"containers":"bd-gateway"}}}}`, wantErr: "spec.template.spec.containers is not a list"},
		{name: "a Deployment that names the bd-gateway container twice is refused", live: `{"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"bd-gateway"},{"name":"bd-gateway"}]}}}}`, wantErr: `containers names "bd-gateway" twice`},
		{name: "a whole replica count above the maximum is refused", live: deployment("3", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)), wantErr: "spec.replicas is above the 2 a render runs"},
		{name: "a replica count that is not whole is refused", live: deployment("1.5", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)), wantErr: "spec.replicas is not a whole pod count"},
		{name: "a max-concurrent flag with no value is refused", live: deployment("1", gateway(`["bdgw","--max-concurrent"]`, cpu), secretVolume(defaultBdGatewayTokenSecret)), wantErr: "command has no value after --max-concurrent"},
		{name: "a Deployment without the token Secret volume is refused", live: deployment("1", gateway(serve, cpu), ""), wantErr: `has no "bd-gateway-token-secret" volume`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveGateway(liveDecoded(t, tc.live), daemonObj, namespace)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != (liveGatewayFlags{}) {
					t.Fatalf("liveGateway() = %+v, %v; want an error containing %q and no flags", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("liveGateway() = %+v, %v; want %+v, no error", got, err, tc.want)
			}
		})
	}
}

// TestLiveGatewayHeapProfile holds liveGateway to the --heap-profile-bytes number
// it records, the zero an absent flag answers, and each command shape it refuses,
// so a record rebuilt from the cluster keeps the heap watcher on.
func TestLiveGatewayHeapProfile(t *testing.T) {
	t.Parallel()
	daemonObj := liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`)
	deployment := func(command string) string {
		return `{"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"` + k8sdaemon.BdGatewayName + `","command":` + command + `}],"volumes":[{"name":"` + liveBdGatewayTokenSecretVolume + `","secret":{"secretName":"` + defaultBdGatewayTokenSecret + `"}}]}}}}`
	}
	cases := []struct {
		name, command, wantErr string
		want                   int
	}{
		{name: "the number after the flag is read", command: `["bdgw","serve","--heap-profile-bytes","1048576"]`, want: 1048576},
		{name: "an absent flag answers zero", command: `["bdgw","serve"]`},
		{name: "a non-numeric value is refused", command: `["bdgw","--heap-profile-bytes","lots"]`, wantErr: "value is not a whole number, or is negative"},
		{name: "a negative value is refused", command: `["bdgw","--heap-profile-bytes","-1"]`, wantErr: "value is not a whole number, or is negative"},
		{name: "the equals form is refused", command: `["bdgw","--heap-profile-bytes=1"]`, wantErr: "writes --heap-profile-bytes in one entry"},
		{name: "a duplicate flag is refused", command: `["bdgw","--heap-profile-bytes","1","--heap-profile-bytes","2"]`, wantErr: "more than once"},
		{name: "a missing value is refused", command: `["bdgw","--heap-profile-bytes"]`, wantErr: "no value after --heap-profile-bytes"},
		{name: "a non-string entry is refused", command: `["bdgw",7]`, wantErr: "command[1] is not a string"},
		{name: "a command that is not a list is refused", command: `"bdgw"`, wantErr: "command is not a list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveGateway(liveDecoded(t, deployment(tc.command)), daemonObj, "gt")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != (liveGatewayFlags{}) {
					t.Fatalf("liveGateway() = %+v, %v; want an error containing %q and no flags", got, err, tc.wantErr)
				}
				return
			}
			if want := (liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayHeapProfileBytes: tc.want}); err != nil || got != want {
				t.Fatalf("liveGateway() = %+v, %v; want %+v, no error", got, err, want)
			}
		})
	}
}

// TestLiveGatewayChildMemoryLimit holds liveGateway to the --child-memory-limit
// value it records, the empty an absent flag answers, and each refused shape.
func TestLiveGatewayChildMemoryLimit(t *testing.T) {
	t.Parallel()
	daemonObj := liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`)
	deployment := func(command string) string {
		return `{"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"` + k8sdaemon.BdGatewayName + `","command":` + command + `}],"volumes":[{"name":"` + liveBdGatewayTokenSecretVolume + `","secret":{"secretName":"` + defaultBdGatewayTokenSecret + `"}}]}}}}`
	}
	cases := []struct {
		name, command, wantErr string
		want                   string
	}{
		{name: "the value after the flag is read as written", command: `["bdgw","serve","--child-memory-limit","512MiB"]`, want: "512MiB"},
		{name: "an absent flag answers empty", command: `["bdgw","serve"]`},
		{name: "the equals form is refused", command: `["bdgw","--child-memory-limit=512MiB"]`, wantErr: "writes --child-memory-limit in one entry"},
		{name: "a duplicate flag is refused", command: `["bdgw","--child-memory-limit","512MiB","--child-memory-limit","1GiB"]`, wantErr: "carries --child-memory-limit more than once"},
		{name: "a missing value is refused", command: `["bdgw","--child-memory-limit"]`, wantErr: "no value after --child-memory-limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveGateway(liveDecoded(t, deployment(tc.command)), daemonObj, "gt")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != (liveGatewayFlags{}) {
					t.Fatalf("liveGateway() = %+v, %v; want an error containing %q and no flags", got, err, tc.wantErr)
				}
				return
			}
			if want := (liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayChildMemoryLimit: tc.want}); err != nil || got != want {
				t.Fatalf("liveGateway() = %+v, %v; want %+v, no error", got, err, want)
			}
		})
	}
}

// TestLiveGatewayDoltSQLRequirement holds liveGateway to whether the serve command
// carries --require-dolt-sql-credential: true for the bare flag, false when it is
// absent, and each refused shape, so a record made from the live cluster keeps the
// requirement on.
func TestLiveGatewayDoltSQLRequirement(t *testing.T) {
	t.Parallel()
	daemonObj := liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`)
	deployment := func(command string) string {
		return `{"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"` + k8sdaemon.BdGatewayName + `","command":` + command + `}],"volumes":[{"name":"` + liveBdGatewayTokenSecretVolume + `","secret":{"secretName":"` + defaultBdGatewayTokenSecret + `"}}]}}}}`
	}
	cases := []struct {
		name, command, wantErr string
		want                   bool
	}{
		{name: "the bare flag in the serve command is read as required", command: `["bdgw","serve","--require-dolt-sql-credential"]`, want: true},
		{name: "a serve command without the flag is read as not required", command: `["bdgw","serve"]`},
		{name: "the equals form is refused", command: `["bdgw","serve","--require-dolt-sql-credential=true"]`, wantErr: "writes --require-dolt-sql-credential in one entry"},
		{name: "a duplicate flag is refused", command: `["bdgw","--require-dolt-sql-credential","--require-dolt-sql-credential"]`, wantErr: "carries --require-dolt-sql-credential more than once"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveGateway(liveDecoded(t, deployment(tc.command)), daemonObj, "gt")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != (liveGatewayFlags{}) {
					t.Fatalf("liveGateway() = %+v, %v; want an error containing %q and no flags", got, err, tc.wantErr)
				}
				return
			}
			if want := (liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayRequireDoltSQLCredential: tc.want}); err != nil || got != want {
				t.Fatalf("liveGateway() = %+v, %v; want %+v, no error", got, err, want)
			}
		})
	}
}

// TestLiveGatewayTrackerTokenAssembles holds a gateway's tracker token Secret name
// through liveGateway and assembleLiveFlags into the render flags, so a record made
// from the live cluster keeps it.
func TestLiveGatewayTrackerTokenAssembles(t *testing.T) {
	t.Parallel()
	daemonObj := liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`)
	gateway := `{"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"` + k8sdaemon.BdGatewayName + `","command":["bdgw","serve","--max-concurrent","32"]}],"volumes":[{"name":"` + liveBdGatewayTokenSecretVolume + `","secret":{"secretName":"` + defaultBdGatewayTokenSecret + `"}},{"name":"` + k8sdaemon.BdGatewayTrackerTokenSecretVolume + `","secret":{"secretName":"tracker-tokens"}}]}}}}`
	gatewayFlags, err := liveGateway(liveDecoded(t, gateway), daemonObj, "gt")
	if err != nil {
		t.Fatalf("liveGateway() error = %v, want none", err)
	}
	parts := liveFlagsParts()
	parts.gateway = gatewayFlags
	got, err := assembleLiveFlags(parts, func(string) string { return "" }, func() (string, error) { return "/home/u", nil })
	if err != nil || got.bdGatewayTrackerTokenSecret != "tracker-tokens" {
		t.Fatalf("assembleLiveFlags() tracker token = %q, %v; want %q, no error", got.bdGatewayTrackerTokenSecret, err, "tracker-tokens")
	}
}

// TestLiveGatewayDaemonURL holds liveGateway to the daemon URL it records and the
// daemon errors it passes through.
func TestLiveGatewayDaemonURL(t *testing.T) {
	t.Parallel()
	const namespace = "gt"
	gateway := `{"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"` + k8sdaemon.BdGatewayName + `"}],"volumes":[{"name":"` + liveBdGatewayTokenSecretVolume + `","secret":{"secretName":"` + defaultBdGatewayTokenSecret + `"}}]}}}}`
	daemon := func(url string) string {
		return `{"spec":{"template":{"spec":{"containers":[{"name":"` + liveDaemonContainer + `","env":[{"name":"` + k8sdaemon.BdGatewayURLEnv + `","value":"` + url + `"}]}]}}}}`
	}
	cases := []struct {
		name, gateway, daemon, wantErr string
		want                           liveGatewayFlags
	}{
		{name: "the in-cluster daemon URL answers empty", gateway: gateway, daemon: daemon(inClusterBdGatewayURL(namespace)), want: liveGatewayFlags{bdGatewayReplicas: 1}},
		{name: "another daemon URL is kept", gateway: gateway, daemon: daemon("http://host.docker.internal:7440"), want: liveGatewayFlags{bdGatewayReplicas: 1, daemonBdGatewayURL: "http://host.docker.internal:7440"}},
		{name: "a nil daemon is refused", gateway: gateway, daemon: `null`, wantErr: "daemon object is missing"},
		{name: "a malformed daemon's error passes through", gateway: gateway, daemon: `{"spec":{}}`, wantErr: "spec.template.spec is missing"},
		{name: "a nil gateway answers the zero flags and reads no daemon", gateway: `null`, daemon: `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveGateway(liveDecoded(t, tc.gateway), liveDecoded(t, tc.daemon), namespace)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != (liveGatewayFlags{}) {
					t.Fatalf("liveGateway() = %+v, %v; want an error containing %q and no flags", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("liveGateway() = %+v, %v; want %+v, no error", got, err, tc.want)
			}
		})
	}
}
