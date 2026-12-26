package tiersweep

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeBudget is the Exec a budget test injects: it records the command, writes
// out and returns code. Nothing runs.
type fakeBudget struct {
	out   string
	code  int
	calls []tierCall
}

func (f *fakeBudget) exec(dir string, env []string, argv []string, out io.Writer) int {
	f.calls = append(f.calls, tierCall{dir: dir, env: env, argv: argv})
	fmt.Fprint(out, f.out)
	return f.code
}

// TestBudgetTier: Budget runs the budget runner's fast-tier wall check with the
// container tests off, relays its output unchanged, and is GREEN on 0, RED on 1.
func TestBudgetTier(t *testing.T) {
	t.Parallel()
	out := "BUDGET: ./internal/a 8.2s\nTIER: unit wall budget GREEN\n"
	wantArgv := []string{"go", "run", "./internal/testpolicy/cmd/budget", "-fast-tier", "-strict-wall", "--", "-count=1", "-timeout", "20m", "./..."}
	for _, tc := range []struct {
		name string
		code int
		want string
		red  bool
	}{
		{"exit 0 is GREEN", 0, "tier-sweep: budget GREEN passed=1 failed=0 skipped=0 (logs %s) in 0s", false},
		{"exit 1 is RED", 1, "tier-sweep: budget RED passed=0 failed=1 skipped=0 (logs %s) in 0s", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeBudget{out: out, code: tc.code}
			stderr, logDir := &bytes.Buffer{}, t.TempDir()
			at := time.Date(2026, time.October, 30, 0, 0, 0, 0, time.UTC)
			s := &Sweep{Opts: Options{LogDir: logDir, Tested: "abc123"}, Exec: fake.exec,
				Stderr: stderr, Environ: []string{"PATH=/usr/bin", "GT_TEST_DOCKER=1"}, Now: func() time.Time { return at }}
			line, red := s.Budget()
			if len(fake.calls) != 1 {
				t.Fatalf("budget ran %d commands, want 1: %v", len(fake.calls), fake.calls)
			}
			got := fake.calls[0]
			wantEnv := []string{"PATH=/usr/bin", "GT_TEST_DOCKER=1", "TIER_SWEEP_TESTED=abc123", "TIER_SWEEP_SKIP=", "GT_TEST_DOCKER=0"}
			if got.dir != "." || !reflect.DeepEqual(got.argv, wantArgv) || !reflect.DeepEqual(got.env, wantEnv) {
				t.Errorf("budget ran in %q as %q with env %q, want in \".\" as %q with env %q", got.dir, got.argv, got.env, wantArgv, wantEnv)
			}
			if stderr.String() != out {
				t.Errorf("stderr = %q, want the command's output %q unchanged", stderr.String(), out)
			}
			if want := fmt.Sprintf(tc.want, logDir); line != want || red != tc.red {
				t.Errorf("Budget() = %q, %t; want %q, %t", line, red, want, tc.red)
			}
		})
	}
}

// TestBudgetTierKnown: a command line may name the budget tier, and a run
// naming it reaches Budget; a run naming no tier runs only shell, integration
// and race, so it does not (gt-lomzfp).
func TestBudgetTierKnown(t *testing.T) {
	t.Parallel()
	t.Run("KnownTier accepts budget", func(t *testing.T) {
		t.Parallel()
		if !KnownTier(TierBudget) {
			t.Errorf("KnownTier(%q) = false, want true", TierBudget)
		}
	})
	for _, tc := range []struct {
		name       string
		args       []string
		wantBudget bool
	}{
		{name: "a run naming budget reaches Budget", args: []string{TierBudget}, wantBudget: true},
		{name: "a run naming no tier does not reach Budget", wantBudget: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			oneTagged(r.repo)
			r.shellOut = shellLine("GREEN")
			code, _, stderr := r.run(tc.args...)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr)
			}
			ran := false
			for _, c := range r.tier.calls {
				if reflect.DeepEqual(c.argv, budgetArgv) {
					ran = true
				}
			}
			if ran != tc.wantBudget {
				t.Errorf("the budget command ran = %t, want %t (calls %v)", ran, tc.wantBudget, r.tier.calls)
			}
		})
	}
}

// TestBudgetLog: Budget writes its output to budget.log in the log directory
// as well as to stderr; a directory that cannot be created leaves the check,
// verdict and summary unchanged and names the error on stderr (gt-iwhtwv).
func TestBudgetLog(t *testing.T) {
	t.Parallel()
	const out = "BUDGET: ./internal/a 8.2s\nTIER: unit wall budget GREEN\n"
	at := time.Date(2026, time.October, 30, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, verdict string
		code, pass    int
		red, blocked  bool
	}{
		{"green", "GREEN", 0, 1, false, false},
		{"RED", "RED", 1, 0, true, false},
		{"log directory cannot be created", "GREEN", 0, 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent := t.TempDir()
			if tc.blocked {
				if err := os.WriteFile(filepath.Join(parent, "blocked"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
				parent = filepath.Join(parent, "blocked")
			}
			logDir := filepath.Join(parent, "logs")
			fake, stderr := &fakeBudget{out: out, code: tc.code}, &bytes.Buffer{}
			s := &Sweep{Opts: Options{LogDir: logDir, Tested: "abc123"}, Exec: fake.exec,
				Stderr: stderr, Environ: []string{"PATH=/usr/bin"}, Now: func() time.Time { return at }}
			line, red := s.Budget()
			want := fmt.Sprintf("tier-sweep: budget %s passed=%d failed=%d skipped=0 (logs %s) in 0s",
				tc.verdict, tc.pass, 1-tc.pass, logDir)
			if len(fake.calls) != 1 || line != want || red != tc.red {
				t.Errorf("ran %d commands, Budget() = %q, %t; want 1, %q, %t", len(fake.calls), line, red, want, tc.red)
			}
			got := stderr.String()
			logged, err := os.ReadFile(filepath.Join(logDir, BudgetLogName))
			if tc.blocked {
				if !strings.Contains(got, filepath.Join(logDir, BudgetLogName)) || !strings.Contains(got, "not a directory") || !strings.HasSuffix(got, out) {
					t.Errorf("stderr = %q, want the log path, the error and the output %q", got, out)
				}
				return
			}
			if err != nil || string(logged) != out || got != out {
				t.Errorf("budget.log = %q (err %v), stderr = %q; want the command's output %q in both", logged, err, got, out)
			}
		})
	}
}
