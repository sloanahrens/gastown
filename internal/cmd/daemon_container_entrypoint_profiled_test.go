package cmd

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/townstate"
)

// entryProfiledConfig is the patrol config `gt town state profile --rehearsal`
// writes for a daemon document with no patrols of its own: every patrol off and
// no supervisor, decoded through the same type the daemon reads.
func entryProfiledConfig(t *testing.T) *config.DaemonPatrolConfig {
	t.Helper()
	out, _, err := townstate.RehearsalDaemonProfile([]byte(`{"patrols":{}}`), profilePatrolKeys())
	if err != nil {
		t.Fatalf("profiling an empty daemon document: %v", err)
	}
	var cfg config.DaemonPatrolConfig
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatalf("decoding the profiled daemon document: %v", err)
	}
	return &cfg
}

// A rehearsal refuses before any command runs unless its settings show nothing
// can run: each patrol still on and a supervisor are named, along with
// "nothing was started" and the profile command. A profiled town starts as it
// does today, and with the flag unset the settings are never read. A profiled
// rehearsal starts the daemon with the bd handshake and build checkout skipped
// (TestEntrySkipExecs).
func TestEntryProfiledRefuses(t *testing.T) {
	t.Parallel()
	start := [][]string{
		{"git", "config", "--global", "user.name", "daemon"},
		{"git", "config", "--global", "user.email", "daemon@example.invalid"},
		{entrypointBin, "daemon", "run"},
	}
	skipStart := [][]string{
		{"git", "config", "--global", "user.name", "daemon"},
		{"git", "config", "--global", "user.email", "daemon@example.invalid"},
		{entrypointBin, "daemon", "run", "--" + skipBDHandshakeFlag, "--" + skipBuildCheckoutFlag},
	}
	oneOn := func(t *testing.T) *config.DaemonPatrolConfig {
		cfg := entryProfiledConfig(t)
		cfg.Patrols.WispReaper.Enabled = true
		return cfg
	}
	twoOn := func(t *testing.T) *config.DaemonPatrolConfig {
		cfg := oneOn(t)
		cfg.Patrols.DoctorDog.Enabled = true
		return cfg
	}
	for _, tc := range []struct {
		name      string
		patrols   func(*testing.T) *config.DaemonPatrolConfig
		patrolErr error
		rehearsal bool
		// wantOn are the settings the refusal must name; wantErr the other
		// text it must carry. Either non-nil means the start is refused.
		wantOn  []string
		wantErr []string
		// wantOff are settings the refusal must not name.
		wantOff []string
	}{
		{
			name:      "one patrol on",
			patrols:   oneOn,
			rehearsal: true,
			wantOn:    []string{"daemon.patrols.wisp_reaper.enabled"},
			wantOff:   []string{"daemon.patrols.doctor_dog.enabled", "daemon.supervisor"},
		},
		{
			name:      "two patrols on",
			patrols:   twoOn,
			rehearsal: true,
			wantOn:    []string{"daemon.patrols.wisp_reaper.enabled", "daemon.patrols.doctor_dog.enabled"},
			wantOff:   []string{"daemon.supervisor"},
		},
		{
			name: "supervisor set",
			patrols: func(t *testing.T) *config.DaemonPatrolConfig {
				cfg := entryProfiledConfig(t)
				cfg.Supervisor = "launchd"
				return cfg
			},
			rehearsal: true,
			wantOn:    []string{"daemon.supervisor"},
			wantOff:   []string{"daemon.patrols.wisp_reaper.enabled", "daemon.patrols.doctor_dog.enabled"},
		},
		{
			name:      "no patrol config",
			patrols:   func(*testing.T) *config.DaemonPatrolConfig { return nil },
			rehearsal: true,
			wantErr:   []string{"no patrol config"},
		},
		{
			name:      "unreadable patrol config",
			patrols:   func(*testing.T) *config.DaemonPatrolConfig { return nil },
			patrolErr: errors.New("permission denied"),
			rehearsal: true,
			wantErr:   []string{"permission denied"},
		},
		{
			name:      "profiled",
			patrols:   entryProfiledConfig,
			rehearsal: true,
		},
		{
			name:      "flag unset with a patrol on",
			patrols:   oneOn,
			patrolErr: errors.New("the check read the config"),
			rehearsal: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := townRig()
			r.patrols = tc.patrols(t)
			r.patrolErr = tc.patrolErr
			e := r.entrypoint()
			e.rehearsal = tc.rehearsal
			err := runContainerEntrypoint(e)
			if tc.wantOn == nil && tc.wantErr == nil {
				want := start
				if tc.rehearsal {
					want = skipStart
				}
				if err != nil || !reflect.DeepEqual(r.calls, want) {
					t.Fatalf("rehearsal=%v: err %v, commands %v; want the start %v", tc.rehearsal, err, r.calls, want)
				}
				return
			}
			if err == nil {
				t.Fatalf("started with %v still on; commands %v", tc.wantOn, r.calls)
			}
			must := append(append(append([]string{}, tc.wantOn...), tc.wantErr...), "nothing was started")
			if tc.wantOn != nil {
				// Only settings still on are told how to write the profile.
				must = append(must, "gt town state profile --rehearsal")
			}
			for _, want := range must {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to name %q", err, want)
				}
			}
			for _, off := range tc.wantOff {
				if strings.Contains(err.Error(), off) {
					t.Errorf("err = %v, want it not to name %q", err, off)
				}
			}
			if len(r.calls) != 0 {
				t.Errorf("ran %v; want nothing", r.calls)
			}
		})
	}
}
