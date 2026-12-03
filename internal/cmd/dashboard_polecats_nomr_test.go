package cmd

import "testing"

// TestDashboardPolecatsNoMR: a seat that must be re-classified (empty cache)
// reads no merge request, so the dashboard's polecat rows stop loading the rig's
// index. cacheKeySeat's runner counts every bd call that names merge-request in
// any spelling, so a zero count is the assertion that no recorded call carries
// the label.
func TestDashboardPolecatsNoMR(t *testing.T) {
	t.Parallel()
	desc, mrReads, cache, poll := cacheKeySeatWithCache(t)
	// Positive control: a merge-request read sent through the seat's own store
	// reaches the counter, so a zero count below means the seat sent none.
	if _, err := loadPolecatMRIndex(cache.openBeads(t.TempDir()), "gastown"); err != nil {
		t.Fatalf("control merge-request read: %v", err)
	}
	if *mrReads == 0 {
		t.Fatal("control merge-request read was not counted, so a zero count proves nothing")
	}
	before := *mrReads
	*desc = "hook_bead: gt-gone"
	poll()
	if n := *mrReads - before; n != 0 {
		t.Fatalf("re-classifying one seat read the rig's merge requests %d times, want 0", n)
	}
}
