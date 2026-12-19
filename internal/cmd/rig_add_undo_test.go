package cmd

import (
	"errors"
	"fmt"
	"slices"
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
