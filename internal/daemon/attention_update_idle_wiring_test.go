package daemon

import "testing"

// TestAttentionUpdateIdleWiring: the sources the attention tick builds hold the
// Daemon's update patrol decision as updateIdle, so the job-overdue collector
// reads the decision the patrol recorded. A dropped or mis-wired line in
// attentionSources fails here.
func TestAttentionUpdateIdleWiring(t *testing.T) {
	t.Parallel()
	t.Run("sources hold a non-nil updateIdle", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, refusalsTick)
		if s := f.d.attentionSources(refusalsTick); s.updateIdle == nil {
			t.Fatalf("attentionSources left updateIdle nil; the job-overdue collector cannot see the update patrol's decision")
		}
	})
	t.Run("updateIdle follows the Daemon's nothing-due decision", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, refusalsTick)
		s := f.d.attentionSources(f.now)
		f.d.noteUpdateNotDue(updateNotDueNothing)
		if !s.updateIdle(f.now) {
			t.Fatalf("updateIdle(%s) after noting nothing due = false, want true", f.now)
		}
		f.d.clearUpdateNotDue()
		if s.updateIdle(f.now) {
			t.Fatalf("updateIdle(%s) after clearing the decision = true, want false", f.now)
		}
	})
}
