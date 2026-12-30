//go:build integration

package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hasCall reports whether a call-log line for tool holds sub.
func hasCall(calls, tool, sub string) bool {
	for _, line := range strings.Split(calls, "\n") {
		if strings.HasPrefix(line, tool+" ") && strings.Contains(line, sub) {
			return true
		}
	}
	return false
}

// everyLineHasPrefix reports whether every call-log line for tool holds want.
func everyLineHasPrefix(calls, tool, want string) bool {
	for _, line := range strings.Split(calls, "\n") {
		if strings.HasPrefix(line, tool+" ") && !strings.Contains(line, want) {
			return false
		}
	}
	return true
}

// before reports whether a's first call precedes b's first call.
func before(calls, a, b string) bool {
	i, j := strings.Index(calls, a), strings.Index(calls, b)
	return i >= 0 && j >= 0 && i < j
}

// hasPerm reports whether path exists with exactly the permission bits perm.
func hasPerm(path string, perm os.FileMode) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().Perm() == perm
}

// controlPlaneHostPorts counts the hostPort mappings inside a kind config's
// control-plane node entry: a line starting "- role: control-plane" opens the
// block and any other line starting "- role:" closes it.
func controlPlaneHostPorts(cfg string) int {
	n := 0
	inControlPlane := false
	for _, line := range strings.Split(cfg, "\n") {
		switch {
		case strings.HasPrefix(line, "- role: control-plane"):
			inControlPlane = true
		case strings.HasPrefix(line, "- role:"):
			inControlPlane = false
		case inControlPlane && strings.Contains(line, "hostPort"):
			n++
		}
	}
	return n
}

// lastLines returns the last n lines of s, so a check's failure shows the run's
// closing output without repeating an unbounded log.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// TestIntegrationKindControlPlaneHostPorts counts hostPort mappings in the
// control-plane node block only.
func TestIntegrationKindControlPlaneHostPorts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  string
		want int
	}{
		{
			name: "the mapping in the control-plane block",
			cfg:  "- role: control-plane\n  extraPortMappings:\n  - hostPort: 28443\n- role: worker\n  extraPortMappings: []\n",
			want: 1,
		},
		{
			name: "the mapping in a worker block",
			cfg:  "- role: control-plane\n  extraPortMappings: []\n- role: worker\n  extraPortMappings:\n  - hostPort: 28443\n",
			want: 0,
		},
	}
	for _, tc := range cases {
		if got := controlPlaneHostPorts(tc.cfg); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

// freshUpViolations returns the fresh-up absence checks a run broke.
func freshUpViolations(out, calls, home string, hasKube, hasTown, hasStage bool) []string {
	var v []string
	add := func(bad bool, msg string) {
		if bad {
			v = append(v, msg)
		}
	}
	add(strings.Contains(out, "SECRETVALUE"), "key material was printed")
	add(strings.Contains(calls, "docker context use"), "the docker context changed")
	add(strings.Contains(calls, "go run"), "a go command ran")
	add(hasCall(calls, "helm upgrade", "pre."), "the chart is a pre-release")
	add(!everyLineHasPrefix(calls, "kind", "DOCKER_HOST=unix://"+home+"/.colima/gt-sbx/docker.sock"), "a kind call left the kind VM socket")
	add(!everyLineHasPrefix(calls, "kubectl", "KUBECONFIG="+home+"/gt/.runtime/sbx-k8s/kubeconfig"), "a kubectl call left the private kubeconfig")
	add(!everyLineHasPrefix(calls, "openshell", "XDG="+home+"/gt/.runtime/sbx-k8s/xdg"), "an openshell call left the isolated config")
	add(hasKube, "~/.kube was written")
	add(hasTown, "the town openshell config was written")
	add(hasStage, "a certificate staging directory was left behind")
	return v
}

// TestIntegrationKindFreshUpViolations drives each absence check to a violation.
func TestIntegrationKindFreshUpViolations(t *testing.T) {
	t.Parallel()
	const home = "/h"
	cases := []struct {
		name, out, calls  string
		kube, town, stage bool
		want              int
	}{
		{name: "a clean run"},
		{name: "key material printed", out: "FAKE-SECRETVALUE", want: 1},
		{name: "a docker context change", calls: "docker context use desktop-linux [", want: 1},
		{name: "a go command", calls: "go run ./cmd/openshell-providers", want: 1},
		{name: "a chart pre-release", calls: "helm upgrade openshell --version 0.1.12-pre.1 [", want: 1},
		{name: "a kind call off the VM socket", calls: "kind get clusters [DOCKER_HOST=unix:///other KUBECONFIG=x XDG=x UMASK=0022]", want: 1},
		{name: "a kubectl call without the private kubeconfig", calls: "kubectl get nodes [DOCKER_HOST= KUBECONFIG=/other XDG=x UMASK=0022]", want: 1},
		{name: "an openshell call without the isolated config", calls: "openshell gateway list [DOCKER_HOST= KUBECONFIG=x XDG=/h/.config UMASK=0022]", want: 1},
		{name: "~/.kube written", kube: true, want: 1},
		{name: "the town openshell config written", town: true, want: 1},
		{name: "a staging directory left", stage: true, want: 1},
	}
	for _, tc := range cases {
		if got := freshUpViolations(tc.out, tc.calls, home, tc.kube, tc.town, tc.stage); len(got) != tc.want {
			t.Errorf("%s: got %q, want %d violations", tc.name, got, tc.want)
		}
	}
}

// TestIntegrationKindFreshUp runs up.sh against a fresh state (gt-dti348.23).
func TestIntegrationKindFreshUp(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	s := newKindScenario(t)
	out, code, calls := s.run(t, h, nil, h.up)
	if code != 0 {
		t.Fatalf("up.sh exited %d, want 0; output:\n%s", code, out)
	}
	rt := s.home + "/gt/.runtime/sbx-k8s"
	cfg := readFileOr(s.state+"/kind-config.yaml", "")
	manifest, mtls := rt+"/agent-sandbox-v1.0.7.yaml", rt+"/xdg/openshell/gateways/k8s/mtls"
	stages, _ := filepath.Glob(mtls + "/.stage.*")
	pin, pinErr := os.ReadFile(manifest + ".sha256")
	body, bodyErr := os.ReadFile(manifest)
	sum := sha256.Sum256(body)
	digestOK := pinErr == nil && bodyErr == nil && strings.TrimSpace(string(pin)) == hex.EncodeToString(sum[:])
	hosts := readFileOr(s.state+"/hosts.toml", "")
	mtlsOK := hasPerm(mtls, 0o700) && hasPerm(mtls+"/tls.key", 0o600) &&
		hasPerm(mtls+"/ca.crt", 0o600) && hasPerm(mtls+"/tls.crt", 0o600)
	checks := []struct {
		name string
		ok   bool
	}{
		{"colima profile is started with its resources, without activating its context", strings.Contains(calls, "colima start gt-sbx --activate=false --cpu 12 --memory 24 --disk 60 --vm-type vz --runtime docker")},
		{"the registry is started on a loopback port before the cluster", strings.Contains(calls, "run -d --restart=always -p 127.0.0.1:5001:5000 -v gt-registry-data:/var/lib/registry -e REGISTRY_STORAGE_DELETE_ENABLED=true --name gt-registry registry:2") && before(calls, "docker run -d", "kind create cluster")},
		{"kind lists clusters and the cluster exists before the chart is installed", strings.Contains(calls, "kind get clusters") && before(calls, "kind create cluster", "helm upgrade --install")},
		{"nodes get the registry mirror and the pool layout is checked with an exact label query", strings.Contains(hosts, `server = "http://gt-registry:5000"`) && strings.Contains(calls, "get nodes -l gt.dev/pool")},
		{"the kind config maps nodePort 30443 to hostPort 28443 on 127.0.0.1", strings.Contains(cfg, "hostPort: 28443") && strings.Contains(cfg, "containerPort: 30443") && strings.Contains(cfg, "listenAddress: 127.0.0.1")},
		{"the kind config pins the API server to 127.0.0.1:28444 and enables containerd config_path", strings.Contains(cfg, `apiServerAddress: "127.0.0.1"`) && strings.Contains(cfg, "apiServerPort: 28444") && strings.Contains(cfg, `config_path = "/etc/containerd/certs.d"`)},
		{"the kind config has a control plane and two workers, with the port mapping on the control-plane", strings.Count(cfg, "\n- role:") == 3 && strings.Count(cfg, "\n- role: worker") == 2 && strings.Count(cfg, "hostPort:") == 1 && controlPlaneHostPorts(cfg) == 1},
		{"the worker pools are labeled and the sandbox pool is tainted NoSchedule", strings.Count(cfg, "\n    gt.dev/pool: core\n") == 1 && strings.Count(cfg, "\n    gt.dev/pool: sandbox\n") == 1 && strings.Contains(cfg, "      - key: gt.dev/pool\n        value: sandbox\n        effect: NoSchedule") && strings.Count(cfg, "effect:") == 1},
		{"the agent-sandbox manifest is downloaded from the pinned release, applied from the verified copy, and its digest recorded", hasCall(calls, "curl", "agent-sandbox/releases/download/v1.0.7/sandbox.yaml") && strings.Contains(calls, "kubectl apply -f "+manifest) && digestOK},
		{"the OpenShell chart is pinned to 0.1.12 with the kind values file, the NodePort follows it, and priority classes precede it", hasCall(calls, "helm upgrade", "--version 0.1.12") && hasCall(calls, "helm upgrade", "values/kind.yaml") && strings.Contains(calls, "gateway-nodeport.yaml") && before(calls, "helm upgrade --install", "gateway-nodeport.yaml") && strings.Contains(calls, "priority-classes.yaml") && before(calls, "priority-classes.yaml", "helm upgrade --install")},
		{"the control-plane Services follow the NodePort service and precede gateway registration", strings.Contains(calls, "values/kind/control-plane-services.yaml") && before(calls, "gateway-nodeport.yaml", "values/kind/control-plane-services.yaml") && before(calls, "values/kind/control-plane-services.yaml", "gateway add")},
		{"the client key is converted to PKCS8 through the escaped jsonpath key before k8s is registered", strings.Contains(calls, "pkcs8 -topk8 -nocrypt") && strings.Contains(calls, `['tls\.key']`) && before(calls, "get secret openshell-client-tls", "gateway add") && strings.Contains(calls, "gateway add https://127.0.0.1:28443 --local --name k8s")},
		{"the certificates are written under umask 077 and the mtls directory is mode 700 with its three certificates mode 600", hasCall(calls, "openssl", "UMASK=0077") && mtlsOK},
		{"a run without --register-town prints the providers command from the repository root", strings.Contains(out, "(cd "+h.root+" && XDG_CONFIG_HOME="+s.home+"/.config go run ./cmd/openshell-providers -g k8s)")},
	}
	for _, tc := range checks {
		if !tc.ok {
			t.Errorf("fresh up check failed: %s\noutput tail:\n%s\ncalls tail:\n%s", tc.name, lastLines(out, 40), lastLines(calls, 40))
		}
	}
	if v := freshUpViolations(out, calls, s.home, exists(s.home+"/.kube"), exists(s.home+"/.config/openshell"), len(stages) > 0); len(v) > 0 {
		t.Errorf("fresh up broke absence checks: %v", v)
	}
}

// TestIntegrationKindContextAndPorts holds the context restore and accepted ports.
func TestIntegrationKindContextAndPorts(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	s := newKindScenario(t)
	_, code, calls := s.run(t, h, []string{"STUB_CTX_FLIP=colima-gt-sbx"}, h.up)
	if code != 0 {
		t.Fatalf("up.sh exited %d after a context flip, want 0", code)
	}
	if got := strings.TrimSpace(readFile(s.state + "/ctx")); got != "desktop-linux" {
		t.Errorf("docker context = %q, want desktop-linux", got)
	}
	if n := strings.Count(calls, "docker context use"); n != 1 || !strings.Contains(calls, "context use desktop-linux") {
		t.Errorf("docker context use in %d calls, want one restore to desktop-linux:\n%s", n, calls)
	}
	for _, port := range []string{"1", "65535"} {
		s := newKindScenario(t)
		writeStateFile(s.state+"/colima-running", "")
		_, code, _ := s.run(t, h, []string{"GT_K8S_API_PORT=" + port}, h.up)
		if code != 0 {
			t.Fatalf("up.sh exited %d with GT_K8S_API_PORT=%s, want 0", code, port)
		}
		cfg := readFileOr(s.state+"/kind-config.yaml", "")
		if !strings.Contains(cfg, "apiServerPort: "+port) {
			t.Errorf("kind config lacks apiServerPort: %s:\n%s", port, cfg)
		}
		if strings.Contains(cfg, "__API_PORT__") {
			t.Errorf("kind config still holds __API_PORT__ with GT_K8S_API_PORT=%s:\n%s", port, cfg)
		}
		if !strings.Contains(cfg, "hostPort: 28443") {
			t.Errorf("kind config lacks hostPort: 28443 with GT_K8S_API_PORT=%s:\n%s", port, cfg)
		}
	}
}
