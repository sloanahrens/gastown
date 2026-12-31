// Package jev reads the usage ledger that the spend command prices. The client
// that appends to the ledger lives outside gastown, in history-man.
package jev

import (
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
)

// defaultCaller names a client that sets no caller, so a reader can still
// group its lines.
const defaultCaller = "jev"

// LedgerRecord is one line of the usage ledger: what one answered call spent,
// and nothing of the questions or answers.
type LedgerRecord struct {
	// TS is when the call returned.
	TS           time.Time `json:"ts"`
	Caller       string    `json:"caller"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
}

// UsageLedgerPath is the town's usage ledger, which history-man appends one
// line to per answered call and the spend reader sums.
func UsageLedgerPath(townRoot string) string {
	return filepath.Join(townRoot, constants.DirRuntime, "jev", "usage.jsonl")
}
