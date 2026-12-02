package testutil

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestGoneContainerOOM(t *testing.T) {
	t.Parallel()
	finished := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	detail := goneContainerDetail(context.Background(), func(context.Context) (string, int, bool, time.Time, error) {
		return "exited", 137, true, finished, nil
	})
	for _, want := range []string{", OOM-killed,", "exit code 137", finished.Format(time.RFC3339)} {
		if !strings.Contains(detail, want) {
			t.Errorf("goneContainerDetail() = %q, want it to name %q", detail, want)
		}
	}
}

func TestGoneContainerExited(t *testing.T) {
	t.Parallel()
	detail := goneContainerDetail(context.Background(), func(context.Context) (string, int, bool, time.Time, error) {
		return "exited", 0, false, time.Time{}, nil
	})
	if !strings.Contains(detail, "status exited") || !strings.Contains(detail, "exit code 0") || !strings.Contains(detail, "finish time not reported") {
		t.Errorf("goneContainerDetail() = %q, want status exited, exit code 0 and the unset finish time named", detail)
	}
}

func TestGoneContainerStateUnavailable(t *testing.T) {
	t.Parallel()
	detail := goneContainerDetail(context.Background(), func(context.Context) (string, int, bool, time.Time, error) {
		return "", 0, false, time.Time{}, errors.New("docker daemon refused")
	})
	if want := "container state unavailable: docker daemon refused"; detail != want {
		t.Errorf("goneContainerDetail() = %q, want %q", detail, want)
	}
}

func TestGoneContainerNone(t *testing.T) {
	t.Parallel()
	detail := goneContainerDetail(context.Background(), nil)
	if want := "no shared Dolt container was started"; detail != want {
		t.Errorf("goneContainerDetail(nil) = %q, want %q", detail, want)
	}
}
