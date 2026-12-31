package jev

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The reader prices the lines as they are written, with no writer in the test:
// a torn line a crashed write left is skipped, and the line after it still
// counts.
func TestReadSpendPricesLiteralLinesAndSkipsATornOne(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	path := writeSpendLedger(t, t.TempDir(),
		`{"ts":"2026-12-31T11:00:00Z","caller":"triage","input_tokens":100,"output_tokens":1}`,
		`{"ts":"2026-12-31T11:30:00Z","caller":"triage","input_tokens":300`,
		`{"ts":"2026-12-31T11:45:00Z","input_tokens":7,"output_tokens":1}`,
	)

	// At 1e9 USD per billion tokens each token is one dollar.
	rep, err := ReadSpend(path, now.Add(-time.Hour), now, 1e9)
	require.NoError(t, err)
	assert.Equal(t, 2, rep.Calls)
	assert.Equal(t, 107, rep.InputTokens)
	assert.Equal(t, 2, rep.OutputTokens)
	assert.Equal(t, 109.0, rep.USD)
	assert.Equal(t, 1, rep.LinesSkipped, "only the torn line is skipped")
	assert.Equal(t, map[string]CallerSpend{
		"triage":      {Calls: 1, USD: 101},
		defaultCaller: {Calls: 1, USD: 8},
	}, rep.ByCaller, "the line with no caller is filed under the default caller")
}

func TestUsageLedgerPath(t *testing.T) {
	t.Parallel()
	assert.Equal(t, filepath.Join("/town", ".runtime", "jev", "usage.jsonl"), UsageLedgerPath("/town"))
}
