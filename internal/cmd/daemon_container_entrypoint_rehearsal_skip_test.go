package cmd

import (
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// entrySkipOnePatrolOn is the patrol config with one patrol still on: the
// wisp reaper, with every other patrol and the supervisor off.
func entrySkipOnePatrolOn(t *testing.T) *config.DaemonPatrolConfig {
	cfg := entryProfiledConfig(t)
	cfg.Patrols.WispReaper.Enabled = true
	return cfg
}

// A profiled rehearsal start execs the daemon with the bd handshake and the start
// check's build checkout skipped. A start without the flag execs it as it does
// today, whatever the patrol config says, and the environment the daemon is
// exec'd with is the same in every row.
func TestEntrySkipExecs(t *testing.T) {
	t.Parallel()
	start := [][]string{
		{"git", "config", "--global", "user.name", "daemon"},
		{"git", "config", "--global", "user.email", "daemon@example.invalid"},
	}
	wantEnv := []string{omTokenEnv + "=" + omTokenFixture}
	for _, tc := range []struct {
		name      string
		rehearsal bool
		patrols   func(*testing.T) *config.DaemonPatrolConfig
		exec      []string
	}{
		{
			name:      "rehearsal profiled",
			rehearsal: true,
			patrols:   entryProfiledConfig,
			exec:      []string{entrypointBin, "daemon", "run", "--skip-bd-handshake", "--skip-build-checkout"},
		},
		{
			name:    "flag unset with all patrols off",
			patrols: entryProfiledConfig,
			exec:    []string{entrypointBin, "daemon", "run"},
		},
		{
			name:    "flag unset with one patrol on",
			patrols: entrySkipOnePatrolOn,
			exec:    []string{entrypointBin, "daemon", "run"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := townRig()
			r.patrols = tc.patrols(t)
			r.omTokenFile = "/run/secrets/om-token"
			r.files = map[string]string{r.omTokenFile: omTokenFixture}
			e := r.entrypoint()
			e.rehearsal = tc.rehearsal
			want := append(append([][]string{}, start...), tc.exec)
			if err := runContainerEntrypoint(e); err != nil || !reflect.DeepEqual(r.calls, want) {
				t.Errorf("err %v, commands %v; want %v", err, r.calls, want)
			}
			if !reflect.DeepEqual(r.execEnv, wantEnv) {
				t.Errorf("daemon environment additions = %d entries, want exactly the om token entry (values not printed)", len(r.execEnv))
			}
		})
	}
}

// The argument a rehearsal start execs is one gt daemon run registers, so the
// daemon accepts it: the exec argv's last element, without its dashes, names a
// flag daemonRunCmd defines.
func TestEntrySkipFlagIsOneDaemonRunReads(t *testing.T) {
	t.Parallel()
	r := townRig()
	r.patrols = entryProfiledConfig(t)
	e := r.entrypoint()
	e.rehearsal = true
	if err := runContainerEntrypoint(e); err != nil {
		t.Fatalf("profiled rehearsal start: %v", err)
	}
	if len(r.calls) == 0 {
		t.Fatal("the start ran no command; want the daemon exec")
	}
	argv := r.calls[len(r.calls)-1]
	name := strings.TrimLeft(argv[len(argv)-1], "-")
	if daemonRunCmd.Flags().Lookup(name) == nil {
		t.Fatalf("exec argv %v ends with --%s, which gt daemon run does not register", argv, name)
	}
}
