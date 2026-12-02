package testutil

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestGoneContainerOOM(t *testing.T) {
	t.Parallel()
	finished := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	detail := goneContainerDetail(context.Background(), func(context.Context) (string, int, bool, time.Time, error) {
		return "exited", 137, true, finished, nil
	}, nil)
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
	}, nil)
	if !strings.Contains(detail, "status exited") || !strings.Contains(detail, "exit code 0") || !strings.Contains(detail, "finish time not reported") {
		t.Errorf("goneContainerDetail() = %q, want status exited, exit code 0 and the unset finish time named", detail)
	}
}

func TestGoneContainerStateUnavailable(t *testing.T) {
	t.Parallel()
	detail := goneContainerDetail(context.Background(), func(context.Context) (string, int, bool, time.Time, error) {
		return "", 0, false, time.Time{}, errors.New("docker daemon refused")
	}, nil)
	if want := "container state unavailable: docker daemon refused"; detail != want {
		t.Errorf("goneContainerDetail() = %q, want %q", detail, want)
	}
}

func TestGoneContainerNone(t *testing.T) {
	t.Parallel()
	detail := goneContainerDetail(context.Background(), nil, func(context.Context) (string, error) { return "read", nil })
	if want := "no shared Dolt container was started"; detail != want {
		t.Errorf("goneContainerDetail(nil) = %q, want %q", detail, want)
	}
}

func TestGoneContainerLogTail(t *testing.T) {
	t.Parallel()
	state := func(context.Context) (string, int, bool, time.Time, error) {
		return "exited", 137, false, time.Time{}, nil
	}
	const tail = "Server ready. Accepting connections."
	detail := goneContainerDetail(context.Background(), state, func(context.Context) (string, error) { return tail, nil })
	want := goneContainerState(context.Background(), state) + "\n" +
		fmt.Sprintf("--- container logs (last %d lines) ---", startupLogTailLines) + "\n" + tail
	if detail != want {
		t.Errorf("goneContainerDetail() = %q, want the state followed by the log tail %q", detail, want)
	}
}

func TestGoneContainerReadFails(t *testing.T) {
	t.Parallel()
	t.Run("log read", func(t *testing.T) {
		t.Parallel()
		detail := goneContainerDetail(context.Background(),
			func(context.Context) (string, int, bool, time.Time, error) {
				return "exited", 137, false, time.Time{}, nil
			},
			func(context.Context) (string, error) {
				return "", errors.New("docker logs refused")
			})
		for _, want := range []string{"status exited, exit code 137", "container logs unavailable: docker logs refused"} {
			if !strings.Contains(detail, want) {
				t.Errorf("goneContainerDetail() = %q, want it to name %q", detail, want)
			}
		}
	})
	t.Run("state read", func(t *testing.T) {
		t.Parallel()
		detail := goneContainerDetail(context.Background(),
			func(context.Context) (string, int, bool, time.Time, error) {
				return "", 0, false, time.Time{}, errors.New("no such container")
			},
			func(context.Context) (string, error) {
				return "the container died before it was ready", nil
			})
		for _, want := range []string{"container state unavailable: no such container", "the container died before it was ready"} {
			if !strings.Contains(detail, want) {
				t.Errorf("goneContainerDetail() = %q, want it to name %q", detail, want)
			}
		}
	})
}
