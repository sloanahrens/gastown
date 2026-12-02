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

// TestLiveHostAliasIP holds liveHostAliasIP to the ip of the alias entry that
// lists a hostname, the absence it answers, and the shapes it refuses.
func TestLiveHostAliasIP(t *testing.T) {
	t.Parallel()
	const deployment = `{"spec":{"template":{"spec":{"hostAliases":[{"ip":"10.43.130.32","hostnames":["forgejo","git.local"]},{"ip":"192.168.5.2","hostnames":["host.docker.internal"]}]}}}}`
	cases := []struct {
		name, live, hostname, want, wantErr string
		wantFound                           bool
	}{
		{name: "a listed hostname answers its ip", live: deployment, hostname: "forgejo", want: "10.43.130.32", wantFound: true},
		{name: "another hostname of an entry answers the same ip", live: deployment, hostname: "git.local", want: "10.43.130.32", wantFound: true},
		{name: "a hostname of another entry answers its ip", live: deployment, hostname: "host.docker.internal", want: "192.168.5.2", wantFound: true},
		{name: "an absent hostname answers absent", live: deployment, hostname: "absent.local"},
		{name: "an entry with no hostnames answers absent", live: `{"spec":{"template":{"spec":{"hostAliases":[{"ip":"10.0.0.1"}]}}}}`, hostname: "forgejo"},
		{name: "an absent hostAliases field answers absent", live: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`, hostname: "forgejo"},
		{name: "a missing pod spec is refused", live: `{"spec":{}}`, hostname: "forgejo", wantErr: "spec.template.spec is missing or not an object"},
		{name: "a hostAliases field that is not a list is refused", live: `{"spec":{"template":{"spec":{"hostAliases":{"ip":"10.0.0.1"}}}}}`, hostname: "forgejo", wantErr: "spec.template.spec.hostAliases is not a list"},
		{name: "an entry that is not an object is refused", live: `{"spec":{"template":{"spec":{"hostAliases":["forgejo"]}}}}`, hostname: "forgejo", wantErr: "spec.template.spec.hostAliases[0] is not an object"},
		{name: "an entry ip that is not a string is refused", live: `{"spec":{"template":{"spec":{"hostAliases":[{"ip":7,"hostnames":["forgejo"]}]}}}}`, hostname: "forgejo", wantErr: "spec.template.spec.hostAliases[0].ip is not a string"},
		{name: "an entry with no ip is refused", live: `{"spec":{"template":{"spec":{"hostAliases":[{"hostnames":["forgejo"]}]}}}}`, hostname: "forgejo", wantErr: "spec.template.spec.hostAliases[0].ip is not a string"},
		{name: "a hostnames field that is not a list is refused", live: `{"spec":{"template":{"spec":{"hostAliases":[{"ip":"10.0.0.1","hostnames":"forgejo"}]}}}}`, hostname: "forgejo", wantErr: "spec.template.spec.hostAliases[0].hostnames is not a list"},
		{name: "a hostname entry that is not a string is refused", live: `{"spec":{"template":{"spec":{"hostAliases":[{"ip":"10.0.0.1","hostnames":[7]}]}}}}`, hostname: "forgejo", wantErr: "spec.template.spec.hostAliases[0].hostnames[0] is not a string"},
		{name: "two entries listing one hostname are refused", live: `{"spec":{"template":{"spec":{"hostAliases":[{"ip":"10.0.0.1","hostnames":["forgejo"]},{"ip":"10.0.0.2","hostnames":["forgejo"]}]}}}}`, hostname: "forgejo", wantErr: "spec.template.spec.hostAliases has two entries that list the hostname"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotIP, found, err := liveHostAliasIP(liveDecoded(t, tc.live), tc.hostname)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("liveHostAliasIP() error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("liveHostAliasIP() error = %v", err)
			}
			if gotIP != tc.want {
				t.Errorf("liveHostAliasIP() ip = %q, want %q", gotIP, tc.want)
			}
			if found != tc.wantFound {
				t.Errorf("liveHostAliasIP() found = %v, want %v", found, tc.wantFound)
			}
		})
	}
}

// TestLiveArgAfter holds liveArgAfter to the value after the flag it names, the
// absence it answers, and the shapes it refuses.
func TestLiveArgAfter(t *testing.T) {
	t.Parallel()
	const daemon = `{"name":"daemon","args":["--om-token-file","/om/token","--forge-host","forgejo.example","--forge-token-file","/forge/token"]}`
	cases := []struct {
		name, live, flag, want, wantErr string
		wantFound                       bool
	}{
		{name: "the value after a flag", live: daemon, flag: "--forge-host", want: "forgejo.example", wantFound: true},
		{name: "the first flag answers its value", live: daemon, flag: "--om-token-file", want: "/om/token", wantFound: true},
		{name: "the last flag answers its value", live: daemon, flag: "--forge-token-file", want: "/forge/token", wantFound: true},
		{name: "an absent flag answers absent", live: daemon, flag: "--absent"},
		{name: "an absent args field answers absent", live: `{"name":"trackerd"}`, flag: "--forge-host"},
		{name: "a null args field answers absent", live: `{"name":"trackerd","args":null}`, flag: "--forge-host"},
		{name: "an empty args list answers absent", live: `{"name":"trackerd","args":[]}`, flag: "--forge-host"},
		{name: "an args field that is not a list is refused", live: `{"args":{"--forge-host":"forgejo.example"}}`, flag: "--forge-host", wantErr: "args is not a list"},
		{name: "an arg that is not a string is refused", live: `{"args":[7]}`, flag: "--forge-host", wantErr: "args[0] is not a string"},
		{name: "a value that is not a string is refused", live: `{"args":["--forge-host",7]}`, flag: "--forge-host", wantErr: "args[1] is not a string"},
		{name: "an arg after the flag that is not a string is refused", live: `{"args":["--forge-host","forgejo.example",7]}`, flag: "--forge-host", wantErr: "args[2] is not a string"},
		{name: "a flag with no value after it is refused", live: `{"args":["--om-token-file","/om/token","--forge-host"]}`, flag: "--forge-host", wantErr: `args: no value after "--forge-host"`},
		{name: "a flag two entries name is refused", live: `{"args":["--forge-host","a.example","--forge-host","b.example"]}`, flag: "--forge-host", wantErr: `args: the flag "--forge-host" appears twice`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, found, err := liveArgAfter(liveDecoded(t, tc.live), tc.flag)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("liveArgAfter() error = %v, want %q", err, tc.wantErr)
				}
				if got != "" || found {
					t.Errorf("liveArgAfter() on error answered %q, %v, want \"\", false", got, found)
				}
				return
			}
			if err != nil {
				t.Fatalf("liveArgAfter() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("liveArgAfter() value = %q, want %q", got, tc.want)
			}
			if found != tc.wantFound {
				t.Errorf("liveArgAfter() found = %v, want %v", found, tc.wantFound)
			}
		})
	}
}

// TestLiveResource holds liveResource to the quantity a container's resources
// kind names, the absence it answers, and the shapes it cannot read.
func TestLiveResource(t *testing.T) {
	t.Parallel()
	const daemon = `{"name":"daemon","resources":{"requests":{"cpu":"2","memory":"4Gi"},"limits":{"cpu":"3","memory":"8Gi"}}}`
	cases := []struct {
		name, live, kind, resource, want string
		wantFound                        bool
	}{
		{name: "a cpu request is read", live: daemon, kind: "requests", resource: "cpu", want: "2", wantFound: true},
		{name: "a memory limit is read", live: daemon, kind: "limits", resource: "memory", want: "8Gi", wantFound: true},
		{name: "an absent resource answers absent", live: daemon, kind: "requests", resource: "ephemeral-storage"},
		{name: "an absent kind answers absent", live: daemon, kind: "scaling", resource: "cpu"},
		{name: "no resources field answers absent", live: `{"name":"trackerd"}`, kind: "requests", resource: "cpu"},
		{name: "a null resources field answers absent", live: `{"name":"trackerd","resources":null}`, kind: "requests", resource: "cpu"},
		{name: "a resources field that is not an object answers absent", live: `{"name":"trackerd","resources":"lots"}`, kind: "requests", resource: "cpu"},
		{name: "a null kind answers absent", live: `{"name":"trackerd","resources":{"requests":null}}`, kind: "requests", resource: "cpu"},
		{name: "a kind that is not an object answers absent", live: `{"name":"trackerd","resources":{"requests":["cpu"]}}`, kind: "requests", resource: "cpu"},
		{name: "a null quantity answers absent", live: `{"name":"trackerd","resources":{"requests":{"cpu":null}}}`, kind: "requests", resource: "cpu"},
		{name: "a quantity that is not a string answers absent", live: `{"name":"trackerd","resources":{"requests":{"cpu":2}}}`, kind: "requests", resource: "cpu"},
		{name: "an empty quantity is set", live: `{"name":"trackerd","resources":{"requests":{"cpu":""}}}`, kind: "requests", resource: "cpu", wantFound: true},
		{name: "a nil container answers absent", kind: "requests", resource: "cpu"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var container map[string]any
			if tc.live != "" {
				container = liveDecoded(t, tc.live)
			}
			got, found := liveResource(container, tc.kind, tc.resource)
			if got != tc.want || found != tc.wantFound {
				t.Fatalf("liveResource() = %q, %v, want %q, %v", got, found, tc.want, tc.wantFound)
			}
		})
	}
}
