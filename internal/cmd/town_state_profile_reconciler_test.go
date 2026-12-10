package cmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemon"
)

// TestTownStateProfileCheckNamesALiveReconciler: the profile writes shadow true
// for the reconciler, and --check reads it back. A loader that reports the
// reconciler live (shadow false) exits 1 and names the shadow setting, while a
// profiled file passes.
func TestTownStateProfileCheckNamesALiveReconciler(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		live bool
	}{
		{"live reconciler", true},
		{"profiled file", false},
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
			if tc.live {
				read := daemon.ReadPatrolConfig
				env.readPatrols = func(root string) (*daemon.DaemonPatrolConfig, error) {
					cfg, err := read(root)
					if err != nil {
						return nil, err
					}
					shadow := false
					cfg.Patrols.Reconciler = &config.ReconcilerConfig{Shadow: &shadow}
					return cfg, nil
				}
			}
			err := runTownStateProfileIn(env)
			if !tc.live {
				if err != nil {
					t.Fatalf("--check on the profiled file = %v, want exit 0", err)
				}
				return
			}
			var exitErr *ExitCodeError
			if !errors.As(err, &exitErr) || exitErr.Code != 1 {
				t.Fatalf("--check with a live reconciler = %v, want exit 1", err)
			}
			if want := path + ": daemon.patrols.reconciler.shadow"; !strings.Contains(out.String(), want) {
				t.Errorf("--check output %q does not list %q", out.String(), want)
			}
		})
	}
}
