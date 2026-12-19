package metrics

import (
	"slices"
	"testing"
)

func TestJoinExplainOnly(t *testing.T) {
	t.Parallel()
	tests := map[string]struct{ in, add, want []string }{
		"empty add keeps input":     {[]string{"b", "a"}, nil, []string{"b", "a"}},
		"additions sorted once":     {[]string{"b"}, []string{"z", "c", "z"}, []string{"b", "c", "z"}},
		"present name not repeated": {[]string{"c"}, []string{"c", "a", "a"}, []string{"c", "a"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := withJoinExplainOnly(tc.in, tc.add); !slices.Equal(got, tc.want) {
				t.Errorf("withJoinExplainOnly(%v, %v) = %v, want %v", tc.in, tc.add, got, tc.want)
			}
		})
	}
	in, add := []string{"z", "a"}, []string{"d", "c"}
	got := withJoinExplainOnly(in, add)
	if !slices.Equal(got, []string{"z", "a", "c", "d"}) || !slices.Equal(in, []string{"z", "a"}) || !slices.Equal(add, []string{"d", "c"}) {
		t.Errorf("withJoinExplainOnly(%v, %v) = %v; both inputs must stay unchanged", in, add, got)
	}
}
