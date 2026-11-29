package squashrehearsal

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// TestSquashRehearseWrapSquash holds wrapSquash to replacing only the step
// named "squash" with its traffic-wrapped form, keeping the others and their
// order, and to refusing a plan that has no squash step.
func TestSquashRehearseWrapSquash(t *testing.T) {
	t.Parallel()
	t.Run("only the squash step carries the traffic", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ticks := make(chan time.Time, 1)
			tr := Traffic{
				Round:  func(_ context.Context, n int) (BDWrite, error) { return BDWrite{Round: n}, nil },
				Ticks:  func() (<-chan time.Time, func()) { return ticks, func() {} },
				Verify: func(context.Context, BDWrite) error { return nil },
			}
			plan := []Step{
				{Name: "before", Do: func(context.Context) (any, error) { return "before result", nil }},
				{Name: "squash", Do: func(context.Context) (any, error) {
					ticks <- time.Time{}
					synctest.Wait()
					return "squashed", nil
				}},
				{Name: "after", Do: func(context.Context) (any, error) { return "after result", nil }},
			}
			got, err := wrapSquash(plan, tr)
			if err != nil {
				t.Fatalf("wrapSquash() = %v, want nil", err)
			}
			var names []string
			for _, s := range got {
				names = append(names, s.Name)
			}
			if !slices.Equal(names, []string{"before", "squash", "after"}) {
				t.Fatalf("step names = %v, want before, squash, after in order", names)
			}
			for _, n := range []struct {
				index int
				want  string
			}{{0, "before result"}, {2, "after result"}} {
				if v, err := got[n.index].Do(t.Context()); err != nil || v != n.want {
					t.Fatalf("step %d = %v, %v, want %q and no error", n.index, v, err, n.want)
				}
			}
			v, err := got[1].Do(t.Context())
			if err != nil {
				t.Fatalf("squash step Do() = %v, want nil", err)
			}
			if res, ok := v.(trafficStepResult); !ok || res.Squash != "squashed" || res.Traffic.During != 1 || len(res.Traffic.Writes) != 3 {
				t.Fatalf("squash step result = %#v, want the squash result and its traffic", v)
			}
		})
	})
	t.Run("a plan without a squash step is refused", func(t *testing.T) {
		t.Parallel()
		got, err := wrapSquash([]Step{{Name: "before"}, {Name: "after"}}, Traffic{})
		if err == nil || !strings.Contains(err.Error(), `the plan has no step named "squash"`) || got != nil {
			t.Fatalf("wrapSquash() = %v, %v, want a refusal naming the missing squash step and no steps", got, err)
		}
	})
}
