package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

func TestTakeoverStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		current string
		want    string
		wantOK  bool
	}{
		{name: "deferred", current: "deferred", want: string(beads.IssueStatusHooked), wantOK: true},
		{name: "deferred with spaces", current: " deferred ", want: string(beads.IssueStatusHooked), wantOK: true},
		{name: "hooked", current: "hooked", want: "", wantOK: false},
		{name: "in_progress", current: "in_progress", want: "", wantOK: false},
		{name: "open", current: "open", want: "", wantOK: false},
		{name: "pinned", current: "pinned", want: "", wantOK: false},
		{name: "empty", current: "", want: "", wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := takeoverStatus(tc.current)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("takeoverStatus(%q) = (%q, %v), want (%q, %v)",
					tc.current, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
