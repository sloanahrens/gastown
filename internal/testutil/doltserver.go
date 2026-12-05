//go:build !windows

package testutil

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql" // required by testcontainers Dolt module
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/slot"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// DoltDockerImage is the Docker image used for Dolt test containers.
// DOLT_ROOT_HOST=% tells the entrypoint to create root@'%' (available
// since Dolt 1.46.0), which lets testcontainers connect via TCP.
const DoltDockerImage = "dolthub/dolt-sql-server:2.0.7"

// doltContainerPort is the port the image serves on, and the container port
// every lookup in this file asks Docker to map.
const doltContainerPort = "3306/tcp"

// DoltTmpfsEnv opts a run out of the tmpfs data dir ("0" = keep data on the
// VM disk), for a Docker runtime that cannot mount tmpfs over the image's
// declared volume.
const DoltTmpfsEnv = "GT_TEST_DOLT_TMPFS"

// doltDataDir is the image's data directory (its declared VOLUME).
const doltDataDir = "/var/lib/dolt"

const (
	// startupAttempts is how many containers one startup may burn before its
	// failure is reported. A failed attempt is replaced rather than waited on:
	// dolt.Run's initialize (database and user creation) runs after the port
	// lookup, so a container whose lookup failed was never initialized.
	startupAttempts = 3
	// startupRetryDelay is the backoff before the second startup attempt; it
	// doubles per attempt.
	startupRetryDelay = 2 * time.Second
	// mappedPortPollInterval is the gap between mapped-port lookups.
	mappedPortPollInterval = 500 * time.Millisecond
	// mappedPortPolls is how many lookups a container that testcontainers
	// reports as running gets before its startup is called failed. Sixty at
	// 500ms is a 30s budget, counted in polls rather than read off the clock
	// so the wait is testable without real time passing.
	mappedPortPolls = 60
	// startupLogTailLines is how much container output a startup failure
	// carries into its error message.
	startupLogTailLines = 40
	// startAttemptTimeout bounds one container start: image pull, create,
	// the log waits and the readiness probe. Every Docker and SQL call in a
	// start runs under it, so a start that stalls fails with the container's
	// logs instead of holding the package until the go test timeout
	// (gt-16rk2).
	startAttemptTimeout = 3 * time.Minute
	// logWaitTimeout bounds each log line a start waits for. A healthy
	// container prints both within seconds.
	logWaitTimeout = 90 * time.Second
	// terminateTimeout bounds stopping and removing one container.
	terminateTimeout = time.Minute
)

// doltServerReadyLog is the line dolt sql-server prints once it listens.
const doltServerReadyLog = "Server ready. Accepting connections."

// errDoltReadinessProbe marks a start whose container published its port but
// did not answer the readiness probe (gt-f6msc: the first read through the
// published port sat past the DSN's read timeout). The retry replaces such a
// container with a different one on a new port, and startupAttempts bounds how
// many replacements a start may burn.
var errDoltReadinessProbe = errors.New("dolt readiness probe")

// portLookup returns the host port Docker published for a container port.
type portLookup func(ctx context.Context, containerPort string) (string, error)

// doltPortLookup returns ctr's published Dolt port.
func doltPortLookup(ctr testcontainers.Container) portLookup {
	return func(ctx context.Context, containerPort string) (string, error) {
		p, err := ctr.MappedPort(ctx, containerPort)
		if err != nil {
			return "", err
		}
		return p.Port(), nil
	}
}

// waitForMappedPort polls lookup until Docker answers with a host port for the
// container's Dolt port, returning the last lookup error once the polls run out.
//
// The lookup inspects the container's published bindings, and Docker can answer
// it with no binding for a container it reports as running and serving: the
// gates saw three tests in two packages die on `port "3306/tcp" not found`
// while a concurrent container-backed suite held the Docker VM (gt-jvve). The
// wait turns that window into a delay instead of a failed suite.
func waitForMappedPort(ctx context.Context, lookup portLookup) (string, error) {
	return waitForMappedPortSleeping(ctx, lookup, time.Sleep)
}

// waitForMappedPortSleeping is waitForMappedPort sleeping through sleep, so
// its tests do not spend the budget in real time.
func waitForMappedPortSleeping(ctx context.Context, lookup portLookup, sleep func(time.Duration)) (string, error) {
	var lastErr error
	for poll := range mappedPortPolls {
		port, err := lookup(ctx, doltContainerPort)
		if err == nil {
			return port, nil
		}
		lastErr = err
		if poll < mappedPortPolls-1 {
			sleep(mappedPortPollInterval)
		}
	}
	return "", lastErr
}

var (
	doltCtr     testcontainers.Container
	doltCtrOnce sync.Once
	doltCtrErr  error
	doltCtrPort string
	dockerOnce  sync.Once
	dockerAvail bool
)

const dockerTestsSkipMsg = "container-backed tests are opt-in: set " + DockerTestsEnv + "=1 (make test does) and run under gt slot run"

// dockerMissingMsg fails an opted-in container test on a host without Docker:
// the opt-in says the run wants the coverage, so losing it is a failure.
const dockerMissingMsg = "Docker is not available, though " + DockerTestsEnv + "=1 opted in to the container-backed tests"

// isDockerAvailable returns true if the Docker daemon is reachable.
// The result is cached after the first call.
func isDockerAvailable() bool {
	dockerOnce.Do(func() {
		dockerAvail = exec.Command("docker", "info").Run() == nil
	})
	return dockerAvail
}

// isReaperRemovingErr returns true if the error is a transient "removing"
// status from the testcontainers Ryuk reaper. This happens when a previous
// test run's reaper container is still being cleaned up by Docker.
func isReaperRemovingErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "unexpected container status") &&
		strings.Contains(err.Error(), "removing")
}

// runDoltContainer starts one Dolt container and probes it. It returns the
// container even when the start fails, so the caller can read its logs and
// remove it.
//
// It does not use the testcontainers dolt module: the module's initialize
// pings and creates its user with database/sql calls that take no context, on
// a DSN with no read timeout, so a server that accepts the connection and
// never answers holds the start forever after "Container is ready" (gt-16rk2:
// a start sat 3.5 minutes there). The image's entrypoint already creates
// DOLT_DATABASE, and no test logs in as the module's user.
func runDoltContainer(ctx context.Context) (ctr testcontainers.Container, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("testcontainers docker unavailable: %v", r)
		}
	}()

	dc, err := testcontainers.Run(ctx, DoltDockerImage, doltContainerOpts()...)
	if dc != nil {
		ctr = dc
	}
	if err != nil {
		return ctr, fmt.Errorf("run dolt: %w", err)
	}
	if err := awaitDoltReady(ctx, doltPortLookup(ctr), pingDolt); err != nil {
		return ctr, err
	}
	return ctr, nil
}

// awaitDoltReady is runDoltContainer's readiness step: wait for the port Docker
// published, then probe it. A probe failure wraps errDoltReadinessProbe, which
// is what makes the start retriable (gt-f6msc).
func awaitDoltReady(ctx context.Context, lookup portLookup, probe func(ctx context.Context, port string) error) error {
	return awaitDoltReadySleeping(ctx, lookup, probe, time.Sleep)
}

// awaitDoltReadySleeping is awaitDoltReady sleeping through sleep, so a test
// that walks the whole poll budget does not spend it in real time.
func awaitDoltReadySleeping(ctx context.Context, lookup portLookup, probe func(ctx context.Context, port string) error, sleep func(time.Duration)) error {
	port, err := waitForMappedPortSleeping(ctx, lookup, sleep)
	if err != nil {
		return err
	}
	if err := probe(ctx, port); err != nil {
		// Both wraps: the sentinel decides retriability, the probe error is
		// what a reader needs to see.
		return fmt.Errorf("%w: %w", errDoltReadinessProbe, err)
	}
	return nil
}

// pingDolt opens a session on the server at port and pings it, bounded by ctx
// and by the DSN's own dial and read timeouts.
func pingDolt(ctx context.Context, port string) error {
	db, err := sql.Open("mysql", "root:@tcp(127.0.0.1:"+port+")/?timeout=10s&readTimeout=30s&writeTimeout=30s")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return db.PingContext(ctx)
}

// doltEntrypointDoneLog is the last line the dolt-sql-server image's
// entrypoint prints, after its init SQL; until then a statement that
// changes the catalog can kill the container.
const doltEntrypointDoneLog = "Dolt init process done. Ready for connections."

// doltContainerOpts is every option a test Dolt container starts with. The
// data dir is tmpfs by default: each bd init DOLT_COMMITs 66 migrations, and
// on the Docker Desktop VM disk every commit's fsync reaches the host SSD
// (claude-yfj). A container's data is ~18 MB; the 2g cap bounds a runaway.
//
// Every container is labeled with this test process's pid, host and start time
// (slot.TestContainerOwnerLabels, gt-ehlga), so the container-gate can tell a
// container a killed or failed run left behind from a live suite's by
// ownership instead of by age, and remove it before the next gate waits on it.
func doltContainerOpts() []testcontainers.ContainerCustomizer {
	return doltContainerOptsIn(procEnv{})
}

// doltContainerOptsIn is doltContainerOpts reading DoltTmpfsEnv from env.
func doltContainerOptsIn(env environment) []testcontainers.ContainerCustomizer {
	opts := []testcontainers.ContainerCustomizer{
		testcontainers.WithExposedPorts(doltContainerPort),
		testcontainers.WithEnv(map[string]string{"DOLT_ROOT_HOST": "%", "DOLT_DATABASE": "gt_test"}),
		// Dolt's own "Server ready" line is not enough. The
		// image's entrypoint logs that and then keeps running init SQL
		// (a root-host check, CREATE DATABASE gt_test, SELECT FROM
		// mysql.user) through `dolt sql` under `set -e`: a statement that
		// fails there exits the entrypoint with status 1 and the container
		// dies under the tests, and one overlapping a catalog change (the
		// pool's CREATE DATABASEs, a test's CREATE or DROP) does fail. Wait
		// for the entrypoint's own last line as well.
		testcontainers.WithWaitStrategy(
			wait.ForLog(doltServerReadyLog).WithStartupTimeout(logWaitTimeout),
			wait.ForLog(doltEntrypointDoneLog).WithStartupTimeout(logWaitTimeout),
		),
	}
	if labels := slot.TestContainerOwnerLabels(); labels != nil {
		opts = append(opts, testcontainers.WithLabels(labels))
	}
	if getenv(env, DoltTmpfsEnv) != "0" {
		opts = append(opts, testcontainers.WithTmpfs(map[string]string{doltDataDir: "rw,size=2g"}))
	}
	return opts
}

// isPortNotMappedErr reports whether err is the inspect-backed port lookup
// answering that Docker has no binding for the container's Dolt port.
func isPortNotMappedErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "not found") &&
		strings.Contains(err.Error(), doltContainerPort)
}

// isRetriableContainerStartErr reports whether a failed container start is one
// a replacement attempt clears: the reaper still removing the previous
// container's status, a port binding Docker had not published yet (gt-jvve),
// or a readiness probe the container did not answer (gt-f6msc).
func isRetriableContainerStartErr(err error) bool {
	return isReaperRemovingErr(err) || isPortNotMappedErr(err) || errors.Is(err, errDoltReadinessProbe)
}

// settleDoltContainer waits for ctr's published port so the daemon that
// answers the lookup is the one that starts the replacement.
func settleDoltContainer(ctx context.Context, ctr testcontainers.Container) {
	if noContainer(ctr) {
		return
	}
	_, _ = waitForMappedPort(ctx, doltPortLookup(ctr))
}

// reapFailedContainer stops a container whose startup failed, so it does not
// hold a host port and its share of the shared Docker VM while the next
// attempt runs. The termination error is dropped because the startup failure
// is the one worth reporting, and the reaper collects what this misses
// (gt-p98h).
func reapFailedContainer(ctr testcontainers.Container) {
	if noContainer(ctr) {
		return
	}
	_ = terminateContainer(ctr)
}

// containerLogTail returns the last startupLogTailLines of ctr's output, which
// is what a startup failure is missing when it reports only the port lookup
// that raced the container (gt-jvve).
func containerLogTail(ctx context.Context, ctr testcontainers.Container) (string, error) {
	if noContainer(ctr) {
		return "", errors.New("the failed start left no container to read")
	}
	logs, err := ctr.Logs(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = logs.Close() }()

	var lines []string
	scanner := bufio.NewScanner(logs)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if len(lines) > startupLogTailLines {
		lines = lines[len(lines)-startupLogTailLines:]
	}
	return strings.Join(lines, "\n"), nil
}

// withContainerLogs appends a container log tail to a startup failure. A tail
// that could not be read is named rather than dropped, so a failure that has
// no logs says so instead of looking like a failure that had none to give.
func withContainerLogs(err error, tail string, logErr error) error {
	switch {
	case logErr != nil:
		return fmt.Errorf("%w (container logs unavailable: %v)", err, logErr)
	case strings.TrimSpace(tail) == "":
		return fmt.Errorf("%w (container logs empty)", err)
	}
	return fmt.Errorf("%w\n--- container logs (last %d lines) ---\n%s", err, startupLogTailLines, tail)
}

// containerStartError attaches ctr's log tail to a startup failure whose
// container outlived it.
func containerStartError(ctx context.Context, ctr testcontainers.Container, err error) error {
	tail, logErr := containerLogTail(ctx, ctr)
	return withContainerLogs(err, tail, logErr)
}

// containerStartHooks is one container start plus what the retry does with a
// failed one. Fields rather than direct calls so the wait and retry path is
// testable with a fake (gt-jvve); the production set is in
// runDoltContainerWithRetry.
type containerStartHooks struct {
	start  func(ctx context.Context) (testcontainers.Container, error)
	settle func(ctx context.Context, ctr testcontainers.Container)
	reap   func(ctr testcontainers.Container)
	logs   func(ctx context.Context, ctr testcontainers.Container) (string, error)
	sleep  func(time.Duration)
	// attemptTimeout bounds each start (startAttemptTimeout).
	attemptTimeout time.Duration
}

// retryContainerStart starts one Dolt container, retrying the failures
// isRetriableContainerStartErr names, and reports the last failure with that
// container's logs attached. Each attempt runs under hooks.attemptTimeout; one
// that runs out is reported, not retried, since a start that stalled once
// under the same load is likely to stall again. Every failed attempt's
// container is reaped, the last one after its logs are read.
func retryContainerStart(ctx context.Context, hooks containerStartHooks) (testcontainers.Container, error) {
	delay := startupRetryDelay

	for attempt := 0; ; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, hooks.attemptTimeout)
		ctr, err := hooks.start(attemptCtx)
		cancel()
		if err == nil {
			return ctr, nil
		}
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			err = fmt.Errorf("container start did not finish within %s (gt-16rk2): %w", hooks.attemptTimeout, err)
		}
		retriable := isRetriableContainerStartErr(err)
		if retriable && isPortNotMappedErr(err) {
			hooks.settle(ctx, ctr)
		}
		if !retriable || attempt == startupAttempts-1 {
			if noContainer(ctr) {
				return nil, err
			}
			logCtx, cancelLogs := context.WithTimeout(context.WithoutCancel(ctx), terminateTimeout)
			tail, logErr := hooks.logs(logCtx, ctr)
			cancelLogs()
			hooks.reap(ctr)
			return nil, withContainerLogs(err, tail, logErr)
		}
		hooks.reap(ctr)
		hooks.sleep(delay)
		delay *= 2
	}
}

// noContainer reports whether ctr holds no container, including a typed nil pointer
// a failed start returned.
func noContainer(ctr testcontainers.Container) bool {
	if ctr == nil {
		return true
	}
	if d, ok := ctr.(*testcontainers.DockerContainer); ok && d == nil {
		return true
	}
	return false
}

// timedContainerStart wraps start so every call writes one line to w with how
// long it took, at 10ms resolution: "testutil: Dolt container ready in <d>" on
// success, "testutil: Dolt container start failed after <d>" on an error. A
// retried start prints one line per attempt. It returns start's container and
// error unchanged.
func timedContainerStart(w io.Writer, now func() time.Time, start func(context.Context) (testcontainers.Container, error)) func(context.Context) (testcontainers.Container, error) {
	return func(ctx context.Context) (testcontainers.Container, error) {
		began := now()
		ctr, err := start(ctx)
		took := now().Sub(began).Round(10 * time.Millisecond)
		if err != nil {
			fmt.Fprintf(w, "testutil: Dolt container start failed after %s\n", took)
			return ctr, err
		}
		fmt.Fprintf(w, "testutil: Dolt container ready in %s\n", took)
		return ctr, nil
	}
}

// doltContainerStartHooks is runDoltContainerWithRetry's hook set: the start it
// is given, timed to w, plus the retry's settle, reap, logs and sleep hooks.
func doltContainerStartHooks(w io.Writer, now func() time.Time, start func(context.Context) (testcontainers.Container, error)) containerStartHooks {
	return containerStartHooks{
		start:          timedContainerStart(w, now, start),
		settle:         settleDoltContainer,
		reap:           reapFailedContainer,
		logs:           containerLogTail,
		sleep:          time.Sleep,
		attemptTimeout: startAttemptTimeout,
	}
}

// runDoltContainerWithRetry starts a Dolt container, retrying the transient
// startup failures up to startupAttempts times. Every attempt logs its duration
// to stderr.
func runDoltContainerWithRetry(ctx context.Context) (testcontainers.Container, error) {
	return retryContainerStart(ctx, doltContainerStartHooks(os.Stderr, time.Now, runDoltContainer))
}

// terminateContainer stops and removes ctr, bounded by terminateTimeout.
func terminateContainer(ctr testcontainers.Container) error {
	ctx, cancel := context.WithTimeout(context.Background(), terminateTimeout)
	defer cancel()
	return testcontainers.TerminateContainer(ctr, testcontainers.StopContext(ctx))
}

// startSharedDoltContainer starts the shared Dolt container and sets
// GT_DOLT_PORT and BEADS_DOLT_PORT process-wide.
func startSharedDoltContainer() {
	ctx := context.Background()
	ctr, err := runDoltContainerWithRetry(ctx)
	if err != nil {
		doltCtrErr = fmt.Errorf("starting Dolt container: %w", err)
		return
	}

	p, err := waitForMappedPort(ctx, doltPortLookup(ctr))
	if err != nil {
		doltCtrErr = containerStartError(ctx, ctr, fmt.Errorf("getting mapped port: %w", err))
		_ = terminateContainer(ctr)
		return
	}

	portNum, err := strconv.Atoi(p)
	if err == nil {
		err = createDoltPool(portNum)
	}
	if err != nil {
		doltCtrErr = containerStartError(ctx, ctr, err)
		_ = terminateContainer(ctr)
		return
	}

	doltCtr = ctr
	doltCtrPort = p
	//testpolicy:allow prod-no-setenv — the shared container's routing must reach every test and subprocess in the binary
	os.Setenv("GT_DOLT_PORT", doltCtrPort) //nolint:tenv // intentional process-wide env
	//testpolicy:allow prod-no-setenv — the shared container's routing must reach every test and subprocess in the binary
	os.Setenv("BEADS_DOLT_PORT", doltCtrPort) //nolint:tenv // intentional process-wide env
	//testpolicy:allow prod-no-setenv — the shared container's routing must reach every test and subprocess in the binary
	os.Setenv("GT_TEST_EXTERNAL_DOLT", "1") //nolint:tenv // integration tests reuse this container
	// This container is always ephemeral and test-only (never production), so
	// declare it a dedicated test server. Without this, bd refuses to connect
	// the testdb_* databases minted by isolated InitForTest calls (gt-uq28):
	// "set BEADS_TEST_SERVER=1 on a dedicated test server". Process-wide
	// because callers reaching this port through a non-isolated beads client
	// (e.g. refinery's Manager, which inherits os.Environ() directly) need it
	// too, not just testutil.RequireDoltContainer's direct callers.
	//testpolicy:allow prod-no-setenv — the shared container's routing must reach every test and subprocess in the binary
	os.Setenv("BEADS_TEST_SERVER", "1") //nolint:tenv // intentional process-wide env
	// Isolated beads clients strip BEADS_*; they pass BEADS_TEST_SERVER to bd
	// only for a registered port (gt-fcxe9.9).
	beads.RegisterTestServerPort(portNum)
}

// EnsureDoltContainerForTestMain starts a shared Dolt container for use in
// TestMain functions. Call TerminateDoltContainer() after m.Run() to clean up.
// Sets both GT_DOLT_PORT and BEADS_DOLT_PORT process-wide.
//
// The only caller is StartHermetic (WithDolt). Without the opt-in it logs the
// error and continues with the port variables left poisoned, and the
// package's container tests skip (TestStartHermetic_WithDoltWithoutOptIn);
// with the opt-in the error fails the package
// (TestStartHermetic_WithDoltOptedInFailsWithoutContainer).
func EnsureDoltContainerForTestMain() error {
	if err := containerOptIn(procEnv{}); err != nil {
		return err
	}
	if !isDockerAvailable() {
		return fmt.Errorf("Docker not available")
	}

	doltCtrOnce.Do(startSharedDoltContainer)
	return doltCtrErr
}

// RequireDoltContainer ensures a shared Dolt container is running. It skips
// the test unless GT_TEST_DOCKER=1 opts in; once opted in, a missing Docker or
// a container that will not start fails it.
func RequireDoltContainer(t *testing.T) {
	// EnsureDoltContainerForTestMain is the shared start-once path: it runs
	// the container start and returns its error, the one read of doltCtrErr.
	requireDoltContainerWith(t, procEnv{}, isDockerAvailable, EnsureDoltContainerForTestMain, func(t testing.TB) {
		state, logTail := dockerContainerReads(doltCtr)
		checkSharedDoltServer(t, &sharedDoltVerdict,
			func(ctx context.Context) error { return probeDoltServer(ctx, doltCtrPort, openDoltProbe) },
			state, logTail)
	})
}

// requireDoltContainerWith is RequireDoltContainer with its environment, its
// container-engine check, its start and its server check passed in, so a test
// drives every refusal without Docker or a package global.
func requireDoltContainerWith(t testing.TB, env environment, dockerAvailable func() bool, start func() error, check func(testing.TB)) {
	t.Helper()
	requireContainerOptIn(t, env)
	if !dockerAvailable() {
		t.Fatalf("%s", dockerMissingMsg)
		// A real Fatalf never returns; a recorder that returns must not start.
		return
	}
	if err := start(); err != nil {
		t.Fatalf("Dolt container setup failed (%s=1 opted in, so a missing container fails): %v", DockerTestsEnv, err)
		// A real Fatalf never returns; a recorder that returns must not check.
		return
	}
	check(t)
}

// containerOptIn is the error every container entry point returns, or skips
// with, when env has not opted in (DockerTestsEnv).
func containerOptIn(env environment) error {
	if !dockerTestsEnabled(env) {
		return fmt.Errorf("%s", dockerTestsSkipMsg)
	}
	return nil
}

// requireContainerOptIn skips t unless env opted in to container tests.
func requireContainerOptIn(t testing.TB, env environment) {
	t.Helper()
	if err := containerOptIn(env); err != nil {
		t.Skip(err.Error())
	}
}

// DoltContainerAddr returns the address (host:port) of the Dolt container.
func DoltContainerAddr() string {
	return "127.0.0.1:" + doltCtrPort
}

// DoltContainerPort returns the mapped host port of the Dolt container.
func DoltContainerPort() string {
	return doltCtrPort
}

// TerminateDoltContainer stops and removes the shared Dolt container.
// Called from TestMain after m.Run(). Returns the termination error instead
// of swallowing it: a container that fails to terminate keeps running and
// holding memory on the shared Docker VM until something notices (gt-p98h,
// gt-n5g6 - a fleet of hours-old leaked containers is exactly how the VM's
// 7.6GiB got exhausted town-wide, undetected because this used to discard
// the error).
//
// Before the container goes, the pool's catalog guard runs (releaseDoltPool):
// a database created or dropped while tests ran fails the package, with an
// error that wraps ErrDoltCatalogChanged and names each database.
//
// The scratch containers (LeaseScratchDoltContainer) go too.
func TerminateDoltContainer() error {
	scratchErr := terminateScratchDoltContainer()
	if doltCtr == nil {
		return scratchErr
	}
	catalogErr := releaseDoltPool()
	err := terminateContainer(doltCtr)
	doltCtr = nil
	return errors.Join(catalogErr, err, scratchErr)
}
