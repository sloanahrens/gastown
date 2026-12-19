package metrics

import (
	"slices"
	"testing"
)

func TestJoinExplainOnly(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, add, want []string }{
		{[]string{"b", "a"}, nil, []string{"b", "a"}},
		{[]string{"b"}, []string{"z", "c", "z"}, []string{"b", "c", "z"}},
		{[]string{"c"}, []string{"c", "a", "a"}, []string{"c", "a"}},
	}
	names := []string{"empty add keeps input", "additions sorted once", "present name not repeated"}
	for i, tc := range tests {
		t.Run(names[i], func(t *testing.T) {
			t.Parallel()
			if got := withJoinExplainOnly(tc.in, tc.add); !slices.Equal(got, tc.want) {
				t.Errorf("withJoinExplainOnly(%v, %v) = %v, want %v", tc.in, tc.add, got, tc.want)
			}
		})
	}
	in, add := []string{"z", "a"}, []string{"d", "c"}
	if got := withJoinExplainOnly(in, add); !slices.Equal(in, []string{"z", "a"}) || !slices.Equal(add, []string{"d", "c"}) {
		t.Errorf("inputs changed: in %v, add %v", in, add)
	}
}
