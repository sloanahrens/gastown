package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
)

func TestWaitForTracker(t *testing.T) {
	t.Parallel()
	errRefused := errors.New("connect: connection refused")
	const bound, interval = 10 * time.Second, time.Second
	tests := []struct {
		name       string
		failures   int  // failed probes before the first nil; negative never answers
		pauseStops bool // the first pause returns false
		probes     int
		pauses     int
		wantErr    error // nil: the call must return nil
	}{
		{name: "ready at once", probes: 1},
		{name: "ready late", failures: 2, probes: 3, pauses: 2},
		{name: "never ready", failures: -1, probes: 11, pauses: 10, wantErr: errRefused},
		{name: "stopped", failures: 1, pauseStops: true, probes: 1, pauses: 1, wantErr: errTrackerWaitStopped},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := newFixedClock()
			probes, pauses := 0, 0
			ready := func(context.Context) error {
				probes++
				if tc.failures < 0 || probes <= tc.failures {
					return errRefused
				}
				return nil
			}
			pause := func(_ context.Context, d time.Duration) bool {
				pauses++
				if d != interval {
					t.Errorf("pause got %s, want %s", d, interval)
				}
				// The cap ends a loop that ignores bound, so a regression fails instead of hanging.
				if tc.pauseStops || pauses > 100 {
					return false
				}
				clk.Advance(d)
				return true
			}
			err := waitForTracker(context.Background(), clk, ready, pause, bound, interval)
			if probes != tc.probes || pauses != tc.pauses {
				t.Fatalf("probes = %d, pauses = %d; want %d, %d", probes, pauses, tc.probes, tc.pauses)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("waitForTracker() = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == errRefused && !strings.Contains(err.Error(), bound.String()) {
				t.Errorf("error %q does not name the bound %s", err, bound)
			}
		})
	}
}

// TestTrackerReadyFromEnv drives the production readiness probe through its
// injected transport, in process: no row opens a socket.
func TestTrackerReadyFromEnv(t *testing.T) {
	t.Parallel()
	const token = "trk_secret-token"
	readyEnv := map[string]string{"TRACKER_URL": "http://127.0.0.1:7433", "TRACKER_TOKEN": token}
	tests := []struct {
		name     string
		env      map[string]string
		status   int
		body     string
		wantErr  bool
		wantReqs int
	}{
		{name: "ready", env: readyEnv, status: http.StatusOK, body: `{"status":"ready"}`, wantReqs: 1},
		{name: "not ready status", env: readyEnv, status: http.StatusOK, body: `{"status":"starting"}`, wantErr: true, wantReqs: 1},
		{name: "503", env: readyEnv, status: http.StatusServiceUnavailable, body: `{"kind":"unavailable","message":"database does not accept writes for ` + token + `"}`, wantErr: true, wantReqs: 1},
		{name: "no token", env: map[string]string{"TRACKER_URL": "http://127.0.0.1:7433"}, wantErr: true, wantReqs: 0},
		{name: "userinfo", env: map[string]string{"TRACKER_URL": "https://alice:hunter2@tracker.example", "TRACKER_TOKEN": token}, wantErr: true, wantReqs: 0},
		{name: "malformed URL", env: map[string]string{"TRACKER_URL": "https://alice:hunter2%zz@tracker.example", "TRACKER_TOKEN": token}, wantErr: true, wantReqs: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reqs atomic.Int32
			hc := &http.Client{Transport: handlerTransport{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				if r.URL.Path != "/readyz" {
					t.Errorf("path = %q, want /readyz", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})}}
			err := trackerReadyFromEnv(func(k string) string { return tc.env[k] }, hc)(t.Context())
			if tc.wantErr != (err != nil) {
				t.Fatalf("probe error = %v, want error=%v", err, tc.wantErr)
			}
			if got := reqs.Load(); got != int32(tc.wantReqs) {
				t.Errorf("requests = %d, want %d", got, tc.wantReqs)
			}
			if err != nil {
				for _, secret := range []string{token, "alice", "hunter2"} {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("probe error carries %q", secret)
					}
				}
			}
		})
	}
}

func TestPauseOnClock(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	t.Run("canceled context", func(t *testing.T) {
		t.Parallel()
		if pauseOnClock(newFixedClock())(canceled, time.Minute) {
			t.Error("pause returned true for a canceled context on an unadvanced fake clock, want false")
		}
	})
	t.Run("zero wait", func(t *testing.T) {
		t.Parallel()
		// A fake clock fires a timer only on Advance, so this row uses the real clock.
		if !pauseOnClock(clockwork.NewRealClock())(context.Background(), 0) {
			t.Error("pause returned false for a zero wait with a live context, want true")
		}
	})
}
