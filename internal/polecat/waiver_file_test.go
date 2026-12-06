package polecat

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/revertwaiver"
)

func TestWaiverFileFor(t *testing.T) {
	t.Parallel()
	const desc = "delete internal/old/a.go\n"
	tests := []struct {
		name    string
		issue   *beads.Issue
		want    []byte
		wantNil bool
	}{
		{"labeled names a path", &beads.Issue{Labels: []string{revertwaiver.Label}, Description: desc}, []byte(desc), false},
		{"no label", &beads.Issue{Description: desc}, nil, true},
		{"labeled blank description", &beads.Issue{Labels: []string{revertwaiver.Label}, Description: " \n"}, nil, true},
		{"nil issue", nil, nil, true},
		{"another label only", &beads.Issue{Labels: []string{"rework"}, Description: desc}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := waiverFileFor(tt.issue)
			if (got == nil) != tt.wantNil || string(got) != string(tt.want) {
				t.Fatalf("waiverFileFor() = %q, want %q (nil: %v)", got, tt.want, tt.wantNil)
			}
		})
	}
}
