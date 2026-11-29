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
// fail their step; gc compares against the after-swap record and reports a moved tip as not compared.
func TestSquashRehearsePlan(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, got any, err error, want any, wantErr string, records, wantRecords int) {
		t.Helper()
		if records != wantRecords {
			t.Fatalf("Record calls = %d, want %d", records, wantRecords)
		}
		if wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Fatalf("Do() error = %v, want it to hold %q", err, wantErr)
			}
			return
		}
		if err != nil {
			t.Fatalf("Do() error = %v, want nil", err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Do() = %#v, want %#v", got, want)
		}
	}
	step := func(t *testing.T, steps []Step, name string) Step {
		t.Helper()
		for _, s := range steps {
			if s.Name == name {
				return s
			}
		}
		t.Fatalf("no step named %q", name)
		return Step{}
	}
	var names []string
	for _, s := range Plan(Engine{}) {
		names = append(names, s.Name)
	}
	if got := strings.Join(names, ","); got != "squash,after-swap,retain,gc" {
		t.Fatalf("step names = %q, want squash,after-swap,retain,gc", got)
	}

	retained := doltsquash.RetainResult{Due: true, Compared: 1, Dropped: true, Reason: "dropped both branches"}
	retain := func(t *testing.T, r doltsquash.RetainResult, err error) (any, error) {
		t.Helper()
		steps := Plan(Engine{Retain: func(context.Context) (doltsquash.RetainResult, error) { return r, err }})
		return step(t, steps, "retain").Do(t.Context())
	}
	got, err := retain(t, retained, nil)
	check(t, got, err, retained, "", 0, 0)
	got, err = retain(t, doltsquash.RetainResult{}, errors.New("retain refused"))
	check(t, got, err, nil, "retain refused", 0, 0)
	got, err = retain(t, doltsquash.RetainResult{Reason: "kept both branches"}, nil)
	check(t, got, err, nil, "kept both branches", 0, 0)

	after := doltsquash.Before{Tip: "t", Tables: []doltsquash.TableState{{Table: "a", Rows: 1, Hash: "ha"}}}
	gc := func(t *testing.T, gcErr error, post doltsquash.Before, recordErr error) (any, error, int) {
		t.Helper()
		calls := 0
		steps := Plan(Engine{
			GC: func(context.Context) error { return gcErr },
			Record: func(context.Context) (doltsquash.Before, error) {
				calls++
				if calls == 1 && gcErr == nil {
					return after, nil
				}
				return post, recordErr
			},
		})
		if _, err := step(t, steps, "after-swap").Do(t.Context()); err != nil {
			t.Fatalf("after-swap Do() = %v, want nil", err)
		}
		got, err := step(t, steps, "gc").Do(t.Context())
		return got, err, calls - 1
	}
	got, err, records := gc(t, nil, after, nil)
	check(t, got, err, gcResult{Record: after, Compared: true}, "", records, 1)
	got, err, records = gc(t, errors.New("gc refused"), doltsquash.Before{}, nil)
	check(t, got, err, nil, "gc refused", records, 0)
	got, err, records = gc(t, nil, doltsquash.Before{}, errors.New("record refused"))
	check(t, got, err, nil, "record refused", records, 1)
	got, err, records = gc(t, nil, doltsquash.Before{Tip: "moved"}, nil)
	check(t, got, err, gcResult{Record: doltsquash.Before{Tip: "moved"}, Compared: false}, "", records, 1)
	got, err, records = gc(t, nil, doltsquash.Before{Tip: "t", Tables: []doltsquash.TableState{{Table: "a", Rows: 1, Hash: "hx"}}}, nil)
	check(t, got, err, nil, `table "a"`, records, 1)
}
