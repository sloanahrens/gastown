package testutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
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
		failContainerInit(fatal, &doltVerdict{}, b, gone, state, logTail)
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
	failContainerInit(fatal, &doltVerdict{}, b, gone, state, logTail)

	want := "bd init failed: the test Dolt container is gone: " + gone.Error() + ": no shared Dolt container was started"
	if fatal.msg != want {
		t.Fatalf("failure = %q, want %q", fatal.msg, want)
	}
}

// TestContainerInitVerdict: a gone-container init records the failure its
// message names, so a later init fails at once with that cause and reads
// nothing; a bd answer fails alone and records nothing (gt-knhj2h).
func TestContainerInitVerdict(t *testing.T) {
	t.Parallel()
	b := beads.NewIsolatedWithPort(t.TempDir(), 55107)
	gone := fmt.Errorf("bd init: read tcp 127.0.0.1:65473->127.0.0.1:55107: i/o timeout")
	answered := fmt.Errorf("bd init --prefix toolongprefix: Error: prefix must be 2-8 characters")
	earlier := errors.New("the shared Dolt container exited 137")
	const tail = "Server ready. Accepting connections."
	detail := "status exited, exit code 137, not OOM-killed, finish time not reported\n" + fmt.Sprintf("--- container logs (last %d lines) ---", startupLogTailLines) + "\n" + tail
	goneMsg := "bd init failed: the test Dolt container is gone: " + gone.Error() + ": " + detail
	tests := []struct {
		name        string
		recorded    error
		err         error
		want        string
		wantRead    bool
		wantVerdict string // the verdict text after the call; "" means none
	}{
		{"gone container records and names its detail", nil, gone, goneMsg, true, goneMsg},
		{"a recorded verdict fails at once", earlier, gone, "shared test Dolt server failed earlier: " + earlier.Error(), false, earlier.Error()},
		{"a bd answer records nothing", nil, answered, "bd init failed: " + answered.Error(), false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var v doltVerdict
			v.record(tt.recorded)
			read := false
			state := func(context.Context) (string, int, bool, time.Time, error) {
				read = true
				return "exited", 137, false, time.Time{}, nil
			}
			logTail := func(context.Context) (string, error) { read = true; return tail, nil }
			rec := &recordingFatal{TB: t}
			failContainerInit(rec, &v, b, tt.err, state, logTail)
			if rec.msg != tt.want {
				t.Errorf("failure = %q, want %q", rec.msg, tt.want)
			}
			if read != tt.wantRead {
				t.Errorf("read the container = %v, want %v", read, tt.wantRead)
			}
			got := v.current()
			if tt.wantVerdict == "" {
				if got != nil {
					t.Errorf("verdict = %v, want none", got)
				}
			} else if got == nil || got.Error() != tt.wantVerdict {
				t.Errorf("verdict = %v, want %q", got, tt.wantVerdict)
			}
		})
	}
}

// TestContainerInitVerdictConcurrent: init failures that reach the
// gone-container path together keep exactly one cause, and every caller fails
// with the cause kept rather than its own (gt-knhj2h).
func TestContainerInitVerdictConcurrent(t *testing.T) {
	t.Parallel()
	b := beads.NewIsolatedWithPort(t.TempDir(), 55107)
	const callers = 8
	gones := make([]error, callers)
	for i := range gones {
		gones[i] = fmt.Errorf("bd init: caller %d: read tcp 127.0.0.1:65473->127.0.0.1:55107: i/o timeout", i)
	}
	synctest.Test(t, func(t *testing.T) {
		var v doltVerdict
		release := make(chan struct{})
		state := func(context.Context) (string, int, bool, time.Time, error) {
			select {
			case <-release:
			case <-t.Context().Done():
				return "", 0, false, time.Time{}, t.Context().Err()
			}
			return "exited", 137, false, time.Time{}, nil
		}
		logTail := func(context.Context) (string, error) { return "Server ready.", nil }
		type callerFatal struct {
			index int
			msg   string
		}
		finished := make(chan callerFatal, callers)
		for i := 0; i < callers; i++ {
			go func() {
				rec := &recordingFatal{TB: t}
				failContainerInit(rec, &v, b, gones[i], state, logTail)
				finished <- callerFatal{i, rec.msg}
			}()
		}
		// The state read holds every caller before any can record, so all pass
		// the verdict check with none recorded; closing release races the records.
		synctest.Wait()
		close(release)
		msgs := make([]string, callers)
		for i := 0; i < callers; i++ {
			select {
			case f := <-finished:
				msgs[f.index] = f.msg
			case <-t.Context().Done():
				t.Fatalf("%d of %d callers finished", i, callers)
			}
		}
		kept := v.current()
		if kept == nil {
			t.Fatal("no verdict recorded")
		}
		named := 0
		for _, gone := range gones {
			if strings.Contains(kept.Error(), gone.Error()) {
				named++
			}
		}
		if named != 1 {
			t.Fatalf("verdict %q names %d callers' init errors, want exactly 1", kept, named)
		}
		for i, msg := range msgs {
			if !strings.Contains(msg, kept.Error()) {
				t.Errorf("caller %d failed with %q, want the kept cause %q", i, msg, kept)
			}
		}
	})
}
