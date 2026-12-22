package peopleeater

import (
	"testing"
	"time"
)

func TestProposalSummary(t *testing.T) {
	t.Parallel()
	// expires is 09:00 at UTC+2, which the summary reads as 07:00 UTC.
	expires := time.Date(2026, time.December, 24, 9, 0, 0, 0, time.FixedZone("UTC+2", 2*60*60))
	cases := []struct {
		name, want string
		p          Proposal
	}{
		{name: "the lines come in order, the amount is dollars and the expiry is UTC",
			p:    Proposal{ID: "p-1", Kind: "email", Text: "Hello there.", AmountMicros: 12_340_000, ExpiresAt: expires},
			want: "Proposal: p-1\nKind: email\nAmount: $12.34\nExpires: 2026-12-24T07:00:00Z\n\nText:\nHello there.\n"},
		{name: "a zero amount reads none",
			p:    Proposal{ID: "p-2", Kind: "refund", Text: "Refund the order.", ExpiresAt: expires},
			want: "Proposal: p-2\nKind: refund\nAmount: none\nExpires: 2026-12-24T07:00:00Z\n\nText:\nRefund the order.\n"},
		{name: "the text comes back verbatim, a line that forges the id, a carriage return and a leading space included",
			p:    Proposal{ID: "p-3", Kind: "email", Text: "Proposal: other\r\n  leading space", AmountMicros: 500_000, ExpiresAt: expires},
			want: "Proposal: p-3\nKind: email\nAmount: $0.50\nExpires: 2026-12-24T07:00:00Z\n\nText:\nProposal: other\r\n  leading space\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ProposalSummary(tc.p); got != tc.want {
				t.Errorf("ProposalSummary = %q; want %q", got, tc.want)
			}
		})
	}
}
