package landworker

import (
	"reflect"
	"testing"
)

// TestWorkerHasNoGateAhead pins that the landing worker carries no gate-ahead
// hooks: no GateAhead, GateAheadMin or MainRed field and no OnCandidateBuilt
// method (gt-w09xta). A field or method coming back fails here, not in a
// daemon that never sets it.
func TestWorkerHasNoGateAhead(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(Worker{})
	for _, field := range []string{"GateAhead", "GateAheadMin", "MainRed"} {
		if _, ok := typ.FieldByName(field); ok {
			t.Errorf("Worker has field %s; want none, gate ahead is deleted", field)
		}
	}
	if _, ok := reflect.TypeOf(&Worker{}).MethodByName("OnCandidateBuilt"); ok {
		t.Error("*Worker has method OnCandidateBuilt; want none, gate ahead is deleted")
	}
}
