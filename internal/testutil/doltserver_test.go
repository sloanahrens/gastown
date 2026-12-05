//go:build !windows

package testutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
)

// portNotMappedErr is the startup failure gt-jvve is about: the container is up
// and serving, but Docker's inspect of its published bindings has no port.
func portNotMappedErr() error {
	return fmt.Errorf("starting Dolt container: initialize: port %q not found", doltContainerPort)
}

// probeFailure is the startup failure gt-f6msc is about: the container logged
// "Server ready" and published its port, and the first read through that port
// timed out. The timeout is the driver's own read error, a *net.OpError, and it
// is wrapped by the same awaitDoltReady call runDoltContainer makes, so the
// error under test is the one production builds.
func probeFailure(t *testing.T) error {
	t.Helper()
	readTimeout := &net.OpError{
		Op:     "read",
		Net:    "tcp",
		Source: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 62289},
		Addr:   &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 55432},
		Err:    os.ErrDeadlineExceeded,
	}
	err := awaitDoltReady(context.Background(),
		func(context.Context, string) (string, error) { return "55432", nil },
		func(context.Context, string) error { return readTimeout },
	)
	if err == nil {
		t.Fatalf("awaitDoltReady returned no error for a probe that timed out")
	}
	return err
}

// unmappedPortDeadlineErr is the startup failure of a port lookup that ran out
// of its budget and still had Docker answering that the Dolt port was never
// published: a port-not-mapped failure that also wraps the deadline. It drives
// the wait through the injected sleep, so the retry tests that call it do not
// spend the poll budget in real time; the wait's own poll arithmetic is
// TestWaitForMappedPortGivesUpAtBudget's to pin (gt-d8h2i).
func unmappedPortDeadlineErr(t *testing.T) error {
	t.Helper()
	err := awaitDoltReadySleeping(context.Background(),
		func(_ context.Context, containerPort string) (string, error) {
			return "", fmt.Errorf("getting mapped port: port %q not found: %w", containerPort, context.DeadlineExceeded)
		},
		func(context.Context, string) error {
			t.Fatalf("probe ran for a container whose port was never published")
			return nil
		},
		func(time.Duration) {},
	)
	if err == nil {
		t.Fatalf("awaitDoltReady returned no error for an unpublished port")
	}
	return err
}

// A container that answers on the first lookup is not delayed at all.
func TestWaitForMappedPortImmediate(t *testing.T) {
	t.Parallel()
	sleeps := 0
	sleep := func(time.Duration) { sleeps++ }

	lookups := 0
	port, err := waitForMappedPortSleeping(context.Background(), func(context.Context, string) (string, error) {
		lookups++
		return "55015", nil
	}, sleep)
	if err != nil || port != "55015" {
		t.Fatalf("waitForMappedPort = (%q, %v), want (55015, nil)", port, err)
	}
	if lookups != 1 || sleeps != 0 {
		t.Fatalf("lookups = %d, sleeps = %d, want 1 lookup and no sleep", lookups, sleeps)
	}
}

// The lookup failing for a few polls and then answering is the race the wait
// exists for: the startup must ride it out.
func TestWaitForMappedPortWaitsOutTransientLookups(t *testing.T) {
	t.Parallel()
	sleeps := 0
	sleep := func(time.Duration) { sleeps++ }

	const transient = 3
	lookups := 0
	port, err := waitForMappedPortSleeping(context.Background(), func(_ context.Context, containerPort string) (string, error) {
		lookups++
		if lookups <= transient {
			return "", fmt.Errorf("initialize: port %q not found", containerPort)
		}
		return "55016", nil
	}, sleep)
	if err != nil || port != "55016" {
		t.Fatalf("waitForMappedPort = (%q, %v), want (55016, nil)", port, err)
	}
	if lookups != transient+1 || sleeps != transient {
		t.Fatalf("lookups = %d, sleeps = %d, want %d and %d", lookups, sleeps, transient+1, transient)
	}
}

// A port that never appears fails the wait at the budget, reporting the lookup
// error itself rather than "timed out".
func TestWaitForMappedPortGivesUpAtBudget(t *testing.T) {
	t.Parallel()
	sleeps := 0
	sleep := func(time.Duration) { sleeps++ }

	lookups := 0
	port, err := waitForMappedPortSleeping(context.Background(), func(_ context.Context, containerPort string) (string, error) {
		lookups++
		return "", fmt.Errorf("port %q not found", containerPort)
	}, sleep)
	if port != "" {
		t.Fatalf("port = %q, want empty", port)
	}
	if err == nil || !strings.Contains(err.Error(), `port "3306/tcp" not found`) {
		t.Fatalf("err = %v, want the last lookup error", err)
	}
	if lookups != mappedPortPolls || sleeps != mappedPortPolls-1 {
		t.Fatalf("lookups = %d, sleeps = %d, want %d and %d", lookups, sleeps, mappedPortPolls, mappedPortPolls-1)
	}
}

// A readiness step whose port never appears walks the whole poll budget through
// the injected sleep: one gap of the poll interval between each lookup and
// none after the last. The seam's record is the budget, so the test reads no
// clock and a wait that sleeps by itself or stops short fails it (gt-ivkc7h).
func TestAwaitDoltReadyDoesNotSpendThePollBudgetInRealTime(t *testing.T) {
	t.Parallel()
	var sleeps []time.Duration
	lookups := 0
	err := awaitDoltReadySleeping(context.Background(),
		func(_ context.Context, containerPort string) (string, error) {
			lookups++
			return "", fmt.Errorf("getting mapped port: port %q not found: %w", containerPort, context.DeadlineExceeded)
		},
		func(context.Context, string) error {
			t.Fatalf("probe ran for a container whose port was never published")
			return nil
		},
		func(d time.Duration) { sleeps = append(sleeps, d) },
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the lookup's deadline error", err)
	}
	if lookups != mappedPortPolls {
		t.Fatalf("looked up the port %d times, want %d", lookups, mappedPortPolls)
	}
	if len(sleeps) != mappedPortPolls-1 {
		t.Fatalf("slept %d times, want %d: one gap between each of the %d polls", len(sleeps), mappedPortPolls-1, mappedPortPolls)
	}
	for i, d := range sleeps {
		if d != mappedPortPollInterval {
			t.Fatalf("sleep %d = %s, want the poll interval %s", i, d, mappedPortPollInterval)
		}
	}
}

func TestTimedContainerStartWritesItsLine(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		took time.Duration
		ctr  testcontainers.Container
		err  error
		want string
	}{
		{"success says ready", 3234 * time.Millisecond, &testcontainers.DockerContainer{}, nil, "testutil: Dolt container ready in 3.23s\n"},
		{"failure says it failed", 1500 * time.Millisecond, &testcontainers.DockerContainer{}, errors.New("port not found"), "testutil: Dolt container start failed after 1.5s\n"},
		{"failure with a nil container still says one line", 1500 * time.Millisecond, nil, errors.New("port not found"), "testutil: Dolt container start failed after 1.5s\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := []time.Time{{}, time.Time{}.Add(tt.took)}
			now := func() time.Time {
				next := clock[0]
				clock = clock[1:]
				return next
			}
			var out bytes.Buffer
			ctr, err := timedContainerStart(&out, now, func(context.Context) (testcontainers.Container, error) { return tt.ctr, tt.err })(context.Background())
			if ctr != tt.ctr || err != tt.err || out.String() != tt.want {
				t.Fatalf("%s: start = (%v, %v), line %q; want (%v, %v), line %q", tt.name, ctr, err, out.String(), tt.ctr, tt.err, tt.want)
			}
		})
	}
}

// TestDoltContainerStartHooksTimeTheStart holds runDoltContainerWithRetry's
// hook set to the timer: retryContainerStart over doltContainerStartHooks
// writes the ready line for the start it runs. It fails if the production hooks
// stop wrapping the start in timedContainerStart.
func TestDoltContainerStartHooksTimeTheStart(t *testing.T) {
	t.Parallel()
	clock := []time.Time{{}, time.Time{}.Add(2 * time.Second)}
	now := func() time.Time {
		next := clock[0]
		clock = clock[1:]
		return next
	}
	want := &testcontainers.DockerContainer{}
	var out bytes.Buffer
	got, err := retryContainerStart(context.Background(), doltContainerStartHooks(&out, now,
		func(context.Context) (testcontainers.Container, error) { return want, nil }))
	if err != nil || got != want {
		t.Fatalf("start = (%v, %v), want (%v, nil)", got, err, want)
	}
	wantLine := "testutil: Dolt container ready in 2s\n"
	if out.String() != wantLine {
		t.Fatalf("line = %q, want %q: the production hooks do not time the start", out.String(), wantLine)
	}
}

// fakeContainerStart scripts container starts and records what the retry does
// with each failed one, so no Docker is involved.
type fakeContainerStart struct {
	t        *testing.T
	ctr      testcontainers.Container
	failures []error // one per start, in order; nil is a successful start
	logTail  string
	logErr   error

	attempts int
	settles  int
	reaps    int
	sleeps   []time.Duration
}

func (f *fakeContainerStart) hooks() containerStartHooks {
	return containerStartHooks{
		start: func(context.Context) (testcontainers.Container, error) {
			if f.attempts >= len(f.failures) {
				f.t.Fatalf("start called %d times, %d scripted", f.attempts+1, len(f.failures))
			}
			err := f.failures[f.attempts]
			f.attempts++
			return f.ctr, err
		},
		settle: func(context.Context, testcontainers.Container) { f.settles++ },
		reap:   func(testcontainers.Container) { f.reaps++ },
		logs:   func(context.Context, testcontainers.Container) (string, error) { return f.logTail, f.logErr },
		sleep:  func(d time.Duration) { f.sleeps = append(f.sleeps, d) },

		attemptTimeout: time.Minute,
	}
}

func TestRetryContainerStartSucceedsFirstAttempt(t *testing.T) {
	t.Parallel()
	f := &fakeContainerStart{t: t, ctr: &testcontainers.DockerContainer{}, failures: []error{nil}}

	ctr, err := retryContainerStart(context.Background(), f.hooks())
	if err != nil || ctr != f.ctr {
		t.Fatalf("retryContainerStart = (%v, %v), want the started container and no error", ctr, err)
	}
	if f.attempts != 1 || f.settles != 0 || f.reaps != 0 || len(f.sleeps) != 0 {
		t.Fatalf("attempts = %d, settles = %d, reaps = %d, sleeps = %v; want a single clean start",
			f.attempts, f.settles, f.reaps, f.sleeps)
	}
}

// A port that was not mapped yet is waited out and retried, and the container
// the failed attempt left behind is reaped rather than leaked.
func TestRetryContainerStartRetriesUnmappedPort(t *testing.T) {
	t.Parallel()
	f := &fakeContainerStart{t: t, ctr: &testcontainers.DockerContainer{}, failures: []error{portNotMappedErr(), nil}}

	ctr, err := retryContainerStart(context.Background(), f.hooks())
	if err != nil || ctr != f.ctr {
		t.Fatalf("retryContainerStart = (%v, %v), want the replacement container and no error", ctr, err)
	}
	if f.attempts != 2 || f.settles != 1 || f.reaps != 1 {
		t.Fatalf("attempts = %d, settles = %d, reaps = %d, want 2, 1, 1", f.attempts, f.settles, f.reaps)
	}
	if len(f.sleeps) != 1 || f.sleeps[0] != startupRetryDelay {
		t.Fatalf("sleeps = %v, want [%s]", f.sleeps, startupRetryDelay)
	}
}

// The reaper still removing the previous container is retried too, and needs no
// port wait: that failure says nothing about this container's bindings.
func TestRetryContainerStartRetriesReaperRemoving(t *testing.T) {
	t.Parallel()
	reaperErr := errors.New("unexpected container status \"removing\"")
	f := &fakeContainerStart{t: t, ctr: &testcontainers.DockerContainer{}, failures: []error{reaperErr, nil}}

	if _, err := retryContainerStart(context.Background(), f.hooks()); err != nil {
		t.Fatalf("retryContainerStart: %v", err)
	}
	if f.attempts != 2 || f.settles != 0 || f.reaps != 1 {
		t.Fatalf("attempts = %d, settles = %d, reaps = %d, want 2, 0, 1", f.attempts, f.settles, f.reaps)
	}
}

// The retry is bounded, and when it runs out the failure names the container's
// own output instead of ending at the port lookup.
func TestRetryContainerStartExhaustedReportsLogs(t *testing.T) {
	t.Parallel()
	f := &fakeContainerStart{
		t:        t,
		ctr:      &testcontainers.DockerContainer{},
		failures: []error{portNotMappedErr(), portNotMappedErr(), portNotMappedErr()},
		logTail:  "Server ready. Accepting connections.",
	}

	ctr, err := retryContainerStart(context.Background(), f.hooks())
	if ctr != nil {
		t.Fatalf("ctr = %v, want nil after every attempt failed", ctr)
	}
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v, want the startup failure", err)
	}
	if !strings.Contains(err.Error(), "Server ready. Accepting connections.") {
		t.Fatalf("err = %v, want the container log tail attached", err)
	}
	if f.attempts != startupAttempts || f.settles != startupAttempts || f.reaps != startupAttempts {
		t.Fatalf("attempts = %d, settles = %d, reaps = %d, want %d of each",
			f.attempts, f.settles, f.reaps, startupAttempts)
	}
	if len(f.sleeps) != startupAttempts-1 || f.sleeps[0] != startupRetryDelay || f.sleeps[1] != 2*startupRetryDelay {
		t.Fatalf("sleeps = %v, want [%s %s]", f.sleeps, startupRetryDelay, 2*startupRetryDelay)
	}
}

// A readiness probe that stalls is retried on a replacement container: the
// first read through the published port timing out says nothing about the
// container that answers the second (gt-f6msc).
func TestRetryContainerStartRetriesReadinessProbe(t *testing.T) {
	t.Parallel()
	f := &fakeContainerStart{
		t:        t,
		ctr:      &testcontainers.DockerContainer{},
		failures: []error{probeFailure(t), nil},
	}

	ctr, err := retryContainerStart(context.Background(), f.hooks())
	if err != nil || ctr != f.ctr {
		t.Fatalf("retryContainerStart = (%v, %v), want the replacement container and no error", ctr, err)
	}
	if f.attempts != 2 || f.settles != 0 || f.reaps != 1 {
		t.Fatalf("attempts = %d, settles = %d, reaps = %d, want 2, 0, 1", f.attempts, f.settles, f.reaps)
	}
	if len(f.sleeps) != 1 || f.sleeps[0] != startupRetryDelay {
		t.Fatalf("sleeps = %v, want [%s]", f.sleeps, startupRetryDelay)
	}
}

// After startupAttempts stalled probes the start fails with the probe error
// and the last container's logs, so the failure says what the container did.
func TestRetryContainerStartExhaustedReadinessProbeReportsLogs(t *testing.T) {
	t.Parallel()
	f := &fakeContainerStart{
		t:        t,
		ctr:      &testcontainers.DockerContainer{},
		failures: []error{probeFailure(t), probeFailure(t), probeFailure(t)},
		logTail:  "Server ready. Accepting connections.",
	}

	ctr, err := retryContainerStart(context.Background(), f.hooks())
	if ctr != nil {
		t.Fatalf("ctr = %v, want nil after every attempt failed", ctr)
	}
	if err == nil || !errors.Is(err, errDoltReadinessProbe) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("err = %v, want the readiness-probe failure and its read timeout", err)
	}
	if !strings.Contains(err.Error(), "Server ready. Accepting connections.") {
		t.Fatalf("err = %v, want the container log tail attached", err)
	}
	if f.attempts != startupAttempts || f.reaps != startupAttempts || f.settles != 0 {
		t.Fatalf("attempts = %d, reaps = %d, settles = %d, want %d attempts and reaps, no settle",
			f.attempts, f.reaps, f.settles, startupAttempts)
	}
	if len(f.sleeps) != startupAttempts-1 || f.sleeps[0] != startupRetryDelay || f.sleeps[1] != 2*startupRetryDelay {
		t.Fatalf("sleeps = %v, want [%s %s]", f.sleeps, startupRetryDelay, 2*startupRetryDelay)
	}
}

// The probe retry is additive: a port-not-mapped failure that also wraps the
// attempt deadline keeps the retry and settle it had before gt-f6msc, because
// no gate may turn a stalled-looking error into a reported one.
func TestRetryContainerStartStillRetriesAndSettlesUnmappedPortDeadline(t *testing.T) {
	t.Parallel()
	f := &fakeContainerStart{
		t:        t,
		ctr:      &testcontainers.DockerContainer{},
		failures: []error{unmappedPortDeadlineErr(t), nil},
	}

	ctr, err := retryContainerStart(context.Background(), f.hooks())
	if err != nil || ctr != f.ctr {
		t.Fatalf("retryContainerStart = (%v, %v), want the replacement container and no error", ctr, err)
	}
	if f.attempts != 2 || f.settles != 1 || f.reaps != 1 {
		t.Fatalf("attempts = %d, settles = %d, reaps = %d, want 2, 1, 1", f.attempts, f.settles, f.reaps)
	}
	if len(f.sleeps) != 1 || f.sleeps[0] != startupRetryDelay {
		t.Fatalf("sleeps = %v, want [%s]", f.sleeps, startupRetryDelay)
	}
}

// An error the retry does not recognise is reported at once, still with the
// container's logs, and the container it left is reaped rather than leaked.
func TestRetryContainerStartDoesNotRetryOtherFailures(t *testing.T) {
	t.Parallel()
	f := &fakeContainerStart{
		t:        t,
		ctr:      &testcontainers.DockerContainer{},
		failures: []error{errors.New("pull access denied for dolthub/dolt-sql-server")},
		logTail:  "no matching manifest",
	}

	_, err := retryContainerStart(context.Background(), f.hooks())
	if err == nil || !strings.Contains(err.Error(), "pull access denied") ||
		!strings.Contains(err.Error(), "no matching manifest") {
		t.Fatalf("err = %v, want the pull failure with its logs", err)
	}
	if f.attempts != 1 || f.reaps != 1 || len(f.sleeps) != 0 {
		t.Fatalf("attempts = %d, reaps = %d, sleeps = %v, want one attempt, reaped", f.attempts, f.reaps, f.sleeps)
	}
}

// A start that stalls (gt-16rk2: one sat 3.5 minutes after "Container is
// ready") fails at the attempt budget with the container's logs, and is not
// retried.
func TestRetryContainerStartBoundsAStalledStart(t *testing.T) {
	t.Parallel()
	f := &fakeContainerStart{t: t, ctr: &testcontainers.DockerContainer{}, logTail: "Server ready. Accepting connections."}
	hooks := f.hooks()
	hooks.attemptTimeout = time.Millisecond
	hooks.start = func(ctx context.Context) (testcontainers.Container, error) {
		f.attempts++
		<-ctx.Done()
		return f.ctr, ctx.Err()
	}

	_, err := retryContainerStart(context.Background(), hooks)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "did not finish within 1ms") {
		t.Fatalf("err = %v, want the attempt deadline named", err)
	}
	if !strings.Contains(err.Error(), "Server ready. Accepting connections.") {
		t.Fatalf("err = %v, want the container log tail attached", err)
	}
	if f.attempts != 1 || f.reaps != 1 {
		t.Fatalf("attempts = %d, reaps = %d, want one attempt, reaped", f.attempts, f.reaps)
	}
}

// A failure that never produced a container (Docker unreachable) is reported
// verbatim: there is no log to read, and the callers match on this text to skip
// rather than fail.
func TestRetryContainerStartReportsStartFailureWithoutContainer(t *testing.T) {
	t.Parallel()
	dockerErr := errors.New("testcontainers docker unavailable: rootless Docker not found")
	f := &fakeContainerStart{t: t, failures: []error{dockerErr}}

	_, err := retryContainerStart(context.Background(), f.hooks())
	if !errors.Is(err, dockerErr) {
		t.Fatalf("err = %v, want %v", err, dockerErr)
	}
	if err.Error() != dockerErr.Error() {
		t.Fatalf("err = %q, want it unchanged", err)
	}
}

func TestWithContainerLogs(t *testing.T) {
	t.Parallel()
	base := portNotMappedErr()
	tests := []struct {
		name    string
		tail    string
		logErr  error
		want    []string
		notWant string
	}{
		{
			name: "tail attached",
			tail: "Server ready. Accepting connections.",
			want: []string{`port "3306/tcp" not found`, "container logs", "Server ready"},
		},
		{
			name:   "logs unavailable",
			logErr: errors.New("no such container"),
			want:   []string{"container logs unavailable", "no such container"},
		},
		{
			name:    "logs empty",
			tail:    "  \n\n",
			want:    []string{"container logs empty"},
			notWant: "---",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := withContainerLogs(base, tt.tail, tt.logErr)
			if !errors.Is(err, base) {
				t.Fatalf("err = %v, want it to wrap the startup failure", err)
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want %q in it", err, want)
				}
			}
			if tt.notWant != "" && strings.Contains(err.Error(), tt.notWant) {
				t.Errorf("err = %v, want no %q in it", err, tt.notWant)
			}
		})
	}
}

func TestIsRetriableContainerStartErr(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "unmapped port", err: portNotMappedErr(), want: true},
		{name: "reaper removing", err: errors.New("unexpected container status \"removing\""), want: true},
		{name: "readiness probe", err: probeFailure(t), want: true},
		{name: "missing image", err: errors.New("pull access denied for dolthub/dolt-sql-server"), want: false},
		{name: "init failure", err: errors.New("initialize: error creating database gt_test: connection refused"), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isRetriableContainerStartErr(tt.err); got != tt.want {
				t.Fatalf("isRetriableContainerStartErr(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
