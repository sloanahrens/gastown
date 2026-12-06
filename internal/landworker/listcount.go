package landworker

import "github.com/steveyegge/gastown/internal/land"

// noteListCount logs the ready list count on the first list and each change (gt-ijgohw).
func (w *Worker) noteListCount(n int) {
	if w.listCountLogged && n == w.loggedListCount {
		return
	}
	w.listCountLogged, w.loggedListCount = true, n
	w.logf("listed %d %s bead(s)", n, land.LabelReadyToLand)
}
