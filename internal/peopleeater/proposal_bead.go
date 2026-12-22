package peopleeater

import (
	"time"
)

// proposalTitleRunes caps the title of a proposal bead, in runes.
const proposalTitleRunes = 100

// proposalApprovalLine is the last line of a proposal bead: how the operator answers it.
const proposalApprovalLine = "To approve, add the label operator-approved. Closing this bead without that label refuses the proposal."

// ProposalBeadText returns the title and description of the bead that puts proposal p
// before the operator. The title is "proposal: " then the kind, a space and the id, cut
// to 100 runes. The description's first line is "Proposal: " and the id, which the filer
// reads to find filed proposals; the id comes before the text so the text cannot forge
// it. The amount reads "none" when AmountMicros is 0, and the expiry is ExpiresAt in UTC.
// The text is kept exactly as given.
func ProposalBeadText(p Proposal) (title, description string) {
	t := []rune("proposal: " + p.Kind + " " + p.ID)
	if len(t) > proposalTitleRunes {
		t = t[:proposalTitleRunes]
	}
	amount := "none"
	if p.AmountMicros != 0 {
		amount = microDollars(p.AmountMicros)
	}
	return string(t), "Proposal: " + p.ID + "\n" +
		"Kind: " + p.Kind + "\n" +
		"Amount: " + amount + "\n" +
		"Expires: " + p.ExpiresAt.UTC().Format(time.RFC3339) + "\n\n" +
		"Text:\n" + p.Text + "\n\n" +
		proposalApprovalLine
}
