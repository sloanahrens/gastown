package cmd

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/tmux"
)

func TestSessionBackendForAgentFollowsTheSeat(t *testing.T) {
	t.Parallel()
	host := tmux.NewTmuxWithSocket("gt-test")
	ts := config.NewTownSettings()
	ts.PolecatPool = &config.PolecatPool{Seats: map[string]config.SeatConfig{
		"claude-haiku":           {Cap: 1},
		"deepseek-flash-sandbox": {Cap: 1, Backend: config.BackendOpenShell, Sandbox: "polecat-default"},
	}}
	ts.Sandboxes = map[string]config.SandboxProfile{"polecat-default": {Gateway: "openshell", Image: "gastown-polecat:dev", Policy: "deploy/polecat/policy.yaml", Providers: []string{"deepseek"}, ForgejoHost: "forgejo.internal"}}
	town := t.TempDir()

	b, err := sessionBackendForAgent(ts, town, "claude-haiku", host)
	if err != nil || b.Name() != session.BackendTmux || b.Tmux() != host {
		t.Fatalf("tmux seat: %v %v", b, err)
	}
	b, err = sessionBackendForAgent(ts, town, "", host)
	if err != nil || b.Name() != session.BackendTmux {
		t.Fatalf("no agent: %v %v", b, err)
	}
	b, err = sessionBackendForAgent(ts, town, "not-a-seat", host)
	if err != nil || b.Name() != session.BackendTmux {
		t.Fatalf("agent without a seat: %v %v", b, err)
	}

	if _, err := sessionBackendForAgentWith(func(seat, backend string, p session.Profile, townRoot string, host *tmux.Tmux) (session.Backend, error) {
		return session.ResolveWith(nil, seat, backend, p, townRoot, host)
	}, ts, town, "deepseek-flash-sandbox", host); err == nil || !strings.Contains(err.Error(), "not linked") {
		t.Fatalf("openshell seat without the implementation: err = %v", err)
	}
	var got session.Profile
	resolve := func(seat, backend string, p session.Profile, townRoot string, host *tmux.Tmux) (session.Backend, error) {
		return session.ResolveWith(func(_ string, p session.Profile) (session.Backend, error) {
			got = p
			return session.NewTmuxBackend(host), nil
		}, seat, backend, p, townRoot, host)
	}
	if _, err := sessionBackendForAgentWith(resolve, ts, town, "deepseek-flash-sandbox", host); err != nil {
		t.Fatal(err)
	}
	if got.Name != "polecat-default" || got.Image != "gastown-polecat:dev" || got.Gateway != "openshell" || got.ControlPlaneHost != "host.docker.internal" || got.ForgejoHost != "forgejo.internal" || strings.Join(got.Providers, ",") != "deepseek" {
		t.Fatalf("profile handed to the backend = %+v", got)
	}
	if got.Driver != config.SandboxDriverDocker {
		t.Fatalf("Driver = %q, want the docker default", got.Driver)
	}

	ts.Sandboxes["polecat-default"] = config.SandboxProfile{
		Image:         "i",
		Policy:        "p.yaml",
		Driver:        config.SandboxDriverKubernetes,
		NodeSelector:  map[string]string{"gt.dev/pool": "sandbox"},
		Tolerations:   []config.SandboxToleration{{Key: "gt.dev/sandbox", Operator: "Exists", Effect: "NoSchedule"}},
		PriorityClass: "gt-sandbox",
		RuntimeClass:  "gvisor",
		Requests:      &config.SandboxResources{CPU: "1", Memory: "2Gi"},
		Limits:        &config.SandboxResources{CPU: "2", Memory: "4Gi"},
	}
	if _, err := sessionBackendForAgentWith(resolve, ts, town, "deepseek-flash-sandbox", host); err != nil {
		t.Fatal(err)
	}
	if got.Driver != session.DriverKubernetes {
		t.Fatalf("Driver = %q, want session.DriverKubernetes: the two constants must agree", got.Driver)
	}
	if got.NodeSelector["gt.dev/pool"] != "sandbox" || len(got.Tolerations) != 1 ||
		got.Tolerations[0].Effect != "NoSchedule" || got.PriorityClass != "gt-sandbox" || got.RuntimeClass != "gvisor" ||
		got.Requests == nil || *got.Requests != (config.SandboxResources{CPU: "1", Memory: "2Gi"}) ||
		got.Limits == nil || *got.Limits != (config.SandboxResources{CPU: "2", Memory: "4Gi"}) {
		t.Fatalf("profile handed to the backend = %+v: the kubernetes fields must survive the conversion", got)
	}
}

// A kubernetes sandbox profile's cache claim reaches the profile the resolver is
// handed, so the driver config can mount it (gt-zl804 call site).
func TestSessionBackendForAgentCarriesTheCacheClaim(t *testing.T) {
	t.Parallel()
	host := tmux.NewTmuxWithSocket("gt-test")
	ts := config.NewTownSettings()
	ts.PolecatPool = &config.PolecatPool{Seats: map[string]config.SeatConfig{
		"deepseek-flash-sandbox-k8s": {Cap: 1, Backend: config.BackendOpenShell, Sandbox: "polecat-k8s"},
	}}
	ts.Sandboxes = map[string]config.SandboxProfile{"polecat-k8s": {
		Image:                "gastown-polecat:dev",
		Policy:               "deploy/polecat/policy.yaml",
		Driver:               config.SandboxDriverKubernetes,
		KubernetesCacheClaim: "gt-shared-cache",
	}}
	var got session.Profile
	resolve := func(seat, backend string, p session.Profile, townRoot string, host *tmux.Tmux) (session.Backend, error) {
		return session.ResolveWith(func(_ string, p session.Profile) (session.Backend, error) {
			got = p
			return session.NewTmuxBackend(host), nil
		}, seat, backend, p, townRoot, host)
	}
	if _, err := sessionBackendForAgentWith(resolve, ts, t.TempDir(), "deepseek-flash-sandbox-k8s", host); err != nil {
		t.Fatal(err)
	}
	if got.KubernetesCacheClaim != "gt-shared-cache" {
		t.Fatalf("KubernetesCacheClaim = %q handed to the resolver, want the profile's claim", got.KubernetesCacheClaim)
	}
}

// The profile's forgejo_per_seat reaches the session profile the resolver is
// handed, and an unset value arrives false (gt-qxgxom call site).
func TestSessionBackendForAgentCarriesForgejoPerSeat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		set  bool
		want bool
	}{
		{"unset arrives false", false, false},
		{"set arrives true", true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := tmux.NewTmuxWithSocket("gt-test")
			ts := config.NewTownSettings()
			ts.PolecatPool = &config.PolecatPool{Seats: map[string]config.SeatConfig{
				"deepseek-flash-sandbox": {Cap: 1, Backend: config.BackendOpenShell, Sandbox: "polecat-default"},
			}}
			ts.Sandboxes = map[string]config.SandboxProfile{"polecat-default": {
				Gateway:        "openshell",
				Image:          "gastown-polecat:dev",
				Policy:         "deploy/polecat/policy.yaml",
				Providers:      []string{"deepseek", "forgejo-polecat"},
				ForgejoPerSeat: tc.set,
			}}
			var got session.Profile
			resolve := func(seat, backend string, p session.Profile, townRoot string, host *tmux.Tmux) (session.Backend, error) {
				return session.ResolveWith(func(_ string, p session.Profile) (session.Backend, error) {
					got = p
					return session.NewTmuxBackend(host), nil
				}, seat, backend, p, townRoot, host)
			}
			if _, err := sessionBackendForAgentWith(resolve, ts, t.TempDir(), "deepseek-flash-sandbox", host); err != nil {
				t.Fatal(err)
			}
			if got.ForgejoPerSeat != tc.want {
				t.Fatalf("ForgejoPerSeat = %v handed to the resolver, want %v", got.ForgejoPerSeat, tc.want)
			}
		})
	}
}

// The profile's bead_access reaches the session profile the resolver is handed,
// and an unset value arrives as the files default (gt-1m0kb call site).
func TestSessionBackendForAgentCarriesBeadAccess(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		set  string
		want string
	}{
		{"unset arrives as the files default", "", config.SandboxBeadAccessFiles},
		{"dolt is carried", config.SandboxBeadAccessDolt, config.SandboxBeadAccessDolt},
		{"files is carried", config.SandboxBeadAccessFiles, config.SandboxBeadAccessFiles},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := tmux.NewTmuxWithSocket("gt-test")
			ts := config.NewTownSettings()
			ts.PolecatPool = &config.PolecatPool{Seats: map[string]config.SeatConfig{
				"deepseek-flash-sandbox": {Cap: 1, Backend: config.BackendOpenShell, Sandbox: "polecat-default"},
			}}
			ts.Sandboxes = map[string]config.SandboxProfile{"polecat-default": {
				Image:      "gastown-polecat:dev",
				Policy:     "deploy/polecat/policy.yaml",
				BeadAccess: tc.set,
			}}
			var got session.Profile
			resolve := func(seat, backend string, p session.Profile, townRoot string, host *tmux.Tmux) (session.Backend, error) {
				return session.ResolveWith(func(_ string, p session.Profile) (session.Backend, error) {
					got = p
					return session.NewTmuxBackend(host), nil
				}, seat, backend, p, townRoot, host)
			}
			if _, err := sessionBackendForAgentWith(resolve, ts, t.TempDir(), "deepseek-flash-sandbox", host); err != nil {
				t.Fatal(err)
			}
			if got.BeadAccess != tc.want {
				t.Fatalf("BeadAccess = %q handed to the resolver, want %q", got.BeadAccess, tc.want)
			}
		})
	}
}
