package squashrehearsal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSquashRehearseBDRound holds Round to a create-and-comment round and its refusals.
func TestSquashRehearseBDRound(t *testing.T) {
	t.Parallel()
	created := []byte(`{"schema_version":1,"contract_version":1,"data":{"id":"gt-r1"},"error":null}`)
	const refused = "bd: server refused"
	cases := []struct {
		name      string
		outs      [][]byte
		errs      []error
		wantErr   string
		wantCalls int
	}{
		{"both calls succeed", [][]byte{created, []byte(`{}`)}, make([]error, 2), "", 2},
		{"create error", [][]byte{nil, nil}, []error{errors.New(refused), nil}, "the create call failed", 1},
		{"create answer is not JSON", [][]byte{[]byte(refused), nil}, make([]error, 2), "is not bd's JSON envelope", 1},
		{"create answer holds no id", [][]byte{[]byte(`{"data":{}}`), nil}, make([]error, 2), "holds no issue id", 1},
		{"comment error", [][]byte{created, nil}, []error{nil, errors.New(refused)}, "the comment call failed", 2},
	}
	wantArgs := [][]string{
		{"--sandbox", "create", "squash rehearsal round 7", "--type", "task", "--json"},
		{"--sandbox", "comments", "add", "gt-r1", "squash-rehearsal-marker-7", "--json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			run := func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
				calls = append(calls, slices.Clone(args))
				return tc.outs[len(calls)-1], tc.errs[len(calls)-1]
			}
			started, ticks := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC), 0
			bd := BD{Run: run, Now: func() time.Time { ticks++; return started.Add(time.Duration(ticks-1) * 250 * time.Millisecond) }}
			write, err := bd.Round(t.Context(), 7)
			if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("Round() = %v, want an error containing %q", err, tc.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), refused) {
				t.Errorf("Round() error echoes bd's output: %v", err)
			}
			if len(calls) != tc.wantCalls {
				t.Fatalf("bd calls = %d, want %d", len(calls), tc.wantCalls)
			}
			for i, args := range calls {
				if !slices.Equal(args, wantArgs[i]) {
					t.Errorf("call %d argv %q, want %q", i, args, wantArgs[i])
				}
			}
			want := BDWrite{Round: 7, ID: "gt-r1", Marker: "squash-rehearsal-marker-7", Started: started, Millis: 250}
			if err != nil {
				want = BDWrite{}
			}
			if write != want {
				t.Errorf("Round() = %+v, want %+v", write, want)
			}
		})
	}
}
