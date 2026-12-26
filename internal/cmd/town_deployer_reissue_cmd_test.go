package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// reissueCmdFake records the seams the command calls, in order, and returns the run's scripted answer.
type reissueCmdFake struct {
	t       *testing.T
	calls   []string
	ids     []deployercred.Identity
	stamp   string
	dir     string
	results []identityResult
	runErr  error
}

// failWriter fails every write, so the results cannot be printed.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("write fake: closed") }

// env is the command's env with every seam pointed at f; the run's directory is f.dir.
func (f *reissueCmdFake) env(identity, stamp string, out io.Writer) townDeployerReissueEnv {
	f.results = []identityResult{{id: deployercred.IdentityOps}}
	return townDeployerReissueEnv{
		identity: identity, stamp: stamp, out: out,
		getenv: func(string) string { return "" },
		build: func(dir string) (reissueEnv, deployerreissue.Fetcher, func(string) ([]byte, error), error) {
			f.calls = append(f.calls, "build:"+dir)
			return reissueEnv{}, nil, nil, nil
		},
		makeDir: func() (string, error) {
			f.calls = append(f.calls, "makeDir")
			f.dir = filepath.Join(f.t.TempDir(), "break-glass")
			if err := os.Mkdir(f.dir, 0o700); err != nil {
				f.t.Fatal(err)
			}
			return f.dir, nil
		},
		geteuid:  func() int { return 501 },
		password: func() (func(), error) { return func() {}, nil },
		run: func(_ context.Context, _ reissueEnv, _ deployerreissue.Fetcher, _ func(string) ([]byte, error), dir string, ids []deployercred.Identity, stamp string) ([]identityResult, error) {
			f.calls = append(f.calls, "run:"+dir)
			f.ids, f.stamp = ids, stamp
			return f.results, f.runErr
		},
	}
}

// TestTownDeployerReissueCmdPrints: each identity prints its notAfter or not reissued, and a failing run still prints and returns its error.
func TestTownDeployerReissueCmdPrints(t *testing.T) {
	t.Parallel()
	f := &reissueCmdFake{t: t, runErr: errors.New("run fake: failed")}
	var out bytes.Buffer
	in := f.env("all", "1218", &out)
	f.results = []identityResult{
		{deployercred.IdentityOps, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)},
		{deployercred.IdentityBirdRead, time.Time{}},
		{deployercred.IdentityApply, time.Time{}},
	}
	err := runTownDeployerReissueIn(t.Context(), in)
	want := "gt-deployer-ops notAfter 2027-03-01T00:00:00Z\ngt-bird-read not reissued\ngt-deployer-apply not reissued\n"
	if err == nil || err.Error() != "run fake: failed" || out.String() != want {
		t.Errorf("runTownDeployerReissueIn = %v, output %q; want the run error and output %q", err, out.String(), want)
	}
}

// TestTownDeployerReissueCmdIdentities: --identity maps to its identities, all to ops, bird-read, apply in order and never policy, and --stamp reaches the run unchanged.
func TestTownDeployerReissueCmdIdentities(t *testing.T) {
	t.Parallel()
	ops, bird, apply, policy := deployercred.IdentityOps, deployercred.IdentityBirdRead, deployercred.IdentityApply, deployercred.IdentityPolicy
	for _, tc := range []struct {
		identity string
		want     []deployercred.Identity
	}{
		{"apply", []deployercred.Identity{apply}},
		{"ops", []deployercred.Identity{ops}},
		{"bird-read", []deployercred.Identity{bird}},
		{"policy", []deployercred.Identity{policy}},
		{"all", []deployercred.Identity{ops, bird, apply}},
	} {
		t.Run(tc.identity, func(t *testing.T) {
			t.Parallel()
			f := &reissueCmdFake{t: t}
			if err := runTownDeployerReissueIn(t.Context(), f.env(tc.identity, "1218", io.Discard)); err != nil {
				t.Fatalf("runTownDeployerReissueIn = %v", err)
			}
			if !slices.Equal(f.ids, tc.want) || f.stamp != "1218" {
				t.Errorf("run got identities %v and stamp %q; want %v and 1218", f.ids, f.stamp, tc.want)
			}
			if f.dir == "" || !slices.Contains(f.calls, "build:"+f.dir) || !slices.Contains(f.calls, "run:"+f.dir) {
				t.Errorf("calls %v; want build and run to get the directory makeDir made, %q", f.calls, f.dir)
			}
		})
	}
}

// TestTownDeployerReissueCmdRefuses: an unknown identity and a stamp that is not MMDD are refused before any seam is called.
func TestTownDeployerReissueCmdRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, identity, stamp, want string }{
		{"unknown identity", "bogus", "1218", `--identity "bogus" is not apply, ops, bird-read, policy or all`},
		{"stamp with a dash", "ops", "12-18", `--stamp "12-18" is not MMDD`},
		{"stamp month out of range", "ops", "1332", `--stamp "1332" is not MMDD`},
		{"stamp day not in month", "ops", "0231", `--stamp "0231" is not MMDD`},
		{"empty stamp", "ops", "", `--stamp "" is not MMDD`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &reissueCmdFake{t: t}
			err := runTownDeployerReissueIn(t.Context(), f.env(tc.identity, tc.stamp, io.Discard))
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(f.calls) != 0 {
				t.Errorf("runTownDeployerReissueIn = %v, calls %v; want an error containing %q and no calls", err, f.calls, tc.want)
			}
		})
	}
}

// TestTownDeployerReissueCmdPodRefusesFirst: inside a pod a malformed identity and stamp get the pod refusal, and no seam is called.
func TestTownDeployerReissueCmdPodRefusesFirst(t *testing.T) {
	t.Parallel()
	f := &reissueCmdFake{t: t}
	in := f.env("bogus", "13", io.Discard)
	in.getenv = func(string) string { return "10.0.0.1" }
	err := runTownDeployerReissueIn(t.Context(), in)
	if err == nil || !strings.Contains(err.Error(), "refuses inside a pod") || len(f.calls) != 0 {
		t.Errorf("runTownDeployerReissueIn = %v, calls %v; want the pod refusal and no calls", err, f.calls)
	}
}

// TestTownDeployerReissueCmdSeamErrors: a missing password step, a failing password step, a root or missing effective uid, a failing build, directory, directory removal or output write is returned with its cause, and every refusal makes no directory and calls no seam.
func TestTownDeployerReissueCmdSeamErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		set     func(*townDeployerReissueEnv, *reissueCmdFake)
		want    string
		dirGone bool
		noBuild bool
	}{
		{"nil password step", func(e *townDeployerReissueEnv, _ *reissueCmdFake) {
			e.password = nil
		}, "has no password step", false, true},
		{"password step error", func(e *townDeployerReissueEnv, _ *reissueCmdFake) {
			e.password = func() (func(), error) { return nil, errors.New("password fake: failed") }
		}, "password fake: failed", false, true},
		{"root effective uid", func(e *townDeployerReissueEnv, f *reissueCmdFake) {
			e.geteuid = func() int { return 0 }
			e.password = func() (func(), error) { f.calls = append(f.calls, "password"); return func() {}, nil }
		}, "refuses to run as root", false, true},
		{"nil effective uid lookup", func(e *townDeployerReissueEnv, f *reissueCmdFake) {
			e.geteuid = nil
			e.password = func() (func(), error) { f.calls = append(f.calls, "password"); return func() {}, nil }
		}, "has no effective uid lookup", false, true},
		{"build", func(e *townDeployerReissueEnv, _ *reissueCmdFake) {
			e.build = func(string) (reissueEnv, deployerreissue.Fetcher, func(string) ([]byte, error), error) {
				return reissueEnv{}, nil, nil, errors.New("build failed")
			}
		}, "gt town deployer reissue: build failed", true, false},
		{"make directory", func(e *townDeployerReissueEnv, _ *reissueCmdFake) {
			e.makeDir = func() (string, error) { return "", errors.New("no temp dir") }
		}, "making the break-glass directory: no temp dir", false, true},
		{"directory removal", func(e *townDeployerReissueEnv, f *reissueCmdFake) {
			missing := filepath.Join(f.t.TempDir(), "missing")
			e.makeDir = func() (string, error) { return missing, nil }
		}, "no such file", false, false},
		{"write", func(e *townDeployerReissueEnv, _ *reissueCmdFake) { e.out = failWriter{} }, "printing the reissue results: write fake: closed", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &reissueCmdFake{t: t}
			in := f.env("ops", "1218", io.Discard)
			tc.set(&in, f)
			err := runTownDeployerReissueIn(t.Context(), in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("runTownDeployerReissueIn = %v; want an error containing %q", err, tc.want)
			}
			if _, statErr := os.Stat(f.dir); tc.dirGone && !os.IsNotExist(statErr) {
				t.Errorf("break-glass directory %s still exists after the build error: %v", f.dir, statErr)
			}
			if tc.noBuild && len(f.calls) != 0 {
				t.Errorf("calls %v; want no build after the makeDir error", f.calls)
			}
		})
	}
}

// TestTownDeployerReissueCmdPasswordOnce: the password is asked before any seam, the run's Confirm approves with the summary printed, and the password is released after the directory is removed, on a passing and a failing run; a refused password stops the run before any directory or cluster call.
func TestTownDeployerReissueCmdPasswordOnce(t *testing.T) {
	t.Parallel()
	for _, runErr := range []error{nil, errors.New("run fake: failed")} {
		f := &reissueCmdFake{t: t}
		var out strings.Builder
		in := f.env("all", "1218", &out)
		in.password = func() (func(), error) {
			f.calls = append(f.calls, "password")
			return func() {
				if _, err := os.Stat(f.dir); !os.IsNotExist(err) {
					t.Errorf("release ran with %s still present: %v", f.dir, err)
				}
				f.calls = append(f.calls, "release")
			}, nil
		}
		in.run = func(_ context.Context, env reissueEnv, _ deployerreissue.Fetcher, _ func(string) ([]byte, error), dir string, _ []deployercred.Identity, _ string) ([]identityResult, error) {
			f.calls = append(f.calls, "run:"+dir)
			if ok, err := env.Confirm("reissue alice: CN=alice"); !ok || err != nil {
				t.Errorf("Confirm = %v, %v; want the password approval", ok, err)
			}
			return f.results, runErr
		}
		if err := runTownDeployerReissueIn(t.Context(), in); !errors.Is(err, runErr) {
			t.Fatalf("runTownDeployerReissueIn = %v; want %v", err, runErr)
		}
		want := []string{"password", "makeDir", "build:" + f.dir, "run:" + f.dir, "release"}
		if !slices.Equal(f.calls, want) || !strings.Contains(out.String(), "reissue alice: CN=alice\nApproved by the sudo password entered at the start of this run.\n") {
			t.Errorf("calls %v, output %q; want %v and the approval printed", f.calls, out.String(), want)
		}
	}
	f := &reissueCmdFake{t: t}
	in := f.env("all", "1218", io.Discard)
	in.password = func() (func(), error) {
		f.calls = append(f.calls, "password")
		return nil, deployerreissue.ErrPasswordNotEntered
	}
	if err := runTownDeployerReissueIn(t.Context(), in); !errors.Is(err, deployerreissue.ErrPasswordNotEntered) || !slices.Equal(f.calls, []string{"password"}) {
		t.Errorf("runTownDeployerReissueIn = %v, calls %v; want ErrPasswordNotEntered and only the password call", err, f.calls)
	}
}

// TestTownDeployerReissueCmdFlagReads: a command that does not define a flag refuses the read of that flag.
func TestTownDeployerReissueCmdFlagReads(t *testing.T) {
	t.Parallel()
	onlyIdentity := &cobra.Command{}
	onlyIdentity.Flags().String("identity", "", "")
	for _, tc := range []struct {
		name string
		cmd  *cobra.Command
		want string
	}{
		{"identity", &cobra.Command{}, "reading --identity"},
		{"stamp", onlyIdentity, "reading --stamp"},
	} {
		if err := runTownDeployerReissue(tc.cmd, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: runTownDeployerReissue = %v; want an error containing %q", tc.name, err, tc.want)
		}
	}
}
