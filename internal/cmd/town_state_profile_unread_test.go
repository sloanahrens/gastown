package cmd

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestUnreadPatrolSwitches: a profiled patrol key is listed when the daemon
// would still run it with its own block disabled and the table does not name
// it. The empty table names none, so the four keys IsPatrolEnabled never reads
// are listed; the production table names them all.
func TestUnreadPatrolSwitches(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		readElsewhere map[string]string
		want          []string
	}{
		{"empty table", map[string]string{}, []string{"cluster_drift", "dolt_server", "reconciler", "update"}},
		{"production table", patrolSwitchReadElsewhere, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := unreadPatrolSwitches(tc.readElsewhere); !slices.Equal(got, tc.want) {
				t.Errorf("unreadPatrolSwitches(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// TestTownStateProfileCheckNamesAnUnreadSwitch: --check over a profiled file
// exits 1 and names daemon.patrols.reconciler.enabled when the table does not
// name the reconciler; with the production table it exits 0.
func TestTownStateProfileCheckNamesAnUnreadSwitch(t *testing.T) {
	t.Parallel()
	unlisted := maps.Clone(patrolSwitchReadElsewhere)
	delete(unlisted, "reconciler")
	cases := []struct {
		name          string
		readElsewhere map[string]string
		wantErr       bool
	}{
		{"reconciler unlisted", unlisted, true},
		{"production table", patrolSwitchReadElsewhere, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, path := writeProfileTown(t, profileTestSettings)
			if err := runTownStateProfileIn(newProfileEnv(town, &bytes.Buffer{})); err != nil {
				t.Fatalf("write: %v", err)
			}
			var out bytes.Buffer
			env := newProfileEnv(town, &out)
			env.check = true
			env.readElsewhere = tc.readElsewhere
			err := runTownStateProfileIn(env)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("--check on the profiled file = %v, want exit 0", err)
				}
				return
			}
			var exitErr *ExitCodeError
			if !errors.As(err, &exitErr) || exitErr.Code != 1 {
				t.Fatalf("--check with the reconciler unlisted = %v, want exit 1", err)
			}
			if want := path + ": daemon.patrols.reconciler.enabled"; !strings.Contains(out.String(), want) {
				t.Errorf("--check output %q does not list %q", out.String(), want)
			}
		})
	}
}
