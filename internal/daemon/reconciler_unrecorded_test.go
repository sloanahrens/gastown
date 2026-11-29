package daemon

import "testing"

// TestReconcilerUnrecordedRemembers: a remembered duty answers true, another
// answers false, and a second call keeps the first duties (gt-h480gt).
func TestReconcilerUnrecordedRemembers(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	d.rememberUnrecorded([]string{"backup", "gc:gt"})
	backup, gc := d.unrecordedDuty("backup"), d.unrecordedDuty("gc:gt")
	if !backup || !gc {
		t.Fatalf("after the first call backup=%v gc:gt=%v, want both true", backup, gc)
	}

	d.rememberUnrecorded([]string{"dq:gt"})
	for _, duty := range []string{"backup", "gc:gt", "dq:gt"} {
		if !d.unrecordedDuty(duty) {
			t.Errorf("unrecordedDuty(%q) = false, want true", duty)
		}
	}
	if d.unrecordedDuty("doctor") {
		t.Errorf("unrecordedDuty(doctor) = true, want false for a duty never remembered")
	}
}
