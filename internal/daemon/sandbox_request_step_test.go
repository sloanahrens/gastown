package daemon

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/session"
)

const requestStepSeat = "gt-abc"

// requestStepRig is a daemon whose session probe, marker read and kubectl runner
// are fakes, over a town under t.TempDir().
type requestStepRig struct {
	d     *Daemon
	tm    *fakeTmux
	cli   *fakeCLI
	logs  *bytes.Buffer
	asked []string // gateway|name of each marker question
	ended bool     // the marker answer
}

// newRequestStepRig builds a rig whose daemon reads env for the container mode
// the kubeconfig is chosen by.
func newRequestStepRig(t *testing.T, env map[string]string) *requestStepRig {
	t.Helper()
	clk := clockwork.NewFakeClockAt(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
	r := &requestStepRig{tm: newFakeTmux(clk), cli: newFakeCLI(nil), logs: &bytes.Buffer{}, ended: true}
	r.d = &Daemon{
		config:  &Config{TownRoot: t.TempDir()},
		logger:  log.New(r.logs, "", 0),
		tmux:    r.tm,
		clock:   clk,
		execCmd: r.cli.run,
		diskMaint: diskMaintSeams{
			getenv:  func(key string) string { return env[key] },
			environ: func() []string { return nil },
		},
		prefixRegistryFn: func() *session.PrefixRegistry {
			reg := session.NewPrefixRegistry()
			for _, p := range [][2]string{{"gt", "gastown"}, {"dv", "devops"}, {"be", "beads"}, {"om", "om"}} {
				reg.Register(p[0], p[1])
			}
			return reg
		},
	}
	r.d.sandboxRequestEndedMarker = func(gateway, name string) (bool, error) {
		r.asked = append(r.asked, gateway+"|"+name)
		return r.ended, nil
	}
	return r
}

// seat writes the record of an ended seat of rig, whose session name is that
// rig's polecat session for polecat, as the openshell backend writes it.
func (r *requestStepRig) seat(t *testing.T, rig, polecat string) {
	t.Helper()
	r.record(t, session.PolecatSessionName(r.d.prefixRegistry().AllRigs()[rig], polecat), rig, polecat)
}

// record writes name as a sandbox record of rig and polecat.
func (r *requestStepRig) record(t *testing.T, name, rig, polecat string) {
	t.Helper()
	rec := session.SandboxRecord{Session: name, Rig: rig, Polecat: polecat, Gateway: "gw", Profile: "p", Image: "i"}
	if err := session.WriteSandboxRecord(r.d.config.TownRoot, rec); err != nil {
		t.Fatalf("WriteSandboxRecord(%s): %v", name, err)
	}
}

// lowers returns the argv of each kubectl patch the rig ran, in call order.
func (r *requestStepRig) lowers() [][]string {
	var out [][]string
	for _, c := range r.cli.recorded() {
		if slices.Contains(c.args, "patch") {
			out = append(out, c.args)
		}
	}
	return out
}

// TestSandboxRequestStepListed drives the heartbeat's own step list entry, so
// removing the entry fails the test.
func TestSandboxRequestStepListed(t *testing.T) {
	t.Parallel()
	i := slices.IndexFunc(heartbeatSteps, func(s heartbeatStep) bool { return s.name == "sandbox-request" })
	if i < 0 {
		t.Fatal("the heartbeat step list has no sandbox-request step")
	}
	if !heartbeatSteps[i].lifecycle {
		t.Error("sandbox-request is not lifecycle, so an E-stopped town would still change seats")
	}
	r := newRequestStepRig(t, nil)
	r.seat(t, "gastown", "abc")
	heartbeatSteps[i].run(r.d)
	if got := r.lowers(); len(got) != 1 {
		t.Fatalf("the listed step lowered %d pods, want 1: %v", len(got), got)
	}
}

// TestSandboxRequestStepBindings drives one ended seat through the step: the
// marker is asked about the seat's gateway and name, and the patch goes to the
// seat's pod through the kubeconfig the disk maintenance reads.
func TestSandboxRequestStepBindings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		env        map[string]string
		kubeconfig func(town string) string
	}{
		{"container", map[string]string{agentconfig.ContainerModeEnv: agentconfig.SupervisorContainer}, agentconfig.ContainerKubeconfigFile},
		{"host", nil, func(town string) string { return filepath.Join(town, filepath.FromSlash(diskMaintHostKubeconfig)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRequestStepRig(t, tc.env)
			r.seat(t, "gastown", "abc")
			r.d.sandboxRequestStep()

			if want := []string{"gw|" + requestStepSeat}; !slices.Equal(r.asked, want) {
				t.Errorf("marker asked %v, want %v", r.asked, want)
			}
			got := r.lowers()
			if len(got) != 1 {
				t.Fatalf("lowered %d pods, want 1: %v", len(got), got)
			}
			args := got[0]
			if len(args) < 2 || args[0] != "--kubeconfig" || args[1] != tc.kubeconfig(r.d.config.TownRoot) {
				t.Errorf("patch ran through %v, want --kubeconfig %s", args, tc.kubeconfig(r.d.config.TownRoot))
			}
			if !slices.Contains(args, "default--"+requestStepSeat) {
				t.Errorf("patch args %v do not name pod default--%s", args, requestStepSeat)
			}
		})
	}
}

// TestSandboxRequestStepEveryRigPrefix lowers an ended seat of every rig by
// its own prefix, naming its pod from that prefix.
func TestSandboxRequestStepEveryRigPrefix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ rig, prefix, polecat string }{
		{"gastown", "gt", "abc"}, {"devops", "dv", "mariner"},
		{"beads", "be", "slit"}, {"om", "om", "furiosa"},
	} {
		t.Run(tc.rig, func(t *testing.T) {
			t.Parallel()
			r := newRequestStepRig(t, nil)
			r.seat(t, tc.rig, tc.polecat)
			r.d.sandboxRequestStep()
			if got := r.lowers(); len(got) != 1 || !slices.Contains(got[0], "default--"+tc.prefix+"-"+tc.polecat) {
				t.Fatalf("lowered %v, want pod default--%s-%s", got, tc.prefix, tc.polecat)
			}
		})
	}
}

// TestSandboxRequestStepRefuses lowers nothing for a seat the pass must leave
// alone: a live session, an unset marker, a name that is not a seat's, or a
// record that cannot be read.
func TestSandboxRequestStepRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r *requestStepRig)
	}{
		{"live session", func(t *testing.T, r *requestStepRig) {
			r.seat(t, "gastown", "abc")
			if err := r.tm.NewSessionWithCommandAndEnv(requestStepSeat, "", "claude", nil); err != nil {
				t.Fatal(err)
			}
		}},
		{"ended marker unset", func(t *testing.T, r *requestStepRig) {
			r.ended = false
			r.seat(t, "gastown", "abc")
		}},
		{"not a seat session", func(t *testing.T, r *requestStepRig) { r.record(t, "other-abc", "gastown", "abc") }},
		{"seat prefix alone", func(t *testing.T, r *requestStepRig) { r.record(t, "gt-", "gastown", "abc") }},
		{"rig not listed", func(t *testing.T, r *requestStepRig) { r.record(t, "nowhere-abc", "nowhere", "abc") }},
		{"empty polecat", func(t *testing.T, r *requestStepRig) { r.record(t, "gt-", "gastown", "") }},
		{"another rig's prefix", func(t *testing.T, r *requestStepRig) { r.record(t, "dv-abc", "gastown", "abc") }},
		{"unreadable record", func(t *testing.T, r *requestStepRig) {
			dir := session.SandboxRegistryDir(r.d.config.TownRoot)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, requestStepSeat+".json"), []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRequestStepRig(t, nil)
			tc.setup(t, r)
			r.d.sandboxRequestStep()
			if got := r.lowers(); len(got) != 0 {
				t.Errorf("lowered %d pods, want none: %v", len(got), got)
			}
		})
	}
}

// TestSandboxRequestStepMemory lowers an ended seat once across two heartbeats.
func TestSandboxRequestStepMemory(t *testing.T) {
	t.Parallel()
	r := newRequestStepRig(t, nil)
	r.seat(t, "gastown", "abc")
	r.d.sandboxRequestStep()
	r.d.sandboxRequestStep()
	if got := r.lowers(); len(got) != 1 {
		t.Errorf("two heartbeats lowered the seat %d times, want once: %v", len(got), got)
	}
}

// TestSandboxRequestStepRetriesFailedLower logs a refused patch by its seat and
// tries it again on the next heartbeat.
func TestSandboxRequestStepRetriesFailedLower(t *testing.T) {
	t.Parallel()
	r := newRequestStepRig(t, nil)
	r.cli.answer = func(cliCall) cliReply {
		return cliReply{stderr: "Error from server (Forbidden): pods/resize is forbidden", code: 1}
	}
	r.seat(t, "gastown", "abc")
	r.d.sandboxRequestStep()
	r.d.sandboxRequestStep()
	if got := r.lowers(); len(got) != 2 {
		t.Errorf("two heartbeats ran the patch %d times, want 2 (a failed lower is retried): %v", len(got), got)
	}
	if want := "seat " + requestStepSeat + ": lowering its CPU request failed"; !strings.Contains(r.logs.String(), want) {
		t.Errorf("log %q does not contain %q", r.logs.String(), want)
	}
}

// TestSandboxRequestStepListFailure lowers nothing when the registry cannot be
// listed, and logs why.
func TestSandboxRequestStepListFailure(t *testing.T) {
	t.Parallel()
	r := newRequestStepRig(t, nil)
	// A file where the registry directory belongs: listing it fails.
	dir := session.SandboxRegistryDir(r.d.config.TownRoot)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r.d.sandboxRequestStep()
	if got := r.lowers(); len(got) != 0 {
		t.Errorf("lowered %d pods with an unlistable registry, want none: %v", len(got), got)
	}
	if !strings.Contains(r.logs.String(), "cannot list the records") {
		t.Errorf("log %q does not say the records could not be listed", r.logs.String())
	}
}

// TestSandboxRequestStepRefusalLoggedOnce logs a refused name once over two heartbeats.
func TestSandboxRequestStepRefusalLoggedOnce(t *testing.T) {
	t.Parallel()
	r := newRequestStepRig(t, nil)
	r.record(t, "other-abc", "gastown", "abc")
	r.d.sandboxRequestStep()
	r.d.sandboxRequestStep()
	if got, n := r.lowers(), strings.Count(r.logs.String(), "seat other-abc"); len(got) != 0 || n != 1 {
		t.Errorf("lowered %v and named the seat %d times in %q, want none and once", got, n, r.logs.String())
	}
}

// TestSandboxRequestStepRefusalRecovers lowers a refused seat once its rig is listed.
func TestSandboxRequestStepRefusalRecovers(t *testing.T) {
	t.Parallel()
	r := newRequestStepRig(t, nil)
	r.record(t, "nw-abc", "nowhere", "abc")
	r.d.sandboxRequestStep()
	r.d.prefixRegistryFn = func() *session.PrefixRegistry {
		reg := session.NewPrefixRegistry()
		reg.Register("nw", "nowhere")
		return reg
	}
	r.d.sandboxRequestStep()
	if got := r.lowers(); len(got) != 1 || !slices.Contains(got[0], "default--nw-abc") {
		t.Fatalf("after the rig was listed, lowered %v, want pod default--nw-abc", got)
	}
}
