package cmd

import (
	"encoding/json"
	"strings"
	"testing"
)

// liveDecoded decodes a fixture as kubectl -o json answers it.
func liveDecoded(t *testing.T, body string) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal([]byte(body), &object); err != nil {
		t.Fatalf("the fixture is not a JSON object: %v", err)
	}
	return object
}

// TestLiveContainer holds liveContainer to the container it names in either
// list, the absence it answers, and the shapes it refuses.
func TestLiveContainer(t *testing.T) {
	t.Parallel()
	const deployment = `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"},{"name":"dashboard"},{"name":"trackerd"},{"name":"bd-gateway"}],"initContainers":[{"name":"registry-proxy"},{"name":"gateway-proxy"}]}}}}`
	cases := []struct {
		name, live, container, want, wantErr string
		initContainer                        bool
	}{
		{name: "a container is read", live: deployment, container: "trackerd", want: "trackerd"},
		{name: "an init container is read", live: deployment, container: "gateway-proxy", initContainer: true, want: "gateway-proxy"},
		{name: "an absent container answers absent", live: deployment, container: "dolt-backup"},
		{name: "an init container is not a container", live: deployment, container: "registry-proxy"},
		{name: "an absent init list answers absent", live: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`, container: "daemon", initContainer: true},
		{name: "a missing pod spec is refused", live: `{"spec":{}}`, container: "daemon", wantErr: "spec.template.spec is missing or not an object"},
		{name: "a pod spec that is not an object is refused", live: `{"spec":"deployment"}`, container: "daemon", wantErr: "spec.template.spec is missing or not an object"},
		{name: "a containers field that is not a list is refused", live: `{"spec":{"template":{"spec":{"containers":"daemon"}}}}`, container: "daemon", wantErr: "spec.template.spec.containers is not a list"},
		{name: "an entry that is not an object is refused", live: `{"spec":{"template":{"spec":{"containers":["daemon"]}}}}`, container: "daemon", wantErr: "spec.template.spec.containers[0] is not an object"},
		{name: "an entry name that is not a string is refused", live: `{"spec":{"template":{"spec":{"containers":[{"name":7}]}}}}`, container: "daemon", wantErr: "spec.template.spec.containers[0].name is not a string"},
		{name: "two entries of one name are refused", live: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"},{"name":"daemon"}]}}}}`, container: "daemon", wantErr: `spec.template.spec.containers names "daemon" twice`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveContainer(liveDecoded(t, tc.live), tc.container, tc.initContainer)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("liveContainer() error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("liveContainer() error = %v", err)
			}
			gotName, _ := got["name"].(string)
			if gotName != tc.want {
				t.Errorf("liveContainer() returned container %q, want %q", gotName, tc.want)
			}
		})
	}
}

// TestLiveVolume holds liveVolume to the volume it names, the absence it
// answers, and the shapes it refuses.
func TestLiveVolume(t *testing.T) {
	t.Parallel()
	const deployment = `{"spec":{"template":{"spec":{"volumes":[{"name":"dolt-backup"},{"name":"town-state-backup"},{"name":"polecat-image"},{"name":"gt-hm-config"},{"name":"gt-deepseek-balance"},{"name":"bd-gateway-token"}]}}}}`
	cases := []struct {
		name, live, volume, want, wantErr string
	}{
		{name: "a volume is read", live: deployment, volume: "gt-hm-config", want: "gt-hm-config"},
		{name: "another volume is read", live: deployment, volume: "bd-gateway-token", want: "bd-gateway-token"},
		{name: "an absent volume answers absent", live: deployment, volume: "containers"},
		{name: "an absent volumes list answers absent", live: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`, volume: "dolt-backup"},
		{name: "a missing pod spec is refused", live: `{"spec":{}}`, volume: "dolt-backup", wantErr: "spec.template.spec is missing or not an object"},
		{name: "a volumes field that is not a list is refused", live: `{"spec":{"template":{"spec":{"volumes":"dolt-backup"}}}}`, volume: "dolt-backup", wantErr: "spec.template.spec.volumes is not a list"},
		{name: "an entry that is not an object is refused", live: `{"spec":{"template":{"spec":{"volumes":["dolt-backup"]}}}}`, volume: "dolt-backup", wantErr: "spec.template.spec.volumes[0] is not an object"},
		{name: "an entry name that is not a string is refused", live: `{"spec":{"template":{"spec":{"volumes":[{"name":7}]}}}}`, volume: "dolt-backup", wantErr: "spec.template.spec.volumes[0].name is not a string"},
		{name: "two entries of one name are refused", live: `{"spec":{"template":{"spec":{"volumes":[{"name":"dolt-backup"},{"name":"dolt-backup"}]}}}}`, volume: "dolt-backup", wantErr: `spec.template.spec.volumes names "dolt-backup" twice`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, found, err := liveVolume(liveDecoded(t, tc.live), tc.volume)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("liveVolume() error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("liveVolume() error = %v", err)
			}
			gotName, _ := got["name"].(string)
			if gotName != tc.want {
				t.Errorf("liveVolume() returned volume %q, want %q", gotName, tc.want)
			}
			if wantFound := tc.want != ""; found != wantFound {
				t.Errorf("liveVolume() found = %v, want %v", found, wantFound)
			}
			if !found && got != nil {
				t.Errorf("liveVolume() absent answered with volume %v, want nil", got)
			}
		})
	}
}
