package bdshim

import (
	"bytes"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads/backend"
)

type closeActorStore struct {
	backend.Store
	actor  string
	closed int
}

func (s *closeActorStore) CloseWithReason(string, ...string) error { s.closed++; return nil }

func (s *closeActorStore) CloseAs(actor, _ string, _ ...string) error {
	s.actor, s.closed = actor, s.closed+1
	return nil
}

// TestCloseActsAsCaller: close names BD_ACTOR, else BEADS_ACTOR, or none, and refuses a store that cannot name one.
func TestCloseActsAsCaller(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, bd, beads, want string
		view, refuse          bool
		code                  int
	}{
		{name: "BEADS_ACTOR names the actor", beads: "town/crew/overseer", want: "town/crew/overseer"},
		{name: "BD_ACTOR wins over BEADS_ACTOR", bd: "town/crew/dipper", beads: "town/crew/overseer", want: "town/crew/dipper"},
		{name: "neither set names no actor"},
		{name: "a view forwards the actor", beads: "town/crew/overseer", want: "town/crew/overseer", view: true},
		{name: "a store that cannot name an actor is refused", beads: "town/crew/overseer", refuse: true, code: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, closed := &closeActorStore{}, false
			var store writeStore = st
			if tc.view {
				store = bdView{st}
			} else if tc.refuse {
				store = stubWriteStore{close: func(string, ...string) error { closed = true; return nil }}
			}
			env, stderr := writeEnv(&bytes.Buffer{})
			env = withActors(env, map[string]string{"BD_ACTOR": tc.bd, "BEADS_ACTOR": tc.beads})
			if code := closeIssues(env, store, []string{"fx-1"}, "done"); code != tc.code {
				t.Fatalf("exit code is %d, want %d; stderr = %q", code, tc.code, stderr.String())
			}
			if tc.refuse && (st.closed != 0 || closed || !strings.Contains(stderr.String(), tc.beads)) {
				t.Fatalf("store closed %d, closed=%v, stderr = %q; want nothing closed and %q refused", st.closed, closed, stderr.String(), tc.beads)
			}
			if !tc.refuse && (st.closed != 1 || st.actor != tc.want) {
				t.Errorf("closed %d time(s) as %q, want 1 as %q", st.closed, st.actor, tc.want)
			}
		})
	}
}
