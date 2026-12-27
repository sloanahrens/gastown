package daemon

import (
	"errors"
	"strings"
	"testing"
)

// TestSquashHoldsForAnUpdateJob: an update Job still active refuses a squash run
// and its retention before either guard is taken. holdSquashGuards returns
// errSquashGCRunning with the Job named, calls no fn and leaves the maintenance
// flag free. With no Job it runs fn and releases the flag.
func TestSquashHoldsForAnUpdateJob(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		job       *fakeUpdateJob
		wantErr   bool
		wantCalls int
	}{
		"an active Job refuses the run": {job: &fakeUpdateJob{active: []string{"gt-update-abc"}}, wantErr: true},
		"no Job runs fn":                {job: &fakeUpdateJob{}, wantCalls: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _ := gcTestDaemon(t)
			d.updateJob = tc.job
			var calls int
			err := d.holdSquashGuards("squash run of gt", func() error {
				calls++
				return nil
			})
			if tc.wantErr {
				if !errors.Is(err, errSquashGCRunning) {
					t.Fatalf("holdSquashGuards() = %v, want errSquashGCRunning", err)
				}
				if !strings.Contains(err.Error(), "gt-update-abc") {
					t.Errorf("holdSquashGuards() = %v, want the held Job named", err)
				}
			} else if err != nil {
				t.Fatalf("holdSquashGuards() = %v, want nil", err)
			}
			if calls != tc.wantCalls {
				t.Errorf("fn ran %d time(s), want %d", calls, tc.wantCalls)
			}
			if d.maintenanceGCRunning.Load() {
				t.Error("the maintenance flag is held after holdSquashGuards returned; want it free")
			}
		})
	}
}
