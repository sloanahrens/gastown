package cmd

import (
	"strings"
	"testing"
)

// TestLiveDaemonRelays holds liveDaemonRelays to the relays' shared image, CPU
// shares and polecat image, and refuses a relay pair or annotation it cannot read.
func TestLiveDaemonRelays(t *testing.T) {
	t.Parallel()
	relay := func(name, image, cpu string) string {
		return `{"name":"` + name + `","image":"` + image + `","resources":{"requests":{"cpu":"` + cpu + `"}}}`
	}
	deployment := func(initContainers, annotations string) string {
		return `{"spec":{"template":{"metadata":{"annotations":{` + annotations + `}},"spec":{"containers":[{"name":"daemon"}],"initContainers":[` + initContainers + `]}}}}`
	}
	const registry, gateway = "registry-proxy", "gateway-proxy"
	const image = "registry.example/proxy@sha256:abc"
	both := relay(registry, image, "100m") + "," + relay(gateway, image, "250m")
	cases := []struct {
		name, live, wantErr string
		want                liveRelays
	}{
		{name: "the relays' shared image, each CPU and the polecat image are read", live: deployment(both, `"gastown.dev/polecat-image":"example/polecat@sha256:def"`), want: liveRelays{proxyImage: image, gatewayProxyCPU: "250m", registryProxyCPU: "100m", polecatImage: "example/polecat@sha256:def"}},
		{name: "no relays answer empty fields", live: deployment("", "")},
		{name: "two different relay images are refused", live: deployment(relay(registry, image, "100m")+","+relay(gateway, "other@sha256:abc", "250m"), ""), wantErr: "do not run one image"},
		{name: "one relay without the other is refused", live: deployment(relay(registry, image, "100m"), ""), wantErr: "only one of"},
		{name: "two relays with no image are refused", live: deployment(`{"name":"registry-proxy"},{"name":"gateway-proxy"}`, ""), wantErr: "do not run one image"},
		{name: "an initContainers field that is not a list is refused", live: `{"spec":{"template":{"spec":{"initContainers":"relays"}}}}`, wantErr: "initContainers is not a list"},
		{name: "a polecat annotation that is not a string is refused", live: deployment(both, `"gastown.dev/polecat-image":7`), wantErr: "annotation is not a string"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveDaemonRelays(liveDecoded(t, tc.live))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("liveDaemonRelays() error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("liveDaemonRelays() = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}
