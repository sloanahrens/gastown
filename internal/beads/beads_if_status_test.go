package beads

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestUpdateIfStatusSendsTheGuardWithTheStatus: the guard sits beside its --status; empty IfStatus sends none.
func TestUpdateIfStatusSendsTheGuardWithTheStatus(t *testing.T) {
	t.Parallel()
	status := "hooked"
	for _, tc := range []struct{ guard, want string }{
		{guard: "open", want: "--status=hooked --if-status=open"},
		{guard: "", want: "--status=hooked"},
	} {
		var argv []string
		b := New(t.TempDir(), WithRunner(func(_ context.Context, args []string) ([]byte, []byte, error) {
			argv = args
			return nil, nil, nil
		}))
		if err := b.Update("gt-guard", UpdateOptions{Status: &status, IfStatus: tc.guard}); err != nil {
			t.Fatalf("Update error = %v, want nil", err)
		}
		joined := strings.Join(argv, " ")
		if !strings.Contains(joined, tc.want) || (tc.guard == "" && strings.Contains(joined, "--if-status")) {
			t.Errorf("IfStatus %q: bd argv %q, want it to contain %q", tc.guard, joined, tc.want)
		}
	}
}

// TestUpdateIfAssigneeSendsItsOwnArgv: a non-nil IfAssignee sends --if-assignee=
// with the value, an empty value included; nil sends no guard at all.
func TestUpdateIfAssigneeSendsItsOwnArgv(t *testing.T) {
	t.Parallel()
	empty, alice := "", "alice"
	status := "hooked"
	for _, tc := range []struct {
		name  string
		guard *string
		want  []string
	}{
		{name: "nil sends no guard", want: nil},
		{name: "empty requires unassigned", guard: &empty, want: []string{"--if-assignee="}},
		{name: "a name requires that assignee", guard: &alice, want: []string{"--if-assignee=alice"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var argv []string
			b := New(t.TempDir(), WithRunner(func(_ context.Context, args []string) ([]byte, []byte, error) {
				argv = args
				return nil, nil, nil
			}))
			if err := b.Update("gt-guard", UpdateOptions{Status: &status, IfAssignee: tc.guard}); err != nil {
				t.Fatalf("Update error = %v, want nil", err)
			}
			var got []string
			for _, arg := range argv {
				if strings.HasPrefix(arg, "--if-assignee") {
					got = append(got, arg)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("bd argv carries %q, want %q", got, tc.want)
			}
		})
	}
}

// TestUpdateIfStatusExit13IsErrGuardNotHeld: bd's exit 13 under an IfStatus write is ErrGuardNotHeld.
func TestUpdateIfStatusExit13IsErrGuardNotHeld(t *testing.T) {
	t.Parallel()
	status := "hooked"
	b := New(t.TempDir(), WithRunner(func(context.Context, []string) ([]byte, []byte, error) {
		return nil, []byte("precondition failed"), exitStatusErr(13)
	}))
	if err := b.Update("gt-guard", UpdateOptions{Status: &status, IfStatus: "open"}); !errors.Is(err, ErrGuardNotHeld) {
		t.Fatalf("Update error = %v, want ErrGuardNotHeld", err)
	}
}
