package land

import (
	"reflect"
	"testing"
)

// TestLanderHasNoGateAhead pins that Lander carries no gate-ahead fields
// (gt-esii9s): no Ahead2 slot and no CandidateBuilt hook. Either field coming
// back fails here, not in a landing that silently ignores it.
func TestLanderHasNoGateAhead(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(Lander{})
	for _, field := range []string{"Ahead2", "CandidateBuilt"} {
		if _, ok := typ.FieldByName(field); ok {
			t.Errorf("Lander has field %s; want none, gate ahead is deleted", field)
		}
	}
}
