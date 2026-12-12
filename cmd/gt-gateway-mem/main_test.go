package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/resourcesampler"
	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) { os.Exit(unittier.Main(m)) }

// at is the fixed reading time: 22:24 local on the 26th, 06:24 UTC on the 27th,
// so a run that names the day file in local time writes the wrong day's file.
var at = time.Date(2026, 11, 26, 22, 24, 0, 0, time.FixedZone("behind UTC", -8*60*60))

// cgroupText is one read ParseGatewayCgroup accepts: 512 MiB current, 2 GiB peak, a 1 GiB limit.
const cgroupText = "@@ memory.current @@\n536870912\n@@ memory.peak @@\n2147483648\n@@ memory.max @@\n1073741824\n@@ end @@\n"

func readOK(context.Context) (string, error) { return cgroupText, nil }

// TestRunAppendsTheGatewayRows: a good read appends the gateway row then the
// gateway-peak row to the day file under dir; a failing read, a text the parser
// refuses and a dir that cannot hold the rows directory each return an error
// naming the step, and the first two append nothing (gt-17eds5).
func TestRunAppendsTheGatewayRows(t *testing.T) {
	t.Parallel()
	readErr := errors.New("kubectl exec: exit status 1")
	tests := []struct {
		name, step string
		read       func(context.Context) (string, error)
		dirIsFile  bool
		cause      error
	}{
		{"good read", "", readOK, false, nil},
		{"read fails", "read", func(context.Context) (string, error) { return "", readErr }, false, readErr},
		{"parse fails", "parse", func(context.Context) (string, error) { return "memory.current=536870912", nil }, false, nil},
		{"append fails", "append", readOK, true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tt.dirIsFile {
				dir = filepath.Join(dir, "metrics")
				if err := os.WriteFile(dir, nil, 0o644); err != nil {
					t.Fatalf("make dir a file: %v", err)
				}
			}
			err := run(dir, func() time.Time { return at }, tt.read)
			if tt.step == "" {
				if err != nil {
					t.Fatalf("run = %v, want nil", err)
				}
				checkGatewayRows(t, dir)
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tt.step+": ") {
				t.Fatalf("run = %v, want an error starting %q", err, tt.step+": ")
			}
			if tt.cause != nil && !errors.Is(err, tt.cause) {
				t.Errorf("run = %v, want it wrapping %v", err, tt.cause)
			}
			if tt.dirIsFile {
				return
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Errorf("dir = %v, %v: want empty, so a failed %s appended nothing", entries, err, tt.step)
			}
		})
	}
}

// TestBoundedRead: a read inside the bound returns its text and error unchanged;
// one that outlasts the bound reports "timed out after" that bound and saw its
// context end; one that ignores its context still returns at the bound; a
// canceled parent reports the parent's error, not a timeout (gt-e36e5q).
// testWaitBound ends every wait in TestBoundedRead, so a regressed boundedRead
// fails the row instead of hanging until the go test timeout.
const testWaitBound = 5 * time.Second

func TestBoundedRead(t *testing.T) {
	t.Parallel()
	t.Run("answers in time", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("read: no gateway")
		got, err := boundedRead(time.Minute, func(context.Context) (string, error) { return cgroupText, wantErr })(t.Context())
		if got != cgroupText || !errors.Is(err, wantErr) {
			t.Fatalf("boundedRead(...)() = %q, %v; want %q, %v", got, err, cgroupText, wantErr)
		}
	})
	t.Run("outlasts the bound", func(t *testing.T) {
		t.Parallel()
		const timeout = 10 * time.Millisecond
		wait, cancelWait := context.WithTimeout(t.Context(), testWaitBound)
		defer cancelWait()
		seen := make(chan error, 1)
		got, err := boundedRead(timeout, func(ctx context.Context) (string, error) {
			select {
			case <-ctx.Done():
				seen <- ctx.Err()
			case <-wait.Done():
			}
			return "late", nil
		})(t.Context())
		if got != "" || err == nil || err.Error() != "timed out after "+timeout.String() {
			t.Fatalf("boundedRead(...)() = %q, %v; want empty text and timed out after %s", got, err, timeout)
		}
		select {
		case ctxErr := <-seen:
			if ctxErr != context.DeadlineExceeded {
				t.Fatalf("read's context err = %v, want context.DeadlineExceeded", ctxErr)
			}
		case <-wait.Done():
			t.Fatalf("the read did not see its context end within %s", testWaitBound)
		}
	})
	t.Run("ignores its context", func(t *testing.T) {
		t.Parallel()
		const timeout = 10 * time.Millisecond
		wait, cancelWait := context.WithTimeout(t.Context(), testWaitBound)
		defer cancelWait()
		release := make(chan struct{})
		defer close(release)
		// The read ignores its own context; it returns on release or, if
		// boundedRead waited for it, when the test's wait bound ends, so a
		// regression fails with a nil error instead of hanging.
		got, err := boundedRead(timeout, func(context.Context) (string, error) {
			select {
			case <-release:
				return "late", nil
			case <-wait.Done():
				return "", nil
			}
		})(t.Context())
		if wait.Err() != nil {
			t.Fatalf("boundedRead returned only after the %s wait bound, so it waited for a read that ignores its context", testWaitBound)
		}
		if got != "" || err == nil || err.Error() != "timed out after "+timeout.String() {
			t.Fatalf("boundedRead(...)() = %q, %v; want empty text and timed out after %s", got, err, timeout)
		}
	})
	t.Run("parent canceled", func(t *testing.T) {
		t.Parallel()
		parent, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := boundedRead(time.Minute, func(context.Context) (string, error) { return "late", nil })(parent)
		if got != "" || !errors.Is(err, context.Canceled) {
			t.Fatalf("boundedRead(...)() = %q, %v; want empty text and context.Canceled", got, err)
		}
	})
}

// TestExecRunRefusesEmptyArgv: execRun refuses an argv with no program instead
// of indexing past its end; it starts no process (gt-e36e5q).
func TestExecRunRefusesEmptyArgv(t *testing.T) {
	t.Parallel()
	if out, err := execRun(t.Context(), nil); err == nil {
		t.Fatalf("execRun(nil) = %q, nil; want a refusal error", out)
	}
}

// checkGatewayRows: the day file under dir holds exactly the gateway and
// gateway-peak rows of at's reading, in that order.
func checkGatewayRows(t *testing.T, dir string) {
	t.Helper()
	limit := int64(1073741824)
	reading := resourcesampler.GatewayReading{CurrentBytes: 536870912, PeakBytes: 2147483648, LimitBytes: &limit}
	var want []byte
	for _, row := range resourcesampler.GatewayRows(reading, at) {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("encode the wanted row: %v", err)
		}
		want = append(want, append(line, '\n')...)
	}
	data, err := os.ReadFile(filepath.Join(dir, "resources", "2026-11-27.jsonl"))
	if err != nil || !bytes.Equal(data, want) {
		t.Fatalf("day file = %q (%v), want the gateway and gateway-peak rows %q", data, err, want)
	}
}
