package cmd

import (
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// TestLiveGatewayWiring holds liveGatewayTokenSecret and liveDaemonGatewayURL
// to the defaults they answer empty, the values they keep, and each refusal.
func TestLiveGatewayWiring(t *testing.T) {
	t.Parallel()
	const namespace = "gt"
	gateway := func(volume string) string {
		return `{"spec":{"template":{"spec":{"volumes":[` + volume + `]}}}}`
	}
	secretVolume := func(name string) string {
		return `{"name":"bd-gateway-token-secret","secret":{"secretName":"` + name + `"}}`
	}
	daemonObj := func(extra string) string {
		return `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"` + extra + `}]}}}}`
	}
	urlEnv := func(url string) string {
		return `,"env":[{"name":"` + k8sdaemon.BdGatewayURLEnv + `","value":"` + url + `"}]`
	}
	cases := []struct {
		name, live, want, wantErr string
		daemonURL                 bool
	}{
		{name: "the default token Secret answers empty", live: gateway(secretVolume(defaultBdGatewayTokenSecret))},
		{name: "another token Secret is kept", live: gateway(secretVolume("other-tokens")), want: "other-tokens"},
		{name: "no token Secret volume is refused", live: gateway(`{"name":"bd-gateway-tokens"}`), wantErr: `has no "bd-gateway-token-secret" volume`},
		{name: "a token volume with no secretName is refused", live: gateway(`{"name":"bd-gateway-token-secret"}`), wantErr: "has no secretName"},
		{name: "the older layout's default token Secret answers empty", live: gateway(`{"name":"bd-gateway-tokens","secret":{"secretName":"bd-gateway-tokens"}},{"name":"bd-gateway-tokens-0600","emptyDir":{}}`)},
		{name: "the older layout's other token Secret is kept", live: gateway(`{"name":"bd-gateway-tokens","secret":{"secretName":"other-tokens"}}`), want: "other-tokens"},
		{name: "the current token Secret wins over the older layout's", live: gateway(secretVolume("other-tokens") + `,{"name":"bd-gateway-tokens","secret":{"secretName":"bd-gateway-tokens"}}`), want: "other-tokens"},
		{name: "an older-layout volume with no secretName is refused", live: gateway(`{"name":"bd-gateway-tokens","secret":{}}`), wantErr: `has no "bd-gateway-token-secret" volume`},
		{name: "a duplicate older-layout volume is refused", live: gateway(`{"name":"bd-gateway-tokens","secret":{"secretName":"bd-gateway-tokens"}},{"name":"bd-gateway-tokens","secret":{"secretName":"other-tokens"}}`), wantErr: `names "bd-gateway-tokens" twice`},
		{name: "a volumes field that is not a list is refused", live: `{"spec":{"template":{"spec":{"volumes":"bd-gateway-token-secret"}}}}`, wantErr: "volumes is not a list"},
		{name: "the daemon's default URL answers empty", live: daemonObj(urlEnv(inClusterBdGatewayURL(namespace))), daemonURL: true},
		{name: "another daemon URL is kept", live: daemonObj(urlEnv("http://host.docker.internal:7440")), want: "http://host.docker.internal:7440", daemonURL: true},
		{name: "a nil daemon object is refused", live: `null`, daemonURL: true, wantErr: "daemon object is missing"},
		{name: "a daemon without a pod spec is refused", live: `{"spec":{}}`, daemonURL: true, wantErr: "spec.template.spec is missing"},
		{name: "a daemon without the daemon container is refused", live: `{"spec":{"template":{"spec":{"containers":[{"name":"dashboard"}]}}}}`, daemonURL: true, wantErr: `has no "daemon" container`},
		{name: "a daemon with no gateway env answers empty", live: daemonObj(""), daemonURL: true},
		{name: "an env that is not a list is refused", live: daemonObj(`,"env":"` + k8sdaemon.BdGatewayURLEnv + `"`), daemonURL: true, wantErr: "env is not a list"},
		{name: "an env entry that is not an object is refused", live: daemonObj(`,"env":["` + k8sdaemon.BdGatewayURLEnv + `"]`), daemonURL: true, wantErr: "env[0] is not an object"},
		{name: "a gateway env with no plain value is refused", live: daemonObj(`,"env":[{"name":"` + k8sdaemon.BdGatewayURLEnv + `","valueFrom":{"secretKeyRef":{"name":"s","key":"k"}}}]`), daemonURL: true, wantErr: "entry has no plain value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got string
			var err error
			if tc.daemonURL {
				got, err = liveDaemonGatewayURL(liveDecoded(t, tc.live), namespace)
			} else {
				got, err = liveGatewayTokenSecret(liveDecoded(t, tc.live))
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != "" {
					t.Fatalf("got %q, %v; want an error containing %q and no value", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q, no error", got, err, tc.want)
			}
		})
	}
}
