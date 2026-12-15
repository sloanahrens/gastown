package cmd

import (
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// TestLiveMountedSecrets holds liveMountedSecrets to the optional Secret mounts
// whose volumes the daemon pod holds, in the render's order, and refuses a
// volumes field it cannot read.
func TestLiveMountedSecrets(t *testing.T) {
	t.Parallel()
	volume := func(name string) string {
		return `{"name":"` + name + `","secret":{"secretName":"` + name + `"}}`
	}
	deployment := func(volumes string) string {
		return `{"spec":{"template":{"spec":{"volumes":[` + volumes + `]}}}}`
	}
	hm := volume(k8sdaemon.HMConfigSecretName)
	deepseek := volume(k8sdaemon.DeepSeekBalanceSecretName)
	cloud := volume(k8sdaemon.CloudCheckKeySecretName)
	smtp := volume(k8sdaemon.SMTPSecretName)
	const hostState = `{"name":"town-state","hostPath":{"path":"/example/town-state"}}`
	cases := []struct {
		name, live, wantErr string
		want                []string
	}{
		{name: "the hm config and deepseek mounts are listed when their volumes are held", live: deployment(hm + "," + deepseek + "," + hostState), want: []string{"hm-config", "deepseek-balance-key"}},
		{name: "all three mounts are listed in the render's order", live: deployment(cloud + "," + deepseek + "," + hm), want: []string{"hm-config", "deepseek-balance-key", "cloud-check-key"}},
		{name: "the smtp password mount is listed last when its volume is held", live: deployment(smtp + "," + hm + "," + cloud), want: []string{"hm-config", "cloud-check-key", "smtp-password"}},
		{name: "no optional Secret volume answers an empty list", live: deployment(hostState), want: []string{}},
		{name: "a volumes field that is not a list is refused", live: `{"spec":{"template":{"spec":{"volumes":"gt-hm-config"}}}}`, wantErr: "spec.template.spec.volumes is not a list"},
		{name: "a volume named twice is refused", live: deployment(hm + "," + hm), wantErr: `spec.template.spec.volumes names "gt-hm-config" twice`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, given, err := liveMountedSecrets(liveDecoded(t, tc.live))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || given {
					t.Fatalf("liveMountedSecrets() = %v, %t, %v; want an error containing %q and given false", got, given, err, tc.wantErr)
				}
				return
			}
			if err != nil || !given || got == nil || strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("liveMountedSecrets() = %v, %t, %v; want %v, given true, no error", got, given, err, tc.want)
			}
		})
	}
}
