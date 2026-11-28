package polecat

import (
	"slices"
	"testing"
)

// TestWorkstateHandedBackHook is the gt-4145ui regression: a still-set hook the
// caller reports as handed back must not be hook-still-set, while the failed
// push and recorded cleanup_status refusals keep firing.
func TestWorkstateHandedBackHook(t *testing.T) {
	t.Parallel()
	// An idle seat that ended clean, its hook reference still set but not safe
	// (the work no longer belongs to it).
	base := func(edit func(*WorkstateFacts)) WorkstateFacts {
		f := WorkstateFacts{
			State: StateIdle, CleanupStatus: CleanupClean,
			GitStateSource: GitStateSourceRecorded,
			HookBead:       "gt-handed-back", HookBeadSafe: false,
		}
		edit(&f)
		return f
	}
	tests := []struct {
		name          string
		facts         WorkstateFacts
		wantHookStill bool
		wantReason    string
	}{
		{"handed_back", base(func(f *WorkstateFacts) { f.HookHandedBack = true }), false, "reusable"},
		{"no_fact", base(func(*WorkstateFacts) {}), true, "hook-still-set"},
		{"failed_push", base(func(f *WorkstateFacts) { f.HookHandedBack, f.PushFailed = true, true }), false, "push-failed"},
		{"cleanup", base(func(f *WorkstateFacts) { f.HookHandedBack, f.CleanupStatus = true, CleanupUncommitted }), false, "cleanup-has_uncommitted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := DecideWorkstate(NewWorkstateInput(tt.facts))
			hookSet := slices.Contains(d.Blockers, "has work on hook (gt-handed-back)")
			if hookSet != tt.wantHookStill {
				t.Errorf("hook-still-set = %v, want %v (reason %s, blockers %v)", hookSet, tt.wantHookStill, d.Reason, d.Blockers)
			}
			if d.Reason != tt.wantReason {
				t.Errorf("reason = %q, want %q", d.Reason, tt.wantReason)
			}
		})
	}
}
