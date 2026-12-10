package daemon

import (
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/update"
)

// updateRunFailedItem is the failed-run item of a run that ended failed or
// aborted without rolling back. A rolled-back run reports nothing here: its
// rolled-back item already names what it restored (gt-yzu00m).
func updateRunFailedItem(st update.State) (attention.Item, bool) {
	if st.Rollback != nil || (st.Outcome != update.OutcomeFailed && st.Outcome != update.OutcomeAborted) {
		return attention.Item{}, false
	}
	step, detail := string(st.Current), ""
	for _, s := range st.Steps {
		if s.Result == update.ResultFailed {
			step, detail = string(s.Name), s.Detail
			break
		}
	}
	return attention.UpdateRunFailedItem(greenRefShortSHA(st.Target.SHA), string(st.Outcome), step, detail), true
}
