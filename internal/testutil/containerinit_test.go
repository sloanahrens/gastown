package testutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/testcontainers/testcontainers-go"
)

// TestUnrelatedInitErrorFailsTheTest pins the classification FailContainerInit
// reports (gt-cbtl): only a lost connection to the test Dolt container reads as
// "container gone"; a genuine bd, Dolt or Beads.Init regression reads as bd's
// answer. Both fail the test.
func TestUnrelatedInitErrorFailsTheTest(t *testing.T) {
	t.Parallel()
	container := beads.NewIsolatedWithPort(t.TempDir(), 55107)
	production := beads.New(t.TempDir())

	// gt-6uhq's observed stderr against a stalled container: bd lost the
	// connection before the command ran.
	containerGone := fmt.Errorf("bd init --prefix pt1a2b --quiet --server-port 55107: %s\n%s",
		"[mysql] read tcp 127.0.0.1:65473->127.0.0.1:55107: i/o timeout",
		"Error: failed to open database: schema skew check: probing schema_migrations existence: invalid connection")

	tests := []struct {
		name string
		b    *beads.Beads
		err  error
		want containerInitOutcome
	}{
		{
			name: "container connection lost",
			b:    container, err: containerGone,
			want: containerInitGone,
		},
		{
			name: "container refusing connections",
			b:    container,
			err:  fmt.Errorf("bd init: failed to open database: dial tcp 127.0.0.1:55107: connect: connection refused"),
			want: containerInitGone,
		},
		{
			name: "bd refusal is not a lost connection",
			b:    container,
			err:  fmt.Errorf("bd init --prefix toolongprefix: Error: prefix must be 2-8 characters"),
			want: containerInitFailed,
		},
		{
			// A wedged init spent its whole five-minute budget; skipping it
			// would only postpone the same answer (gt-824d). The message
			// carries a connection marker alongside the deadline, so this
			// pins that the deadline is read before the marker is.
			name: "wedged init subprocess",
			b:    container,
			err:  fmt.Errorf("bd init --server-port 55107: %s: %w", "read tcp: i/o timeout", context.DeadlineExceeded),
			want: containerInitFailed,
		},
		{
			name: "bd not runnable",
			b:    container,
			err:  fmt.Errorf(`bd init: exec: "bd": executable file not found in $PATH`),
			want: containerInitFailed,
		},
		{
			// The skip is scoped to the test container, so no production
			// wrapper can turn a real failure into a skip.
			name: "connection text on a production wrapper",
			b:    production, err: containerGone,
			want: containerInitFailed,
		},
		{name: "no error", b: container, err: nil, want: containerInitFailed},
		{name: "no wrapper", b: nil, err: containerGone, want: containerInitFailed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyContainerInit(tt.b, tt.err); got != tt.want {
				t.Errorf("classifyContainerInit(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// fakeDoltContainer answers dockerContainerReads' two reads; any other read hits the nil embedded interface.
type fakeDoltContainer struct {
	testcontainers.Container
	state *container.State
	err   error
	tail  string
}

func (f fakeDoltContainer) State(context.Context) (*container.State, error) { return f.state, f.err }
func (f fakeDoltContainer) Logs(context.Context) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.tail)), nil
}

// recordingFatal records the message a failed test would carry, without failing this one.
type recordingFatal struct {
	testing.TB
	msg string
}

func (r *recordingFatal) Fatalf(format string, args ...any) { r.msg = fmt.Sprintf(format, args...) }

// TestGoneContainerFailureCarriesDetail: a gone container fails with the original message, then how it ended and its log tail (gt-z0l8xi).
func TestGoneContainerFailureCarriesDetail(t *testing.T) {
	t.Parallel()
	b := beads.NewIsolatedWithPort(t.TempDir(), 55107)
	gone := fmt.Errorf("bd init --prefix pt1a2b --quiet --server-port 55107: read tcp 127.0.0.1:65473->127.0.0.1:55107: i/o timeout")
	const tail = "Server ready. Accepting connections."
	finished := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		ctr  fakeDoltContainer
		want []string
	}{
		{
			name: "detail follows the original message",
			ctr:  fakeDoltContainer{state: &container.State{Status: "exited", ExitCode: 137, OOMKilled: true, FinishedAt: finished.Format(time.RFC3339Nano)}, tail: tail},
			want: []string{"status exited, exit code 137, OOM-killed, finished " + finished.Format(time.RFC3339), fmt.Sprintf("--- container logs (last %d lines) ---", startupLogTailLines), tail},
		},
		{
			name: "failed state read",
			ctr:  fakeDoltContainer{err: errors.New("docker daemon refused"), tail: tail},
			want: []string{"container state unavailable: docker daemon refused", tail},
		},
		{
			name: "nil state",
			ctr:  fakeDoltContainer{tail: tail},
			want: []string{"container state unavailable: no state", tail},
		},
		{
			name: "unreadable finish time",
			ctr:  fakeDoltContainer{state: &container.State{Status: "exited", FinishedAt: "yesterday"}, tail: tail},
			want: []string{`container state unavailable: finish time "yesterday" is not RFC 3339`},
		},
	}
	for _, tt := range tests {
		fatal := &recordingFatal{TB: t}
		state, logTail := dockerContainerReads(tt.ctr)
		failContainerInit(fatal, b, gone, state, logTail)
		if !strings.HasPrefix(fatal.msg, "bd init failed: the test Dolt container is gone: "+gone.Error()+": ") {
			t.Fatalf("%s: failure = %q, want the original gone message first", tt.name, fatal.msg)
		}
		for _, want := range tt.want {
			if !strings.Contains(fatal.msg, want) {
				t.Errorf("%s: failure = %q, want it to name %q", tt.name, fatal.msg, want)
			}
		}
	}
}

// TestGoneContainerNilContainer: with no container, the gone failure reads
// nothing and names that no container was started (gt-z0l8xi).
func TestGoneContainerNilContainer(t *testing.T) {
	t.Parallel()
	b := beads.NewIsolatedWithPort(t.TempDir(), 55107)
	gone := fmt.Errorf("bd init --prefix pt1a2b --quiet --server-port 55107: read tcp 127.0.0.1:65473->127.0.0.1:55107: i/o timeout")

	state, logTail := dockerContainerReads(nil)
	if state != nil || logTail != nil {
		t.Fatalf("dockerContainerReads(nil) reads = %v, %v, want both nil", state, logTail)
	}
	fatal := &recordingFatal{TB: t}
	failContainerInit(fatal, b, gone, state, logTail)

	want := "bd init failed: the test Dolt container is gone: " + gone.Error() + ": no shared Dolt container was started"
	if fatal.msg != want {
		t.Fatalf("failure = %q, want %q", fatal.msg, want)
	}
}
