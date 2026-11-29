package squashrehearsal

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// fakeBDRunner answers a rehearsal's prove, create, comment and verify calls.
func fakeBDRunner(proof string) BDRunner {
	issue, marks := 0, map[string]string{}
	return func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
		switch args[1] {
		case "sql":
			return []byte(proof), nil
		case "create":
			issue++
			return []byte(fmt.Sprintf(`{"data":{"id":"gt-%d"}}`, issue)), nil
		case "comments":
			if args[2] == "add" {
				marks[args[3]] = args[4]
				return []byte(`{}`), nil
			}
			return []byte(fmt.Sprintf(`{"data":[{"Text":%q}]}`, marks[args[2]])), nil
		}
		return nil, fmt.Errorf("unexpected bd call %q", args[1])
	}
}

// fakeBDEnv answers bd from run and traffic from ticks; a later bead reuses both.
func fakeBDEnv(ticks <-chan time.Time, run BDRunner) Env {
	return Env{Clock: fixedClock{now: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)},
		BDProgram: func(string) BDRunner { return run },
		BDTicks:   func() (<-chan time.Time, func()) { return ticks, func() {} }}
}

// TestSquashRehearseWithBD: the squash step carries proven traffic; refusals pass through.
func TestSquashRehearseWithBD(t *testing.T) {
	t.Parallel()
	const proof = `{"data":[{"Marker":"` + scratchMarker + "abcdefgh" + `"}]}`
	config := func(bd string) Config {
		return Config{Target: Target{Addr: "127.0.0.1:4406", Database: "rehearsal_1", Token: "abcdefgh"},
			BD: bd, BDWorkspace: filepath.Join(t.TempDir(), "ws")}
	}
	t.Run("the squash step carries proven traffic", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ticks := make(chan time.Time)
			got, err := withBD(t.Context(), config("/usr/bin/bd"), fakeBDEnv(ticks, fakeBDRunner(proof)), []Step{
				{Name: "before", Do: func(context.Context) (any, error) { return "before", nil }},
				{Name: "squash", Do: func(context.Context) (any, error) { ticks <- time.Time{}; synctest.Wait(); return "squashed", nil }},
			})
			if err != nil || len(got) != 2 || got[0].Name != "before" || got[1].Name != "squash" {
				t.Fatalf("withBD() = %#v, %v, want before and squash with no error", got, err)
			}
			res, err := got[1].Do(t.Context())
			if ts, ok := res.(trafficStepResult); err != nil || !ok || ts.Squash != "squashed" || ts.Traffic.During != 1 || len(ts.Traffic.Writes) != 3 {
				t.Fatalf("wrapped squash Do() = %#v, %v, want the squash result and three bd rounds", res, err)
			}
		})
	})
	for _, r := range []struct{ bd, want string }{
		{"", "bd program is empty"},
		{"/usr/bin/bd", `the plan has no step named "squash"`},
	} {
		t.Run(r.want, func(t *testing.T) {
			t.Parallel()
			got, err := withBD(t.Context(), config(r.bd), fakeBDEnv(make(chan time.Time), fakeBDRunner(proof)), []Step{{Name: "before"}})
			if err == nil || !strings.Contains(err.Error(), r.want) || got != nil {
				t.Fatalf("withBD() = %v, %v, want %q and no steps", got, err, r.want)
			}
		})
	}
}
