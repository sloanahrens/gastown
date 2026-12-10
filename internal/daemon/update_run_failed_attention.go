package daemon

import (
	"context"
	"errors"
	"strings"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/update"
)

// collectUpdateRunFailed raises the failed-run item of the update's last run
// when it ended failed or aborted without rolling back. No state raises
// nothing; a state that cannot be read fails the collection, so the previous
// tick's item is kept (gt-o4spre).
func (s *attentionSources) collectUpdateRunFailed(_ context.Context) ([]attention.Item, error) {
	st, err := (&update.Store{Dir: update.Dir(s.d.config.TownRoot)}).Read()
	if errors.Is(err, update.ErrNoState) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	it, ok := updateRunFailedItem(st)
	if !ok {
		return nil, nil
	}
	return []attention.Item{it}, nil
}

// updateRunFailedOwned picks the failed-run items out of the kind's previous
// items, so a failed collector keeps only its own (collectAttention).
func updateRunFailedOwned(it attention.Item) bool {
	return it.Kind == attention.KindUpdateRunFailed && strings.HasPrefix(it.Key, "update-run-failed:")
}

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
