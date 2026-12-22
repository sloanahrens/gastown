package peopleeater

import (
	"strings"
	"testing"
	"time"
)

// proposalApproveLine is the last line of every proposal bead, spelled out here so a
// change to the wording fails the test.
const proposalApproveLine = "To approve, add the label operator-approved. Closing this bead without that label refuses the proposal."

func TestProposalBeadText(t *testing.T) {
	t.Parallel()
	// expires is 09:00 at UTC+2, which the bead reads as 07:00 UTC.
	expires := time.Date(2026, time.December, 24, 9, 0, 0, 0, time.FixedZone("UTC+2", 2*60*60))
	cases := []struct {
		name, wantTitle, wantDesc string
		p                         Proposal
	}{
		{name: "the title and the description lines come in order and the amount is dollars",
			p:         Proposal{ID: "p-1", Kind: "email", Text: "Hello there.", AmountMicros: 12_340_000, ExpiresAt: expires},
			wantTitle: "proposal: email p-1",
			wantDesc:  "Proposal: p-1\nKind: email\nAmount: $12.34\nExpires: 2026-12-24T07:00:00Z\n\nText:\nHello there.\n\n" + proposalApproveLine},
		{name: "a zero amount reads none",
			p:         Proposal{ID: "p-2", Kind: "refund", Text: "Refund the order.", ExpiresAt: expires},
			wantTitle: "proposal: refund p-2",
			wantDesc:  "Proposal: p-2\nKind: refund\nAmount: none\nExpires: 2026-12-24T07:00:00Z\n\nText:\nRefund the order.\n\n" + proposalApproveLine},
		{name: "the text comes back verbatim, carriage return and leading space included, after the id line",
			p:         Proposal{ID: "p-3", Kind: "email", Text: "Proposal: other\r\n  leading space", AmountMicros: 500_000, ExpiresAt: expires},
			wantTitle: "proposal: email p-3",
			wantDesc:  "Proposal: p-3\nKind: email\nAmount: $0.50\nExpires: 2026-12-24T07:00:00Z\n\nText:\nProposal: other\r\n  leading space\n\n" + proposalApproveLine},
		{name: "a title over 100 runes is cut to 100 runes, not bytes",
			p:         Proposal{ID: strings.Repeat("é", 120), Kind: "email", Text: "Long title.", ExpiresAt: expires},
			wantTitle: "proposal: email " + strings.Repeat("é", 84),
			wantDesc:  "Proposal: " + strings.Repeat("é", 120) + "\nKind: email\nAmount: none\nExpires: 2026-12-24T07:00:00Z\n\nText:\nLong title.\n\n" + proposalApproveLine},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			title, desc := ProposalBeadText(tc.p)
			if title != tc.wantTitle {
				t.Errorf("ProposalBeadText title = %q; want %q", title, tc.wantTitle)
			}
			if desc != tc.wantDesc {
				t.Errorf("ProposalBeadText description = %q; want %q", desc, tc.wantDesc)
			}
		})
	}
}
