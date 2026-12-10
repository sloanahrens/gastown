package cmd

import (
	"reflect"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/config"
)

// The flag is a bool named by k8sdaemon.RehearsalFlag without its dashes, default false.
func TestEntryRehearsalFlagIsRegistered(t *testing.T) {
	t.Parallel()
	name := strings.TrimLeft(k8sdaemon.RehearsalFlag, "-")
	if f := newDaemonContainerEntrypointCmd(nil).Flags().Lookup(name); f == nil || f.Value.Type() != "bool" || f.DefValue != "false" {
		t.Fatalf("--%s is not a bool flag defaulting to false", name)
	}
}

// Unset, or set over a profiled town, the start runs the same commands; set, the
// daemon exec adds the bd handshake skip and the build-checkout skip
// (TestEntrySkipExecs).
func TestEntryRehearsalFlagAddsTheTwoSkips(t *testing.T) {
	t.Parallel()
	start := [][]string{
		{"git", "config", "--global", "user.name", "daemon"},
		{"git", "config", "--global", "user.email", "daemon@example.invalid"},
	}
	for _, set := range []bool{false, true} {
		r := townRig()
		exec := []string{entrypointBin, "daemon", "run"}
		if set {
			// A rehearsal starts only a profiled town (TestEntryProfiledRefuses).
			r.patrols = entryProfiledConfig(t)
			exec = append(exec, "--"+skipBDHandshakeFlag, "--"+skipBuildCheckoutFlag)
		}
		want := append(append([][]string{}, start...), exec)
		e := r.entrypoint()
		e.rehearsal = set
		if err := runContainerEntrypoint(e); err != nil || !reflect.DeepEqual(r.calls, want) {
			t.Errorf("rehearsal=%v: err %v, commands %v, want %v", set, err, r.calls, want)
		}
	}
}

// --rehearsal beside --scratch-town is refused before any command, install or exec
// runs, whether or not the town is installed, and the error names both flags.
func TestEntryRehearsalRefusesScratch(t *testing.T) {
	t.Parallel()
	rehearsal := strings.TrimLeft(k8sdaemon.RehearsalFlag, "-")
	for _, rig := range []func() *entrypointRig{scratchRig, townRig} {
		r := rig()
		r.scratch = true
		e := r.entrypoint()
		e.rehearsal = true
		err := runContainerEntrypoint(e)
		for _, want := range []string{"--" + rehearsal, "--" + config.ScratchTownFlag, "nothing was started"} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want a refusal containing %q", err, want)
			}
		}
		if len(r.calls) != 0 || len(r.installs) != 0 {
			t.Errorf("ran %v, installs %v; want none", r.calls, r.installs)
		}
	}
}

// The flag reaches the refusal through the command and the real call site, which
// refuses before it reads the environment.
func TestEntryRehearsalFlagReachesTheRefusal(t *testing.T) {
	t.Parallel()
	c := newDaemonContainerEntrypointCmd(runDaemonContainerEntrypoint)
	c.SetArgs([]string{"--" + strings.TrimLeft(k8sdaemon.RehearsalFlag, "-"), "--" + config.ScratchTownFlag})
	c.SilenceUsage, c.SilenceErrors = true, true
	if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "nothing was started") {
		t.Fatalf("err = %v, want the rehearsal refusal", err)
	}
}
