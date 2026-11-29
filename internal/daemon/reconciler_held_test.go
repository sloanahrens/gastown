package daemon

import (
	"slices"
	"testing"
)

// TestReconcilerHeldTakenOnce: a held list is answered once, and the second
// take is empty (gt-lbpqtj).
func TestReconcilerHeldTakenOnce(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	d.holdDuties([]string{"backup", "gc:gt"})
	if got, want := d.takeHeldDuties(), []string{"backup", "gc:gt"}; !slices.Equal(got, want) {
		t.Fatalf("takeHeldDuties = %v, want %v", got, want)
	}
	if got := d.takeHeldDuties(); len(got) != 0 {
		t.Errorf("second takeHeldDuties = %v, want empty", got)
	}
}

// TestReconcilerHeldCopies: changing the caller's slice after holding does not
// change the answer (gt-lbpqtj).
func TestReconcilerHeldCopies(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	duties := []string{"backup", "gc:gt"}
	d.holdDuties(duties)
	duties[0] = "changed"
	duties = append(duties, "dq:gt")
	if got, want := d.takeHeldDuties(), []string{"backup", "gc:gt"}; !slices.Equal(got, want) {
		t.Errorf("takeHeldDuties = %v, want the held copy %v", got, want)
	}
}
