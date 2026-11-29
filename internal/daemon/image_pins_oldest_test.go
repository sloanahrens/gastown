package daemon

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestOldestCommitTime: smallest unix second, any order, blanks skipped, one line, signed.
func TestOldestCommitTime(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, out string
		want      int64
	}{
		{"any order with blank lines", "\n\n1700000005\n\n1700000002\n1700000009\n\n", 1700000002},
		{"whitespace-only lines between times", "1700000004\n  \n\t\n1700000003", 1700000003},
		{"a single time", "1700000003", 1700000003},
		{"a pre-epoch signed time is the oldest", "-5\n1700000005\n", -5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := oldestCommitTime([]byte(tt.out))
			require.NoError(t, err)
			require.Equal(t, tt.want, got.Unix(), "the answer is the oldest committer time")
		})
	}
}

// TestOldestCommitTimeRefusals: a non-number line and no time are errors that quote nothing.
func TestOldestCommitTimeRefusals(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, out, want string
	}{
		{"empty output", "", "no committer time"},
		{"blank lines only", "\n\n   \n\t\n", "no committer time"},
		{"a non-number line", "1700000005\nnot-a-time\n", "line 2 is not a unix time"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := oldestCommitTime([]byte(tt.out))
			require.Error(t, err)
			require.True(t, got.IsZero(), "a refused read answers no time, not a guessed one")
			require.Contains(t, err.Error(), tt.want)
			require.NotContains(t, err.Error(), "not-a-time", "the refusal does not quote the output")
		})
	}
}
