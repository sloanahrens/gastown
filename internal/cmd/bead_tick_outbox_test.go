package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/taskfile"
)

func TestOutboxTickIndex(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		boxes   []taskfile.Box
		text    string
		wantIdx int
		wantErr error
		wantMsg []string
	}{
		{"exact text", []taskfile.Box{{Text: "first"}, {Text: "second"}}, "second", 1, nil, nil},
		{"surrounding whitespace", []taskfile.Box{{Text: "first"}, {Text: "second"}}, "  second \n", 1, nil, nil},
		{"missing", []taskfile.Box{{Text: "first"}, {Text: "second"}}, "third", -1, errTickBoxNotFound, []string{"first", "second"}},
		{"blank text", []taskfile.Box{{Text: "first"}}, "   ", -1, errTickBoxNotFound, nil},
		{"no boxes", nil, "first", -1, errTickBoxNotFound, nil},
		{"ambiguous", []taskfile.Box{{Text: "same"}, {Text: "same"}}, "same", -1, errTickBoxAmbiguous, nil},
		{"already ticked", []taskfile.Box{{Text: "only", Ticked: true}}, "only", -1, errTickBoxAlreadyTicked, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := outboxTickIndex(tt.boxes, tt.text)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("outboxTickIndex(%q) = err %v, want %v", tt.text, err, tt.wantErr)
			}
			if got != tt.wantIdx {
				t.Errorf("outboxTickIndex(%q) = %d, want %d", tt.text, got, tt.wantIdx)
			}
			for _, want := range tt.wantMsg {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name box %q", err, want)
				}
			}
		})
	}
}
