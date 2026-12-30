package peopleeater

import (
	"strings"
	"testing"
	"time"
)

// proposalDecideLines are the last two lines of every proposal bead, spelled out here so a
// change to the wording fails the test.
const proposalDecideLines = "To decide, run gt-pe-decide approve <id> or gt-pe-decide refuse <id>, with <id> the proposal id on the first line.\n" +
	"Adding a label or closing this bead records no decision."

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
			wantDesc:  "Proposal: p-1\nKind: email\nAmount: $12.34\nExpires: 2026-12-24T07:00:00Z\n\nText:\nHello there.\n\n" + proposalDecideLines},
		{name: "a zero amount reads none",
			p:         Proposal{ID: "p-2", Kind: "refund", Text: "Refund the order.", ExpiresAt: expires},
			wantTitle: "proposal: refund p-2",
			wantDesc:  "Proposal: p-2\nKind: refund\nAmount: none\nExpires: 2026-12-24T07:00:00Z\n\nText:\nRefund the order.\n\n" + proposalDecideLines},
		{name: "the text comes back verbatim, carriage return and leading space included, after the id line",
			p:         Proposal{ID: "p-3", Kind: "email", Text: "Proposal: other\r\n  leading space", AmountMicros: 500_000, ExpiresAt: expires},
			wantTitle: "proposal: email p-3",
			wantDesc:  "Proposal: p-3\nKind: email\nAmount: $0.50\nExpires: 2026-12-24T07:00:00Z\n\nText:\nProposal: other\r\n  leading space\n\n" + proposalDecideLines},
		{name: "a proposal with no expiry says Expires: never",
			p:         Proposal{ID: "p-4", Kind: "post", Text: "A held post draft."},
			wantTitle: "proposal: post p-4",
			wantDesc:  "Proposal: p-4\nKind: post\nAmount: none\nExpires: never\n\nText:\nA held post draft.\n\n" + proposalDecideLines},
		{name: "a title over 100 runes is cut to 100 runes, not bytes",
			p:         Proposal{ID: strings.Repeat("é", 120), Kind: "email", Text: "Long title.", ExpiresAt: expires},
			wantTitle: "proposal: email " + strings.Repeat("é", 84),
			wantDesc:  "Proposal: " + strings.Repeat("é", 120) + "\nKind: email\nAmount: none\nExpires: 2026-12-24T07:00:00Z\n\nText:\nLong title.\n\n" + proposalDecideLines},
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

func TestProposalBeadDecisionLines(t *testing.T) {
	t.Parallel()
	// A text holding a "Proposal: other" line must not be read as the id line.
	p := Proposal{ID: "p-9", Kind: "email", Text: "Proposal: other\nbody", ExpiresAt: time.Date(2026, time.December, 24, 7, 0, 0, 0, time.UTC)}
	_, desc := ProposalBeadText(p)
	if first, _, _ := strings.Cut(desc, "\n"); first != "Proposal: p-9" {
		t.Errorf("ProposalBeadText first line = %q; want %q", first, "Proposal: p-9")
	}
	if !strings.Contains(desc, "\n\nText:\nProposal: other\nbody\n\n") {
		t.Errorf("ProposalBeadText description = %q; want the text block kept unchanged", desc)
	}
	if strings.Contains(desc, "operator-approved") {
		t.Errorf("ProposalBeadText description = %q; want no line naming operator-approved", desc)
	}
}
