package testutil

import "testing"

// failIfDoltServerFailed fails t with the recorded Dolt server cause, if there
// is one, and reports whether it did. A recorder t returns after Fatalf, so a
// caller that returns must not read a server already known dead.
func failIfDoltServerFailed(t testing.TB, v *doltVerdict) bool {
	t.Helper()
	if err := v.current(); err != nil {
		t.Fatalf("shared test Dolt server failed earlier: %v", err)
		return true
	}
	return false
}
