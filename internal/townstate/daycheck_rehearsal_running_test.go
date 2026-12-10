package townstate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCheckDaemonRunning(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		answer   fakeAnswer
		result   string
		measured string
	}{
		{"running", fakeAnswer{took: 300 * time.Millisecond}, "pass", "exit 0 in 0.30s"},
		{"not running", fakeAnswer{exit: 3, took: 300 * time.Millisecond}, "fail: exit 3", "exit 3 in 0.30s"},
		{"timed out", fakeAnswer{took: 6 * time.Second}, "fail: no answer within 5s", "no answer"},
		{"cannot start", fakeAnswer{err: errors.New("gt: command not found")}, "not run: gt: command not found", "-"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var ran []string
			host := newFakeHost(func(_, name string, args []string) fakeAnswer {
				ran = append(ran, name+" "+strings.Join(args, " "))
				return tt.answer
			})
			r := CheckDaemonRunning(context.Background(), host.env(t.TempDir()))
			if r.Check != "daemon running (gt daemon status)" || r.Threshold != "exit 0 within 5s" || r.Result != tt.result || r.Measured != tt.measured {
				t.Errorf("row = %+v, want result %q and measured %q", r, tt.result, tt.measured)
			}
			if len(ran) != 1 || ran[0] != "gt daemon status" {
				t.Errorf("ran %v, want only gt daemon status", ran)
			}
		})
	}
}
