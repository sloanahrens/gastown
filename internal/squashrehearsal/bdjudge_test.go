package squashrehearsal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestSquashRehearseBDJudge holds CheckTraffic to each condition it refuses and
// to naming every write its verify rejects.
func TestSquashRehearseBDJudge(t *testing.T) {
	t.Parallel()
	lostMarker := errors.New(`verify round 1: no comment on gt-r1 holds marker "m1"`)
	write0 := BDWrite{Round: 0, ID: "gt-r0", Marker: "m0"}
	write1 := BDWrite{Round: 1, ID: "gt-r1", Marker: "m1"}
	cases := []struct {
		name     string
		result   TrafficResult
		verify   map[string]error
		wantLost []string
		wantErr  []string
	}{
		{
			name:   "clean",
			result: TrafficResult{Writes: []BDWrite{write0, write1}, During: 1},
		},
		{
			name:    "a failed call",
			result:  TrafficResult{Writes: []BDWrite{write0}, During: 1, Failures: []string{"round 3: the create call failed; bd's output is withheld"}},
			wantErr: []string{"round 3: the create call failed; bd's output is withheld"},
		},
		{
			name:    "nothing ran during the squash",
			result:  TrafficResult{Writes: []BDWrite{write0}},
			wantErr: []string{"no bd round ran during the squash, so nothing was checked"},
		},
		{
			name:    "no writes",
			result:  TrafficResult{During: 1},
			wantErr: []string{"no bd write survived the run to be verified"},
		},
		{
			name:     "a lost write is named",
			result:   TrafficResult{Writes: []BDWrite{write0, write1}, During: 1},
			verify:   map[string]error{"gt-r1": lostMarker},
			wantLost: []string{"gt-r1: " + lostMarker.Error()},
			wantErr:  []string{"lost write gt-r1", lostMarker.Error()},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			verify := func(_ context.Context, w BDWrite) error { return tc.verify[w.ID] }
			lost, err := CheckTraffic(t.Context(), tc.result, verify)
			if !slices.Equal(lost, tc.wantLost) {
				t.Fatalf("lost = %q, want %q", lost, tc.wantLost)
			}
			if len(tc.wantErr) == 0 {
				if err != nil {
					t.Fatalf("CheckTraffic() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("CheckTraffic() = nil, want an error naming %q", tc.wantErr)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("CheckTraffic() = %q, want it to hold %q", err, want)
				}
			}
		})
	}
}
