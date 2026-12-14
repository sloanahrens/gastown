package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestDeployAllRigDirectivesCallsEveryRig(t *testing.T) {
	t.Parallel()
	var deployed []string
	// mayor has a repo too: only the town-level skip keeps it out.
	if err := deployAllRigDirectives("/gt",
		func(string) ([]string, error) { return []string{"gastown", "beads", "docs", "mayor"}, nil },
		func(p string) (bool, error) { return !strings.Contains(p, "docs"), nil },
		func(_, rig string) ([]string, error) { deployed = append(deployed, rig); return nil, nil },
		func(string, ...any) {}); err != nil || !slices.Equal(deployed, []string{"gastown", "beads"}) {
		t.Errorf("deployed = %v, err = %v; want gastown and beads, no error", deployed, err)
	}
}

func TestDeployAllRigDirectivesGoesPastAFailedRig(t *testing.T) {
	t.Parallel()
	stat := map[string]error{"/gt/beta/.repo.git": errors.New("stat boom")}
	deployErr := map[string]error{"alpha": errors.New("deploy boom")}
	var deployed, logs []string
	want := []string{"warning: rig alpha directives not deployed: deploy boom; the previous town copy stays", "warning: rig beta directives not deployed: stat boom; the previous town copy stays"}
	if err := deployAllRigDirectives("/gt",
		func(string) ([]string, error) { return []string{"alpha", "beta", "gamma"}, nil },
		func(p string) (bool, error) { return stat[p] == nil, stat[p] },
		func(_, rig string) ([]string, error) { deployed = append(deployed, rig); return nil, deployErr[rig] },
		func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }); err != nil ||
		!slices.Equal(deployed, []string{"alpha", "gamma"}) || !slices.Equal(logs, want) {
		t.Errorf("deployed = %v, err = %v, logs = %q; want alpha and gamma deployed, no error, and one warning per failed rig", deployed, err, logs)
	}
}

func TestDeployAllRigDirectivesSkipsAPlainFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		statErr, deployErr error
		wantDeployed       []string
	}{
		{"plain file in town root", nil, nil, []string{"alpha", "beta"}},
		{"check error other than ENOTDIR", errors.New("stat boom"), nil, nil},
		{"deploy error wrapping ENOTDIR", nil, &fs.PathError{Op: "stat", Path: "/gt/alpha/.repo.git", Err: syscall.ENOTDIR}, []string{"alpha", "beta"}},
	} {
		var deployed, logs []string
		err := deployAllRigDirectives("/gt",
			func(string) ([]string, error) { return []string{"power-state", "alpha", "beta"}, nil },
			func(p string) (bool, error) {
				if p == "/gt/power-state/.repo.git" {
					return false, &fs.PathError{Op: "stat", Path: p, Err: syscall.ENOTDIR}
				}
				return tc.statErr == nil, tc.statErr
			},
			func(_, rig string) ([]string, error) { deployed = append(deployed, rig); return nil, tc.deployErr },
			func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
		if err != nil || !slices.Equal(deployed, tc.wantDeployed) || (len(logs) > 0) != (tc.statErr != nil || tc.deployErr != nil) || (len(logs) > 0 && !strings.Contains(logs[0], "rig alpha")) {
			t.Errorf("%s: deployed = %v, err = %v, logs = %q; want deployed %v", tc.name, deployed, err, logs, tc.wantDeployed)
		}
	}
}

func TestDeployAllRigDirectivesRefusesAnUnlistableTown(t *testing.T) {
	t.Parallel()
	errList, calls := errors.New("permission denied"), 0
	if err := deployAllRigDirectives("/gt",
		func(string) ([]string, error) { return nil, errList },
		func(string) (bool, error) { calls++; return true, nil },
		func(_, _ string) ([]string, error) { calls++; return nil, nil },
		func(string, ...any) { calls++ }); !errors.Is(err, errList) || !strings.Contains(err.Error(), "/gt") || calls != 0 {
		t.Errorf("err = %v after %d calls; want the listing error naming /gt and no call", err, calls)
	}
}
