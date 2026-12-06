package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"
)

func TestTierSweepRunLost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		adopted bool
		readErr error
		want    bool
	}{
		{"row 1: an adopted run whose result file is missing is lost", true, fmt.Errorf("read result: %w", fs.ErrNotExist), true},
		{"row 2: a run this stage launched is not lost", false, fmt.Errorf("read result: %w", fs.ErrNotExist), false},
		{"row 3: no read error is not lost", true, nil, false},
		{"row 4: another read error is not lost", true, errors.New("permission denied"), false},
	}
	for _, tc := range tests {
		if got := tierSweepRunLost(tc.adopted, tc.readErr); got != tc.want {
			t.Errorf("%s: tierSweepRunLost(%v, %v) = %t, want %t", tc.name, tc.adopted, tc.readErr, got, tc.want)
		}
	}
}
