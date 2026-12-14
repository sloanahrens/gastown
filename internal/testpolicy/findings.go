package testpolicy

import (
	"fmt"
	"io"
)

// writeFindings prints each violation unindented and in order, so the gate excerpt names it.
func writeFindings(w io.Writer, vs []Violation) {
	for _, v := range vs {
		fmt.Fprintln(w, v.String())
	}
}
