package peopleeater

import (
	"time"
)

// ProposalSummary returns the block the command prints before it asks the operator for
// yes: the id, kind, amount and expiry, then the text exactly as people-eater sent it.
// The text is not trimmed, folded or escaped, so the operator reads what would be sent.
func ProposalSummary(p Proposal) string {
	amount := "none"
	if p.AmountMicros != 0 {
		amount = microDollars(p.AmountMicros)
	}
	return "Proposal: " + p.ID + "\n" +
		"Kind: " + p.Kind + "\n" +
		"Amount: " + amount + "\n" +
		"Expires: " + p.ExpiresAt.UTC().Format(time.RFC3339) + "\n\n" +
		"Text:\n" + p.Text + "\n"
}
