package update

import (
	"reflect"
	"testing"
)

// TestMaintenanceSeamsHaveNoWait: the pre-roll step only starts and reads the
// cycle, so MaintenanceSeams has no Wait for a caller to sleep the heartbeat with.
func TestMaintenanceSeamsHaveNoWait(t *testing.T) {
	t.Parallel()
	seams := reflect.TypeOf((*MaintenanceSeams)(nil)).Elem()
	if m, ok := seams.MethodByName("Wait"); ok {
		t.Errorf("MaintenanceSeams has method %s, want no Wait", m.Name)
	}
}
