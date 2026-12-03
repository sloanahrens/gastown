package cmd

import (
	"strings"
	"testing"
)

// TestOverseerStalledRefusal pins the pure decision that refuses a working beat
// while no polecat seat runs and the backlog is nonzero. Each row is a branch:
// the two negative rows would pass as a stall only if the caller-bug check were
// dropped, and the (0,5) row would pass only if the refusal text changed.
func TestOverseerStalledRefusal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		running int
		backlog int
		wantErr bool
		want    []string
	}{
		{name: "empty town with empty backlog", running: 0, backlog: 0},
		{name: "seats running with empty backlog", running: 3, backlog: 0},
		{name: "seats running with a backlog", running: 3, backlog: 5},
		{name: "no seat running with a backlog", running: 0, backlog: 5, wantErr: true, want: []string{
			"gt overseer beat: refusing to record working with",
			"0 polecat seat(s) running and 5 unit(s) of backlog",
			": shape, release or re-sling now",
		}},
		{name: "negative running count is a caller bug", running: -1, backlog: 0, wantErr: true, want: []string{"-1"}},
		{name: "negative backlog count is a caller bug", running: 0, backlog: -1, wantErr: true, want: []string{"-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := overseerStalledRefusal(tt.running, tt.backlog)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("overseerStalledRefusal(%d, %d) = %v, want nil", tt.running, tt.backlog, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("overseerStalledRefusal(%d, %d) = nil, want an error", tt.running, tt.backlog)
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("overseerStalledRefusal(%d, %d) = %q, want it to name %q", tt.running, tt.backlog, err, want)
				}
			}
		})
	}
}
