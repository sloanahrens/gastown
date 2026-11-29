package squashrehearsal

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// TestSquashRehearsePlan: Plan orders squash, after-swap, retain and gc; failures
// fail their step; gc compares against after-swap's record and refuses without one.
func TestSquashRehearsePlan(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, got any, err error, want any, wantErr string) {
		switch {
		case wantErr != "":
			if err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Fatalf("Do() error = %v, want it to hold %q", err, wantErr)
			}
		case err != nil || !reflect.DeepEqual(got, want):
			t.Fatalf("Do() = %#v, %v, want %#v", got, err, want)
		}
	}
	do := func(t *testing.T, steps []Step, name string) (any, error) {
		for _, s := range steps {
			if s.Name == name {
				return s.Do(t.Context())
			}
		}
		t.Fatalf("no step named %q", name)
		return nil, nil
	}
	var names []string
	for _, s := range Plan(Engine{}) {
		names = append(names, s.Name)
	}
	if got := strings.Join(names, ","); got != "squash,after-swap,retain,gc" {
		t.Fatalf("step names = %q, want squash,after-swap,retain,gc", got)
	}
	retain := func(t *testing.T, r doltsquash.RetainResult, err error, want any, wantErr string) {
		got, gotErr := do(t, Plan(Engine{Retain: func(context.Context) (doltsquash.RetainResult, error) { return r, err }}), "retain")
		check(t, got, gotErr, want, wantErr)
	}
	retained := doltsquash.RetainResult{Due: true, Compared: 1, Dropped: true, Reason: "dropped both branches"}
	retain(t, retained, nil, retained, "")
	retain(t, doltsquash.RetainResult{}, errors.New("retain refused"), nil, "retain refused")
	retain(t, doltsquash.RetainResult{Reason: "kept both branches"}, nil, nil, "kept both branches")
	after := doltsquash.Before{Tip: "t", Tables: []doltsquash.TableState{{Table: "a", Rows: 1, Hash: "ha"}}}
	gc := func(t *testing.T, gcErr error, post doltsquash.Before, recordErr error, swap bool, wantRecords int, want any, wantErr string) {
		calls, swapped := 0, false
		steps := Plan(Engine{
			GC: func(context.Context) error { return gcErr },
			Record: func(context.Context) (doltsquash.Before, error) {
				if !swapped {
					return after, nil
				}
				calls++
				return post, recordErr
			},
		})
		if swap {
			if _, err := do(t, steps, "after-swap"); err != nil {
				t.Fatalf("after-swap Do() = %v, want nil", err)
			}
			swapped = true
		}
		got, err := do(t, steps, "gc")
		if calls != wantRecords {
			t.Fatalf("gc made %d Record calls, want %d", calls, wantRecords)
		}
		check(t, got, err, want, wantErr)
	}
	gc(t, nil, after, nil, true, 1, gcResult{Record: after, Compared: true}, "")
	gc(t, errors.New("gc refused"), doltsquash.Before{}, nil, true, 0, nil, "gc refused")
	gc(t, nil, doltsquash.Before{}, errors.New("record refused"), true, 1, nil, "record refused")
	gc(t, nil, doltsquash.Before{Tip: "moved"}, nil, true, 1, gcResult{Record: doltsquash.Before{Tip: "moved"}, Compared: false}, "")
	gc(t, nil, doltsquash.Before{Tip: "t", Tables: []doltsquash.TableState{{Table: "a", Rows: 1, Hash: "hx"}}}, nil, true, 1, nil, `table "a"`)
	gc(t, nil, doltsquash.Before{}, nil, false, 0, nil, "after-swap")
}
