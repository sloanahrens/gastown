package metrics

import (
	"fmt"
	"testing"
)

// headerNamesOnceInOrder reports whether each name sits in header once, in order.
func headerNamesOnceInOrder(header, names []string) error {
	count, at := map[string]int{}, map[string]int{}
	for i, h := range header {
		count[h]++
		at[h] = i
	}
	for i, name := range names {
		if count[name] == 0 {
			return fmt.Errorf("missing %s", name)
		}
		if count[name] > 1 {
			return fmt.Errorf("%s appears %d times", name, count[name])
		}
		if i > 0 && at[name] <= at[names[i-1]] {
			return fmt.Errorf("%s is before %s", name, names[i-1])
		}
	}
	return nil
}

func TestHeaderNamesOnceInOrder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		header, names []string
		want          string
	}{
		{"in order with extra columns", []string{"lead", "a", "gap", "b", "tail"}, []string{"a", "b"}, ""},
		{"missing column", []string{"a", "c"}, []string{"a", "b"}, "missing b"},
		{"duplicated column", []string{"a", "b", "b"}, []string{"a", "b"}, "b appears 2 times"},
		{"wrong order", []string{"b", "a"}, []string{"a", "b"}, "b is before a"},
		{"empty names", []string{"a"}, nil, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := headerNamesOnceInOrder(tc.header, tc.names); (err == nil) != (tc.want == "") || err != nil && err.Error() != tc.want {
				t.Errorf("headerNamesOnceInOrder(%v, %v) = %v, want %q", tc.header, tc.names, err, tc.want)
			}
		})
	}
}
