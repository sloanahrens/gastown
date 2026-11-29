// Package vetsummary writes the integration vet's summary line, so the tool
// that prints it and the gate that reads it back share one definition of the
// format.
package vetsummary

import (
	"fmt"
	"time"
)

// Line returns the integration vet's success line for the given package and
// module counts and wall time, without a trailing newline.
func Line(packages, modules int, wall time.Duration) string {
	return fmt.Sprintf("integration vet: %d packages in %d modules type-check with -tags integration in %s", packages, modules, wall)
}
