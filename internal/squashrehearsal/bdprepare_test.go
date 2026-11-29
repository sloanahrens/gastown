package squashrehearsal

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSquashRehearseBDPrepare: prepareBD returns traffic only after bd proved
// the scratch server; a refused open or failed proof fails with no bd write.
func TestSquashRehearseBDPrepare(t *testing.T) {
	t.Parallel()
	const token = "abcdefgh"
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name, bd, proofOut string
		check              func(t *testing.T, tr Traffic, err error, calls [][]string, ticks <-chan time.Time)
	}{
		{"proven scratch", "/usr/bin/bd", `{"data":[{"Marker":"` + scratchMarker + token + `"}]}`, func(t *testing.T, tr Traffic, err error, calls [][]string, ticks <-chan time.Time) {
			if err != nil {
				t.Fatalf("prepareBD() = %v, want nil", err)
			}
			if calls[0][1] != "sql" {
				t.Fatalf("bd calls = %q, want the proof first", calls)
			}
			w, err := tr.Round(t.Context(), 7)
			if err != nil {
				t.Fatalf("traffic round 7 = %v, %v, want bd's round", w, err)
			}
			if err := tr.Verify(t.Context(), w); err != nil {
				t.Fatalf("verify of round 7 = %v, want bd's verification", err)
			}
			if got, _ := tr.Ticks(); got != ticks {
				t.Fatalf("traffic's tick source is not the env's")
			}
		}},
		{"refused open", "", "", refuseBDPrepare("bd program is empty", 0)},
		{"failed proof", "/usr/bin/bd", `{"data":[]}`, refuseBDPrepare("no SHOW DATABASES row holds", 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			var marker string
			wantTicks := make(chan time.Time)
			run := func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
				calls = append(calls, slices.Clone(args))
				switch args[1] {
				case "sql":
					return []byte(tc.proofOut), nil
				case "create":
					return []byte(`{"data":{"id":"gt-1"}}`), nil
				case "comments":
					if args[2] == "add" {
						marker = args[4]
						return []byte(`{}`), nil
					}
					return []byte(`{"data":[{"text":"` + marker + `"}]}`), nil
				}
				return nil, nil
			}
			env := Env{Clock: fixedClock{now: now}, BDProgram: func(string) BDRunner { return run },
				BDTicks: func() (<-chan time.Time, func()) { return wantTicks, func() {} }}
			c := Config{Target: Target{Addr: "127.0.0.1:4406", Database: "rehearsal_1", Token: token},
				BD: tc.bd, BDWorkspace: filepath.Join(t.TempDir(), "ws")}
			tr, err := prepareBD(t.Context(), c, env)
			tc.check(t, tr, err, calls, wantTicks)
		})
	}
}

// refuseBDPrepare is the check for a refused prepare: an error holding want,
// exactly wantCalls bd calls, and none of them a create.
func refuseBDPrepare(want string, wantCalls int) func(*testing.T, Traffic, error, [][]string, <-chan time.Time) {
	return func(t *testing.T, _ Traffic, err error, calls [][]string, _ <-chan time.Time) {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("prepareBD() = %v, want an error containing %q", err, want)
		}
		if len(calls) != wantCalls {
			t.Fatalf("bd calls = %q, want %d", calls, wantCalls)
		}
		for _, call := range calls {
			if call[1] == "create" {
				t.Fatalf("refused prepare made bd calls %q, want no write", calls)
			}
		}
	}
}
