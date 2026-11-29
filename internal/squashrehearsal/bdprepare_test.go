package squashrehearsal

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSquashRehearseBDPrepare: prepareBD returns traffic only after bd proved the scratch server.
func TestSquashRehearseBDPrepare(t *testing.T) {
	t.Parallel()
	const token = "abcdefgh"
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		bd       string
		proofOut string
		wantErr  string
	}{
		{name: "proven scratch", bd: "/usr/bin/bd", proofOut: `{"data":[{"Marker":"` + scratchMarker + token + `"}]}`},
		{name: "refused open", wantErr: "bd program is empty"},
		{name: "failed proof", bd: "/usr/bin/bd", proofOut: `{"data":[]}`, wantErr: "no SHOW DATABASES row holds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			var marker string
			run := func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
				calls = append(calls, slices.Clone(args))
				switch args[1] {
				case "sql":
					return []byte(tc.proofOut), nil
				case "create":
					return []byte(`{"data":{"id":"gt-1"}}`), nil
				case "comments":
					if args[2] == "add" {
						marker = args[3]
						return []byte(`{}`), nil
					}
					return []byte(`{"data":[{"text":"` + marker + `"}]}`), nil
				}
				return nil, nil
			}
			env := Env{Clock: fixedClock{now: now}, BDProgram: func(string) BDRunner { return run },
				BDTicks: func() (<-chan time.Time, func()) { return make(chan time.Time), func() {} }}
			c := Config{Target: Target{Addr: "127.0.0.1:4406", Database: "rehearsal_1", Token: token},
				BD: tc.bd, BDWorkspace: filepath.Join(t.TempDir(), "ws")}
			tr, err := prepareBD(t.Context(), c, env)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("prepareBD() = %v, want an error containing %q", err, tc.wantErr)
				}
				if tc.bd == "" && len(calls) != 0 {
					t.Fatalf("refused open made bd calls %q, want none", calls)
				}
				for _, call := range calls {
					if call[1] == "create" {
						t.Fatalf("failed prepare made bd calls %q, want no write", calls)
					}
				}
				return
			}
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
			if ticks, _ := tr.Ticks(); ticks == nil {
				t.Fatal("traffic has no tick source")
			}
		})
	}
}
