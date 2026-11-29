package patrolscan

import (
	"errors"
	"strings"
	"testing"
)

// fakeStaleHookEnv adds the stale-hook clear to fakeReapEnv, recording the
// clear and the recovery read in one order.
type fakeStaleHookEnv struct {
	*fakeReapEnv
	clearErr error
	clears   int
	order    []string
}

func (f *fakeStaleHookEnv) ClearStaleHook(_, p string) (bool, error) {
	f.clears++
	f.order = append(f.order, "clear:"+p)
	if f.clearErr != nil {
		return false, f.clearErr
	}
	return true, nil
}

func (f *fakeStaleHookEnv) Recovery(rig, p string) (Recovery, error) {
	f.order = append(f.order, "recovery:"+p)
	return f.fakeReapEnv.Recovery(rig, p)
}

// TestReapClearsAStaleHookBeforeTheVerdict guards gt-i1vjpv: a dead seat with
// no assigned work, or only closed work, clears its stale hook before the
// recovery verdict is read.
func TestReapClearsAStaleHookBeforeTheVerdict(t *testing.T) {
	t.Parallel()
	for _, work := range []*Work{nil, {ID: "gt-9", Status: "closed"}} {
		env := eligible()
		if work != nil {
			env.work["onyx"] = work
		}
		hook := &fakeStaleHookEnv{fakeReapEnv: env}
		reapScanner(hook, ReapOptions{}).Tick("gastown")
		if got := strings.Join(hook.order, ","); got != "clear:onyx,recovery:onyx" {
			t.Fatalf("work %v: events = %q; want the clear before the verdict", work, got)
		}
	}
}

// TestReapStaleHookSkippedAndFailed guards gt-i1vjpv: a dry run and a seat
// with live assigned work never clear, and a failed clear is Unknown with
// nothing removed.
func TestReapStaleHookSkippedAndFailed(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name  string
		dry   bool
		work  *Work
		err   error
		calls int
		want  Outcome
	}{
		{"dry run", true, nil, nil, 0, OutcomeWouldReap},
		{"live assigned work", false, &Work{ID: "gt-9", Status: "in_progress"}, nil, 0, ""},
		{"clear error", false, nil, errors.New("gateway unreadable"), 1, OutcomeUnknown},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := eligible()
			if row.work != nil {
				env.work["onyx"] = row.work
			}
			hook := &fakeStaleHookEnv{fakeReapEnv: env, clearErr: row.err}
			f, ok := reapFinding(t, reapScanner(hook, ReapOptions{DryRun: row.dry}).Tick("gastown"), "onyx")
			if ok != (row.want != "") || ok && f.Outcome != row.want {
				t.Fatalf("finding = %+v, %v; want %q", f, ok, row.want)
			}
			if hook.clears != row.calls {
				t.Fatalf("clear called %d times, want %d", hook.clears, row.calls)
			}
			if row.err != nil && !strings.Contains(f.Detail, row.err.Error()) {
				t.Errorf("detail = %q; want the failed clear named", f.Detail)
			}
			if len(env.reaped) != 0 {
				t.Fatalf("reaped %v, want none", env.reaped)
			}
		})
	}
}
