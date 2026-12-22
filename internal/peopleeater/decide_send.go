package peopleeater

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// SendDecision posts the decision Prepared holds, with the operator key, and returns the process
// exit code. A posted decision prints "<id> approved" or "<id> rejected" to out and returns 0. A
// failure prints one line to errw and returns 1: a proposal that is no longer held and a refused
// key each get their own message, and any other error is named as a failed post. The key is never
// written to out or errw.
func SendDecision(ctx context.Context, p Prepared, out, errw io.Writer, d DecideDeps) int {
	err := d.Post(ctx, p.Args.URL, p.Key, p.Args.ID, p.Args.Decision)
	switch {
	case errors.Is(err, ErrSettled):
		_, _ = fmt.Fprintf(errw, "gt-pe-decide: proposal %s is no longer held\n", p.Args.ID)
		return 1
	case errors.Is(err, ErrUnauthorized):
		_, _ = fmt.Fprintln(errw, "gt-pe-decide: the operator key was refused")
		return 1
	case err != nil:
		_, _ = fmt.Fprintf(errw, "gt-pe-decide: post failed: %v\n", err)
		return 1
	}
	// The decision is already recorded, so a failed write is reported as such; the exit code
	// carries it, and a failed write to errw is not reported again.
	if _, err := fmt.Fprintf(out, "%s %s\n", p.Args.ID, p.Args.Decision); err != nil {
		_, _ = fmt.Fprintf(errw, "gt-pe-decide: decision posted, but writing the result failed: %v\n", err)
		return 1
	}
	return 0
}
