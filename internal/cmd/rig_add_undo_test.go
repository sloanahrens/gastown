package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestRigAddUndo(t *testing.T) {
	t.Parallel()
	routeErr, entryErr := errors.New("route refused"), errors.New("registry refused")
	for _, tt := range []struct {
		name, nilSeam string
		rErr, eErr    error
		want          string
	}{
		{"order and arguments", "", nil, nil, "[remove /town gt- delete /town/mayor/rigs.json gastown] [hq-] <nil>"},
		{"route failure still deletes entry", "", routeErr, nil, "[remove /town gt- delete /town/mayor/rigs.json gastown] [hq-] remove route: route refused"},
		{"entry failure wraps it", "", nil, entryErr, "[remove /town gt- delete /town/mayor/rigs.json gastown] [hq-] delete rig entry: registry refused"},
		{"both failures joined", "", routeErr, entryErr, "[remove /town gt- delete /town/mayor/rigs.json gastown] [hq-] remove route: route refused\ndelete rig entry: registry refused"},
		{"nil removeRoute refused", "remove", nil, nil, "[] [gt- hq-] rig add undo: removeRoute is nil"},
		{"nil deleteEntry refused", "delete", nil, nil, "[] [gt- hq-] rig add undo: deleteEntry is nil"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls, routes := []string{}, []string{"gt-", "hq-"}
			seam := func(step string, err error) func(string, string) error {
				if step == tt.nilSeam {
					return nil
				}
				return func(a, b string) error {
					calls = append(calls, step+" "+a+" "+b)
					routes = slices.DeleteFunc(routes, func(p string) bool { return step == "remove" && p == b })
					return err
				}
			}
			u := rigAddUndo{removeRoute: seam("remove", tt.rErr), deleteEntry: seam("delete", tt.eErr)}
			if err := u.run("/town", "gastown", "gt"); fmt.Sprint(calls, routes, err) != tt.want || (tt.rErr != nil && !errors.Is(err, tt.rErr)) || (tt.eErr != nil && !errors.Is(err, tt.eErr)) {
				t.Errorf("run() = %q, want %q; error = %v, want wrap of %v and %v", fmt.Sprint(calls, routes, err), tt.want, err, tt.rErr, tt.eErr)
			}
		})
	}
}

func TestRigAddAfterWorkspace(t *testing.T) {
	t.Parallel()
	gatewayErr, identityErr, undoErr := errors.New("gateway refused"), errors.New("identity refused"), errors.New("route refused")
	const dir = "/town/rigs/gastown"
	for _, tt := range []struct {
		name                            string
		gatewayErr, identityErr, remErr error
		wantNil                         bool
		wantErr, wantJoined, wantNot    error
	}{
		{"gateway step fails", gatewayErr, nil, nil, false, gatewayErr, nil, nil},
		{"identity bead fails", nil, identityErr, nil, false, identityErr, nil, nil},
		{"step and undo both fail", gatewayErr, nil, undoErr, false, gatewayErr, undoErr, nil},
		{"both errors set wraps gateway first", gatewayErr, identityErr, nil, false, gatewayErr, nil, identityErr},
		{"both nil does nothing", nil, nil, nil, true, nil, nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls, routes := []string{}, []string{"gt-", "hq-"}
			u := rigAddUndo{
				removeRoute: func(townRoot, prefix string) error {
					calls = append(calls, "remove "+townRoot+" "+prefix)
					routes = slices.DeleteFunc(routes, func(p string) bool { return p == prefix })
					return tt.remErr
				},
				deleteEntry: func(path, name string) error {
					calls = append(calls, "delete "+path+" "+name)
					return nil
				},
			}
			err := rigAddAfterWorkspace(u, "/town", "gastown", "gt", dir, tt.gatewayErr, tt.identityErr)
			if tt.wantNil {
				if err != nil || len(calls) != 0 || len(routes) != 2 {
					t.Fatalf("rigAddAfterWorkspace() = %v, calls = %v, routes = %v, want nil and no undo", err, calls, routes)
				}
				return
			}
			if !slices.Equal(routes, []string{"hq-"}) || !slices.Contains(calls, "delete /town/mayor/rigs.json gastown") {
				t.Errorf("undo left routes %v, calls %v; want route removed and registry entry deleted", routes, calls)
			}
			if !errors.Is(err, tt.wantErr) || (tt.wantJoined != nil && !errors.Is(err, tt.wantJoined)) || (tt.wantNot != nil && errors.Is(err, tt.wantNot)) || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "left in place") {
				t.Errorf("error = %v, want wrap of %v and %v, not %v, naming kept directory %s left in place", err, tt.wantErr, tt.wantJoined, tt.wantNot, dir)
			}
		})
	}
}

func TestRigAddContinue(t *testing.T) {
	t.Parallel()
	gatewayErr, identityErr := errors.New("gateway refused"), errors.New("identity refused")
	routeErr, tailErr := errors.New("route refused"), errors.New("theme refused")
	for _, tt := range []struct {
		name                    string
		gatewayErr, identityErr error
		remErr                  error
		wantErr, wantJoined     error
		wantTail                bool
	}{
		{"gateway failure undoes and skips the tail", gatewayErr, nil, nil, gatewayErr, nil, false},
		{"identity failure undoes and skips the tail", nil, identityErr, nil, identityErr, nil, false},
		{"failing undo is joined and skips the tail", gatewayErr, nil, routeErr, gatewayErr, routeErr, false},
		{"both nil runs the tail once and returns its error", nil, nil, nil, tailErr, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls, routes := []string{}, []string{"gt-", "hq-"}
			u := rigAddUndo{
				removeRoute: func(townRoot, prefix string) error {
					calls = append(calls, "remove "+townRoot+" "+prefix)
					routes = slices.DeleteFunc(routes, func(p string) bool { return p == prefix })
					return tt.remErr
				},
				deleteEntry: func(path, name string) error {
					calls = append(calls, "delete "+path+" "+name)
					return nil
				},
			}
			tails := 0
			err := rigAddContinue(u, "/town", "gastown", "gt", "/town/rigs/gastown", tt.gatewayErr, tt.identityErr, func() error {
				tails++
				return tailErr
			})
			if tt.wantTail {
				if !errors.Is(err, tailErr) || tails != 1 || len(calls) != 0 || len(routes) != 2 {
					t.Errorf("rigAddContinue() = %v, tail calls = %d, undo calls = %v, routes = %v; want the tail's error, one tail call, and no undo", err, tails, calls, routes)
				}
				return
			}
			if tails != 0 || !slices.Equal(routes, []string{"hq-"}) || !slices.Contains(calls, "delete /town/mayor/rigs.json gastown") {
				t.Errorf("tail calls = %d, undo left routes %v, calls %v; want no tail, route removed, and registry entry deleted", tails, routes, calls)
			}
			if !errors.Is(err, tt.wantErr) || (tt.wantJoined != nil && !errors.Is(err, tt.wantJoined)) {
				t.Errorf("rigAddContinue() = %v, want wrap of %v and %v", err, tt.wantErr, tt.wantJoined)
			}
		})
	}
}

func TestRigAdoptAfterIdentity(t *testing.T) {
	t.Parallel()
	pushErr, tailErr := errors.New("gateway answered 503"), errors.New("theme refused")
	for _, tt := range []struct {
		name, prefix string
		pushErr      error
		wantPushes   int
		wantTails    int
		wantUndo     bool
		wantErr      error
	}{
		{"failing push undoes and skips the tail", "gt", pushErr, 1, 0, true, pushErr},
		{"passing push runs the tail and keeps the registration", "gt", nil, 1, 1, false, tailErr},
		{"empty prefix pushes nothing and runs the tail", "", nil, 0, 1, false, tailErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w, events, _ := fakeRigAddWorkspace(t, "http://gateway.test:7440")
			if tt.pushErr != nil {
				w.push = failingRigAddPush(events, tt.pushErr)
			}
			calls, routes := []string{}, []string{"gt-", "hq-"}
			u := rigAddUndo{
				removeRoute: func(townRoot, prefix string) error {
					calls = append(calls, "remove "+townRoot+" "+prefix)
					routes = slices.DeleteFunc(routes, func(p string) bool { return p == prefix })
					return nil
				},
				deleteEntry: func(path, name string) error {
					calls = append(calls, "delete "+path+" "+name)
					return nil
				},
			}
			tails := 0
			err := rigAdoptAfterIdentity(t.Context(), w, u, "/town", "gastown", tt.prefix, "/town/gastown", nil, func() error {
				tails++
				return tailErr
			})
			if pushes := len(*events); pushes != tt.wantPushes || tails != tt.wantTails || (len(calls) > 0) != tt.wantUndo || !errors.Is(err, tt.wantErr) {
				t.Errorf("rigAdoptAfterIdentity() = %v with %d pushes, %d tail calls, undo calls %v; want %d pushes, %d tail calls, undo %t, error wrapping %v", err, pushes, tails, calls, tt.wantPushes, tt.wantTails, tt.wantUndo, tt.wantErr)
			}
			if tt.wantUndo && (!slices.Equal(routes, []string{"hq-"}) || !slices.Contains(calls, "delete /town/mayor/rigs.json gastown")) {
				t.Errorf("undo left routes %v, calls %v; want route removed and registry entry deleted", routes, calls)
			}
		})
	}
}
