package squashrehearsal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestSquashRehearseBDVerify holds Verify to a marker read back through bd and to its refusals.
func TestSquashRehearseBDVerify(t *testing.T) {
	t.Parallel()
	const refused = "bd: server refused"
	write := BDWrite{Round: 3, ID: "gt-r3", Marker: "squash-rehearsal-marker-3"}
	cases := []struct {
		name, out, wantErr string
		err                error
	}{
		{"marker comment present", `{"data":[{"text":"a note"},{"text":"squash-rehearsal-marker-3"}]}`, "", nil},
		{"call error", "", "the comments call failed; bd's output is withheld", errors.New(refused)},
		{"output is not JSON", refused, "is not bd's JSON envelope", nil},
		{"no comments", `{"data":[]}`, "holds marker", nil},
		{"another marker only", `{"data":[{"text":"squash-rehearsal-marker-2"}]}`, "holds marker", nil},
	}
	wantArgs := []string{"--sandbox", "comments", "gt-r3", "--json"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			run := func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
				calls = append(calls, slices.Clone(args))
				return []byte(tc.out), tc.err
			}
			err := BD{Run: run}.Verify(t.Context(), write)
			if (err == nil) != (tc.wantErr == "") || (err != nil && (!strings.Contains(err.Error(), tc.wantErr) || strings.Contains(err.Error(), refused))) {
				t.Fatalf("Verify() = %v, want an error containing %q and no echo of bd's output", err, tc.wantErr)
			}
			if len(calls) != 1 || !slices.Equal(calls[0], wantArgs) {
				t.Fatalf("bd calls = %q, want one call %q", calls, wantArgs)
			}
		})
	}
}
