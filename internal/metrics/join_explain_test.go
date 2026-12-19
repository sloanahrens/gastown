package metrics

import (
	"slices"
	"testing"
)

func TestJoinExplainOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		in, add, want []string
	}{
		{"empty add keeps input", []string{"b", "a"}, nil, []string{"b", "a"}},
		{"additions sorted once", []string{"b"}, []string{"z", "c", "z"}, []string{"b", "c", "z"}},
		{"present name not repeated", []string{"c"}, []string{"c", "a", "a"}, []string{"c", "a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := withJoinExplainOnly(tc.in, tc.add); !slices.Equal(got, tc.want) {
				t.Errorf("withJoinExplainOnly(%v, %v) = %v, want %v", tc.in, tc.add, got, tc.want)
			}
		})
	}
}

func TestJoinExplainOnlyInputsUnchanged(t *testing.T) {
	t.Parallel()
	in, add := []string{"z", "a"}, []string{"d", "c"}
	got := withJoinExplainOnly(in, add)
	if want := []string{"z", "a", "c", "d"}; !slices.Equal(got, want) {
		t.Errorf("withJoinExplainOnly = %v, want %v", got, want)
	}
	if !slices.Equal(in, []string{"z", "a"}) {
		t.Errorf("explainOnly input changed to %v", in)
	}
	if !slices.Equal(add, []string{"d", "c"}) {
		t.Errorf("add input changed to %v", add)
	}
}
