package update

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// stepSeams is a fixed MaintenanceSeams that records the calls the step made.
type stepSeams struct {
	live, due, running              bool
	dueErr, startErr                error
	dueCalls, startCalls, waitCalls int
}

func (s *stepSeams) Live() bool                        { return s.live }
func (s *stepSeams) Due(context.Context) (bool, error) { s.dueCalls++; return s.due, s.dueErr }
func (s *stepSeams) Start(context.Context) error       { s.startCalls++; return s.startErr }
func (s *stepSeams) Running() bool                     { return s.running }
func (s *stepSeams) Wait(context.Context)              { s.waitCalls++ }
func (s *stepSeams) Now() time.Time                    { return time.Time{} }

func TestMaintenanceStep(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                        string
		started, live, due, running bool
		canceled                    bool
		dueErr, startErr            error
		want, wantDetail            string
		wantWaiting                 bool
		wantDue, wantStart          int
	}{
		{name: "not live", due: true, want: MaintenanceDone, wantDetail: "maintenance is not live"},
		{name: "unreadable due", live: true, dueErr: errors.New("due read broke"), want: MaintenanceFailed, wantDetail: "read due maintenance: due read broke", wantDue: 1},
		{name: "nothing due", live: true, want: MaintenanceDone, wantDetail: "nothing due", wantDue: 1},
		{name: "start deferred", live: true, due: true, startErr: ErrMaintenanceDeferred, want: MaintenanceDeferred, wantDetail: "the daemon declined", wantDue: 1, wantStart: 1},
		{name: "start failed", live: true, due: true, startErr: errors.New("start broke"), want: MaintenanceFailed, wantDetail: "start maintenance: start broke", wantDue: 1, wantStart: 1},
		{name: "canceled context", started: true, live: true, due: true, running: true, canceled: true, want: MaintenanceFailed, wantDetail: "context canceled"},
		{name: "due cycle still running", live: true, due: true, running: true, wantWaiting: true, wantDue: 1, wantStart: 1},
		{name: "due cycle finished", live: true, due: true, want: MaintenanceDone, wantDetail: "maintenance finished", wantDue: 1, wantStart: 1},
		{name: "started cycle still running", started: true, live: true, due: true, running: true, wantWaiting: true},
		{name: "started cycle finished", started: true, live: true, due: true, want: MaintenanceDone, wantDetail: "maintenance finished"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			if tt.canceled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			f := &stepSeams{live: tt.live, due: tt.due, running: tt.running, dueErr: tt.dueErr, startErr: tt.startErr}
			got, waiting := MaintenanceStep(ctx, f, tt.started)
			if got.Outcome != tt.want || waiting != tt.wantWaiting {
				t.Errorf("Outcome, waiting = %q, %v, want %q, %v (detail %q)", got.Outcome, waiting, tt.want, tt.wantWaiting, got.Detail)
			}
			if tt.wantDetail != "" && !strings.Contains(got.Detail, tt.wantDetail) {
				t.Errorf("Detail = %q, want it to hold %q", got.Detail, tt.wantDetail)
			}
			if f.dueCalls != tt.wantDue || f.startCalls != tt.wantStart || f.waitCalls != 0 {
				t.Errorf("due, start, wait calls = %d, %d, %d, want %d, %d, 0", f.dueCalls, f.startCalls, f.waitCalls, tt.wantDue, tt.wantStart)
			}
		})
	}
}

func TestMaintenanceStepStartsOnce(t *testing.T) {
	t.Parallel()
	f := &stepSeams{live: true, due: true}
	MaintenanceStep(context.Background(), f, true)
	if f.dueCalls != 0 || f.startCalls != 0 || f.waitCalls != 0 {
		t.Errorf("due, start, wait calls = %d, %d, %d, want 0, 0, 0", f.dueCalls, f.startCalls, f.waitCalls)
	}
}
