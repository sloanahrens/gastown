package testutil

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDoltServerVerdictWords(t *testing.T) {
	t.Parallel()
	st := func(status string, exit int, err error) containerState {
		return func(context.Context) (string, int, bool, time.Time, error) {
			return status, exit, false, time.Time{}, err
		}
	}
	cases := []struct {
		name  string
		state containerState
		want  string
	}{
		{"running", st("running", 0, nil), "server stalled: container running"},
		{"exited", st("exited", 137, nil), "server gone: container exited 137"},
		{"unreadable", st("", 0, errors.New("docker daemon refused")), "server silent: container state unreadable"},
		{"nil state", nil, "server silent: container state unreadable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := doltServerVerdictWords(context.Background(), tc.state); got != tc.want {
				t.Errorf("doltServerVerdictWords(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}
