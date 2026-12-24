package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/git/gitfake"
	"github.com/steveyegge/gastown/internal/rig"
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

// seedDirectiveTown makes rigName's town directive layer with old bytes.
func seedDirectiveTown(t *testing.T, townRoot, rigName string) string {
	t.Helper()
	dir := filepath.Join(townRoot, rigName, ".gastown", "directives")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "_common.md")
	if err := os.WriteFile(path, []byte("old rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRigDirectiveDeployerPinsGastownToTheBuildCommit: gastown deploys the
// binary's build commit even with main ahead of it, another rig reads its
// main, and a missing built commit or build-commit error returns an error for
// gastown leaving the town copy unchanged, never falling back to main.
func TestRigDirectiveDeployerPinsGastownToTheBuildCommit(t *testing.T) {
	t.Parallel()
	const relPath = ".gastown/directives/_common.md"
	errBuild := errors.New("the binary records no vcs.revision")
	for _, tc := range []struct {
		name, rig, mainBytes string
		buildCommit          func() (string, error) // nil: use the repo's built commit
		want                 string                 // town copy after deploy
		wantErr              error
	}{
		{name: "gastown reads the built commit while main is ahead", rig: "gastown", mainBytes: "gastown main ahead rules\n", want: "rolled rules\n"},
		{name: "another rig reads its main", rig: "beads", mainBytes: "beads main rules\n", want: "beads main rules\n"},
		{name: "built commit the repo does not hold", rig: "gastown", mainBytes: "main ahead rules\n", buildCommit: func() (string, error) { return "2222222222222222222222222222222222222222", nil }, want: "old rules\n", wantErr: git.ErrRefNotFound},
		{name: "build commit cannot be named", rig: "gastown", mainBytes: "main ahead rules\n", buildCommit: func() (string, error) { return "", errBuild }, want: "old rules\n", wantErr: errBuild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := gitfake.New()
			townRoot := t.TempDir()
			repoDir := filepath.Join(townRoot, tc.rig, ".repo.git")
			f.InitBare(t, repoDir)
			built := f.Commit(t, repoDir, "main", "built", map[string]string{relPath: "rolled rules\n"})
			ahead := f.Commit(t, repoDir, "main", "ahead", map[string]string{relPath: tc.mainBytes})
			f.SetRef(t, repoDir, "refs/remotes/origin/main", ahead)
			file := seedDirectiveTown(t, townRoot, tc.rig)
			buildCommit := tc.buildCommit
			if buildCommit == nil {
				buildCommit = func() (string, error) { return built, nil }
			}
			deploy := rigDirectiveDeployer(func(p string) rig.RepoFileReader { return f.Open(p) }, buildCommit)
			got, err := deploy(townRoot, tc.rig)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || len(got) != 0 {
					t.Fatalf("deploy = %q, %v; want an error wrapping %v and no paths", got, err, tc.wantErr)
				}
			} else if err != nil || !slices.Equal(got, []string{file}) {
				t.Fatalf("deploy = %q, %v; want %q written", got, err, file)
			}
			if b, rerr := os.ReadFile(file); rerr != nil || string(b) != tc.want {
				t.Errorf("_common.md = %q, %v; want %q", b, rerr, tc.want)
			}
		})
	}
}
