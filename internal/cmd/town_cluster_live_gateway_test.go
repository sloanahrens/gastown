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
		serve = `["bdgw","serve","--max-concurrent","32"]`
		cpu   = `{"requests":{"cpu":"750m"}}`
	)
	deployment := func(replicas, container, volumes string) string {
		return `{"spec":{"replicas":` + replicas + `,"template":{"spec":{"containers":[` + container + `],"volumes":[` + volumes + `]}}}}`
	}
	gateway := func(command, resources string) string {
		return `{"name":"` + k8sdaemon.BdGatewayName + `","command":` + command + `,"resources":` + resources + `}`
	}
	secretVolume := func(name string) string {
		return `{"name":"` + liveBdGatewayTokenSecretVolume + `","secret":{"secretName":"` + name + `"}}`
	}
	cases := []struct {
		name, live, wantErr string
		want                liveGatewayFlags
	}{
		{name: "the live values are read and the default token Secret answers empty", live: deployment("1", gateway(serve, cpu), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32}},
		{name: "another token Secret is kept", live: deployment("1", gateway(serve, cpu), secretVolume("other-tokens")), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayCPURequest: "750m", bdGatewayMaxConcurrent: 32, bdGatewayTokenSecret: "other-tokens"}},
		{name: "no cpu request answers empty", live: deployment("1", gateway(serve, `{}`), secretVolume(defaultBdGatewayTokenSecret)), want: liveGatewayFlags{bdGatewayReplicas: 1, bdGatewayMaxConcurrent: 32}},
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
			got, err := liveGateway(liveDecoded(t, tc.live))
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
