package polecat

import (
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

func TestSupersededRejectedHead(t *testing.T) {
	t.Parallel()
	two := land.FormatRejectionNote(land.RejectionNote{Attempt: 1, Reason: "one", Head: "aaaa1111"}) +
		"\n" + land.FormatRejectionNote(land.RejectionNote{Attempt: 2, Reason: "two", Head: "bbbb2222"})
	tests := []struct {
		name, head, originTip, notes string
		attempt                      int
		ok                           bool
	}{
		{"second block's head", "bbbb2222", "cccc3333", two, 2, true},
		{"head in no block", "dddd4444", "cccc3333", two, 0, false},
		{"empty head", "", "cccc3333", two, 0, false},
		{"empty Head in a block", "eeee5555", "cccc3333", land.FormatRejectionNote(land.RejectionNote{Attempt: 1, Reason: "none"}), 0, false},
		{"head equal to origin tip", "bbbb2222", "bbbb2222", two, 0, false},
		{"notes with no block", "bbbb2222", "cccc3333", "plain notes", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if attempt, ok := supersededRejectedHead(tt.head, tt.originTip, tt.notes); attempt != tt.attempt || ok != tt.ok {
				t.Errorf("supersededRejectedHead(%q, %q) = (%d, %v), want (%d, %v)", tt.head, tt.originTip, attempt, ok, tt.attempt, tt.ok)
			}
		})
	}
}
