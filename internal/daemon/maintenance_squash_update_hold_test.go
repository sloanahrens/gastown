package daemon

import (
	"errors"
	"fmt"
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

// TestSquashHoldsForAnUnreadableUpdateList: an unreadable update Job list holds a
// squash run and its retention before either guard. holdSquashGuards returns an
// error matching both sentinels, naming the read and not the gc flag, and calls no fn.
func TestSquashHoldsForAnUnreadableUpdateList(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	d.updateJob = &fakeUpdateJob{listErr: errors.New("kubectl get jobs exited 1")}
	var calls int
	err := d.holdSquashGuards("squash retention of gt", func() error {
		calls++
		return nil
	})
	msg := fmt.Sprint(err)
	if !errors.Is(err, errSquashGCRunning) || !errors.Is(err, errSquashUpdateJobsUnreadable) ||
		!strings.Contains(msg, "the update Jobs cannot be read") || strings.Contains(msg, errSquashGCRunning.Error()) {
		t.Fatalf("holdSquashGuards() = %v, want both sentinels and the Job read named, not the gc flag", err)
	}
	if calls != 0 {
		t.Errorf("fn ran %d time(s), want 0", calls)
	}
}
