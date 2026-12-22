package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"runtime/metrics"
	"sync"
	"syscall"
	"time"

	"github.com/steveyegge/gastown/internal/bdgateway"
)

// serveConfig is what bdgw serve adds to the shared settings.
type serveConfig struct {
	config
	addr string
	// pushAddr is the push-only listener's address. Empty turns that listener
	// off, so a deployment without the push Service serves one port only.
	pushAddr      string
	shutdownGrace time.Duration
	// reservedActorsFile names the reserved-actor list serve loads before it
	// listens. Empty is unset, and then no actor is reserved.
	reservedActorsFile string
	// newGateway builds the gateway from the pieces serve loads. A test
	// replaces it to drive the refusal of an unwired gateway, which serve's own
	// pieces cannot produce.
	newGateway func(bdgateway.GatewayOptions) (*bdgateway.Gateway, error)
	// listen opens the sockets serve accepts on. A test replaces it with
	// in-memory listeners, so a unit test runs the real drain without a socket.
	listen func(addr string) (net.Listener, error)
	// dial opens the Dolt probe's connection. Its own timeout bounds the check,
	// so readiness does not inherit its limit from the caller's context; a test
	// replaces it to drive each answer without a socket.
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// heapWatch runs the heap watch --heap-profile-bytes starts. A test replaces
	// it with a wrapper that counts its starts and returns.
	heapWatch func(ctx context.Context, ticks <-chan time.Time, heapInUse func() uint64, threshold uint64, writeProfile func() error, logf func(format string, args ...any))
}

func newServeConfig() *serveConfig {
	return &serveConfig{
		config:   defaultConfig(),
		addr:     defaultAddr,
		pushAddr: defaultPushAddr,
		// Longer than the largest class maximum (120 s), so a call already
		// running at shutdown finishes rather than being cut by the drain.
		shutdownGrace: 130 * time.Second,
		newGateway:    bdgateway.NewGateway,
		heapWatch:     bdgateway.RunHeapWatch,
		listen: func(addr string) (net.Listener, error) {
			return net.Listen("tcp", addr)
		},
		dial: (&net.Dialer{Timeout: doltProbeTimeout}).DialContext,
	}
}

// bindServe adds serve's own flags to fs. runServe and the tests bind the same
// set, so a test that parses a flag drives the binding the command uses.
func bindServe(fs *flag.FlagSet, sc *serveConfig) {
	bindShared(fs, &sc.config)
	fs.StringVar(&sc.addr, "addr", sc.addr, "the address to listen on")
	fs.StringVar(&sc.pushAddr, "push-addr", sc.pushAddr, "the push-only listener's address; empty turns it off")
	fs.DurationVar(&sc.shutdownGrace, "shutdown-grace", sc.shutdownGrace, "how long a graceful shutdown waits for calls in flight")
	fs.BoolVar(&sc.logPerPod, "log-per-pod", sc.logPerPod, "write the call log under <log-dir>/<hostname>, so each pod has its own")
	// An empty path is refused rather than read as unset: an operator who
	// names a file that is blank must not start with no actor reserved.
	fs.Func("reserved-actors-file", "the JSON array of actor names only an operator token may speak as; unset reserves none", func(s string) error {
		if s == "" {
			return errors.New("empty path; leave the flag unset to reserve no actors")
		}
		sc.reservedActorsFile = s
		return nil
	})
}

func runServe(args []string, stderr io.Writer) int {
	return runServeWith(args, stderr, newServeConfig)
}

// runServeWith is runServe's body. newConfig builds the config the flags bind
// onto, so a test replaces the hostname seam; runServe passes newServeConfig.
func runServeWith(args []string, stderr io.Writer, newConfig func() *serveConfig) int {
	sc := newConfig()
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindServe(fs, sc)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bdgw serve: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	if err := sc.require("tokens-dir", "verbs", "log-dir", "workspace", "bd", "home"); err != nil {
		fmt.Fprintln(stderr, "bdgw serve:", err)
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, sc); err != nil {
		fmt.Fprintln(stderr, "bdgw serve:", err)
		return exitFailed
	}
	return exitOK
}

// serve builds every piece, serves until ctx ends, and then drains: new calls
// are refused at once and the ones already running finish within the grace.
func serve(ctx context.Context, sc *serveConfig) error {
	auth, err := bdgateway.NewAuthenticator(sc.tokensDir)
	if err != nil {
		return err
	}
	policy, err := bdgateway.LoadPolicyFile(sc.verbsPath)
	if err != nil {
		return err
	}
	// The list is read before the workspace store or the call log touches disk,
	// so a refused file leaves nothing behind. Unset, it is nil and reserves nothing.
	var reserved *bdgateway.ReservedActors
	if sc.reservedActorsFile != "" {
		reserved, err = bdgateway.LoadReservedActors(sc.reservedActorsFile)
		if err != nil {
			return fmt.Errorf("reserved actors: %w", err)
		}
	}
	workspaces, err := bdgateway.OpenWorkspaceStore(sc.workspaceRoot)
	if err != nil {
		return err
	}
	log, err := sc.callLog(policy)
	if err != nil {
		return err
	}
	defer func() {
		if err := log.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "bdgw serve: call log:", err)
		}
	}()
	runner, err := sc.executor()
	if err != nil {
		return err
	}
	// The busy minutes' slot peaks are worth a log line each, so the cap is
	// tuned from data and a burst shows in the log (gt-easis6). The logger's
	// context is serve's own, so it stops and is waited for when serve returns,
	// not only when the process's context ends.
	peakCtx, stopPeak := context.WithCancel(ctx)
	peakTicker := time.NewTicker(time.Minute)
	peakDone := make(chan struct{})
	go func() {
		defer close(peakDone)
		bdgateway.RunPeakLog(peakCtx, peakTicker.C, runner.TakeWindowStats, readMemStats, runner.TakeChildMemStats, func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "bdgw serve: "+format+"\n", args...)
		})
	}()
	defer func() {
		stopPeak()
		peakTicker.Stop()
		<-peakDone
	}()
	// The heap watch writes a profile, in the call log's directory, when the heap
	// in use first passes the flag's threshold. It stops and is waited for on
	// return, as the peak log is; zero starts none.
	if sc.heapProfileBytes > 0 {
		heapCtx, stopHeap := context.WithCancel(ctx)
		heapTicker := time.NewTicker(time.Second)
		heapDone := make(chan struct{})
		go func() {
			defer close(heapDone)
			sc.heapWatch(heapCtx, heapTicker.C, heapInUse, sc.heapProfileBytes,
				func() error { return bdgateway.WriteHeapProfile(log.Dir()) },
				func(format string, args ...any) { fmt.Fprintf(os.Stderr, "bdgw serve: "+format+"\n", args...) })
		}()
		defer func() {
			stopHeap()
			heapTicker.Stop()
			<-heapDone
		}()
	}
	gateway, err := sc.newGateway(bdgateway.GatewayOptions{
		Auth:       auth,
		Policy:     policy,
		Workspaces: workspaces,
		Log:        log,
		// The shared root, not the pod's own directory: GET /v1/calls must show
		// every pod's calls, and each pod writes under this root.
		CallsDir:  sc.logDir,
		Runner:    runner,
		Caps:      runner,
		DoltProbe: newDoltProbe(sc.doltHost, sc.doltPort, doltProbeTimeout, sc.dial),
		Reserved:  reserved,
	})
	if err != nil {
		return err
	}

	ln, err := sc.listen(sc.addr)
	if err != nil {
		return err
	}
	// A second, push-only listener gives the repair routes a port a Service can
	// publish while the pod is unready; an empty address keeps it off.
	var pushLn net.Listener
	if sc.pushAddr != "" {
		pushLn, err = sc.listen(sc.pushAddr)
		if err != nil {
			// No server has started on the main listener yet, so closing it keeps
			// a refused startup from leaking the socket.
			if closeErr := ln.Close(); closeErr != nil {
				return fmt.Errorf("%w; closing %s: %v", err, sc.addr, closeErr)
			}
			return err
		}
	}
	// Token rotation is a file replace followed by SIGHUP; a reload that fails
	// keeps the old table and is reported without stopping the gateway.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		if err := auth.WatchSignals(ctx, hup, func(err error) {
			fmt.Fprintln(os.Stderr, "bdgw serve: token reload:", err)
		}); err != nil {
			fmt.Fprintln(os.Stderr, "bdgw serve: token reload:", err)
		}
	}()

	mainSrv := newHTTPServer(sc.addr, gateway)
	servers := []*http.Server{mainSrv}
	listenErrs := make(chan error, 2)
	go func() { listenErrs <- mainSrv.Serve(ln) }()
	if pushLn != nil {
		pushSrv := newHTTPServer(sc.pushAddr, bdgateway.NewPushHandler(gateway))
		servers = append(servers, pushSrv)
		go func() { listenErrs <- pushSrv.Serve(pushLn) }()
	}

	var serveErr error
	var stopped int
	select {
	case err := <-listenErrs:
		stopped = 1
		// One listener stopped on its own: stop the other too, so serve never
		// leaves a server running, and report the error that ended this one.
		// ErrServerClosed is an orderly stop with nothing to report.
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = err
		}
		if drainErr := drainServers(servers, sc.shutdownGrace); serveErr == nil {
			serveErr = drainErr
		}
	case <-ctx.Done():
		gateway.BeginShutdown()
		serveErr = drainServers(servers, sc.shutdownGrace)
	}
	// Every server is shut down; wait for the Serve calls still running to
	// return, so serve never leaves a listener accepting after it returns.
	for ; stopped < len(servers); stopped++ {
		<-listenErrs
	}
	// Stop the notification before closing, so a SIGHUP arriving now is never
	// sent to a closed channel; then closing the channel ends the watcher when
	// the server stopped on its own rather than on ctx.
	signal.Stop(hup)
	close(hup)
	<-watchDone
	return serveErr
}

// heapInUse is the runtime's heap-in-use reading: the bytes in live objects and in
// dead objects the collector has not yet freed.
func heapInUse() uint64 {
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(sample)
	return sample[0].Value.Uint64()
}

// readMemStats reads the Go runtime's memory and goroutine count for the mem
// line, so a log read shows whether the server's own heap holds the memory.
func readMemStats() bdgateway.MemReading {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return bdgateway.MemReadingOf(m, runtime.NumGoroutine())
}

// newHTTPServer builds one listener's server with the gateway's timeouts, shared
// so both listeners bound a slow caller the same way. A caller cannot hold a
// connection by trickling a head or a body: the head is bounded by the codec,
// the body by the stdin cap, and both by these. The response is unbounded by
// design; bd's own timeout ends it.
func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
}

// drainServers stops every server at once and waits for the calls already
// running to finish. The deadline is shared, so a second listener never adds a
// second grace to shutdown.
func drainServers(servers []*http.Server, grace time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, srv := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = srv.Shutdown(ctx)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
