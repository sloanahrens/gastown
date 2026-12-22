package peopleeater

import (
	"context"
	"fmt"
	"io"
)

// DecideDeps are the seams PrepareDecision reads the operator key through, fetches the held
// proposals with, and posts a decision with, so each refusal is driven by a fake.
type DecideDeps struct {
	ReadKey func(path string) (string, error)
	Fetch   func(ctx context.Context, baseURL, key string) ([]Proposal, error)
	Post    func(ctx context.Context, baseURL, key, id, decision string) error
}

// Prepared is a decision the operator confirmed: the parsed arguments and the key it is sent with.
type Prepared struct {
	Args DecideArgs
	Key  string
}

// PrepareDecision parses args, reads the operator key, fetches the held proposals and shows the
// one args name, then asks the operator to type yes. ok is true only when he typed yes, and then
// Prepared holds the decision to send. Otherwise exit is the process exit code and nothing is
// sent. The key is never written to out or errw.
func PrepareDecision(ctx context.Context, args []string, in io.Reader, out, errw io.Writer, d DecideDeps) (p Prepared, exit int, ok bool) {
	a, err := ParseDecideArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(errw, "gt-pe-decide: %v\n", err)
		return Prepared{}, 2, false
	}
	key, err := d.ReadKey(a.KeyFile)
	if err != nil {
		_, _ = fmt.Fprintf(errw, "gt-pe-decide: key: %v\n", err)
		return Prepared{}, 1, false
	}
	proposals, err := d.Fetch(ctx, a.URL, key)
	if err != nil {
		_, _ = fmt.Fprintf(errw, "gt-pe-decide: fetch: %v\n", err)
		return Prepared{}, 1, false
	}
	held, found := heldProposal(proposals, a.ID)
	if !found {
		_, _ = fmt.Fprintf(errw, "gt-pe-decide: proposal %s is not held\n", a.ID)
		return Prepared{}, 1, false
	}
	// A summary the operator cannot read must not be followed by a yes prompt, so a failed write
	// stops here. The exit code carries the failure, so a failed write to errw is not reported.
	if _, err := io.WriteString(out, ProposalSummary(held)); err != nil {
		_, _ = fmt.Fprintf(errw, "gt-pe-decide: write proposal: %v\n", err)
		return Prepared{}, 1, false
	}
	verb := "refuse"
	if a.Decision == "approved" {
		verb = "approve"
	}
	// A read or write error counts as not confirmed, so the decision is never sent by default.
	yes, err := ConfirmYes(in, out, "Type yes to "+verb+" this proposal:")
	if err != nil || !yes {
		_, _ = fmt.Fprintln(errw, "not confirmed, nothing sent")
		return Prepared{}, 1, false
	}
	return Prepared{Args: a, Key: key}, 0, true
}

// heldProposal returns the proposal with id from proposals, and whether there is one.
func heldProposal(proposals []Proposal, id string) (Proposal, bool) {
	for _, p := range proposals {
		if p.ID == id {
			return p, true
		}
	}
	return Proposal{}, false
}
