package testutil

import "testing"

// failIfDoltServerFailed fails t with the recorded Dolt server cause, if there is one.
func failIfDoltServerFailed(t testing.TB, v *doltVerdict) {
	t.Helper()
	if err := v.current(); err != nil {
		t.Fatalf("shared test Dolt server failed earlier: %v", err)
	}
}
