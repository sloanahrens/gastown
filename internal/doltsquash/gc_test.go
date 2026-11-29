package doltsquash

import "testing"

// TestSquashRehearseGCStatement pins the statement the daemon's gc sends: the
// full gc at archive level 0, as measured under gt-k3u2e.
func TestSquashRehearseGCStatement(t *testing.T) {
	t.Parallel()
	const want = "CALL dolt_gc('--full', '--archive-level=0')"
	if GCFullStatement != want {
		t.Fatalf("GCFullStatement = %q, want %q", GCFullStatement, want)
	}
}
