package peopleeater

import (
	"context"
	"fmt"
	"io"
)

// DecideDeps are the seams PrepareDecision uses, so each refusal is driven by a fake.
type DecideDeps struct {
	Geteuid  func() int
	ReadKey  func(path string) (string, error)
	Fetch    func(ctx context.Context, baseURL, key string) ([]Proposal, error)
	Password func() (release func(), err error)
	Post     func(ctx context.Context, baseURL, key, id, decision string) error
}

// Prepared is a decision the operator confirmed: the parsed arguments and the key it is sent with.
type Prepared struct {
	Args DecideArgs
	Key  string
}

// PrepareDecision shows the held proposal and calls Password for a fresh sudo password; ok is true
// only when Password succeeds, having called its release once. Otherwise nothing is sent and exit
// is the process exit code. The key is never written to out or errw.
func PrepareDecision(ctx context.Context, args []string, out, errw io.Writer, d DecideDeps) (p Prepared, exit int, ok bool) {
	a, err := ParseDecideArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(errw, "gt-pe-decide: %v\n", err)
		return Prepared{}, 2, false
	}
	// sudo -v asks nothing of a root process, so a nil or root euid is refused before the key is read.
	if d.Geteuid == nil || d.Geteuid() == 0 {
		_, _ = fmt.Fprintln(errw, "gt-pe-decide: refusing to decide without a non-root euid: sudo asks for no password")
		return Prepared{}, 1, false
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
	// A summary the operator cannot read must not be followed by a password prompt, so a failed
	// write stops here. The exit code carries the failure, so a failed write to errw is not reported.
	if _, err := io.WriteString(out, ProposalSummary(held)); err != nil {
		_, _ = fmt.Fprintf(errw, "gt-pe-decide: write proposal: %v\n", err)
		return Prepared{}, 1, false
	}
	verb := "refuse"
	if a.Decision == "approved" {
		verb = "approve"
	}
	// The verb line and the password are one ask: a failed write, a missing seam or a failed
	// password counts as not confirmed, so the decision is never sent by default.
	if _, err := fmt.Fprintf(out, "The sudo password entered next will %s this proposal:\n", verb); err != nil {
		_, _ = fmt.Fprintln(errw, "not confirmed, nothing sent")
		return Prepared{}, 1, false
	}
	if d.Password == nil {
		_, _ = fmt.Fprintln(errw, "not confirmed, nothing sent")
		return Prepared{}, 1, false
	}
	release, err := d.Password()
	if err != nil {
		_, _ = fmt.Fprintln(errw, "not confirmed, nothing sent")
		return Prepared{}, 1, false
	}
	if release != nil {
		release()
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
