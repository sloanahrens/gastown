package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/config"
)

// workspaceHangGuard bounds each wait for a push or a timer in the reconcile
// tests. It is a hang guard only: each wait ends on the event it means, and an
// event that never comes fails the test rather than hanging it.
const workspaceHangGuard = 10 * time.Second

// fakeWorkspacePusher stands in for the gateway. The reconcile loop is the only
// caller, so n needs no lock. onCall runs before each call is sent, so a test can
// retune the daemon between two pushes; the send then tells the test the push
// happened, before it moves the clock.
type fakeWorkspacePusher struct {
	calls  chan int
	n      int
	own    []bool // whether each push carried the reconcile loop's own-push mark
	onCall func(call int)
	fail   func(call int) error
}

func (f *fakeWorkspacePusher) Push(ctx context.Context, _ string) (string, error) {
	f.n++
	f.own = append(f.own, bdgateway.IsOwnPush(ctx))
	if f.onCall != nil {
		f.onCall(f.n)
	}
	f.calls <- f.n
	if f.fail != nil {
		if err := f.fail(f.n); err != nil {
			return "", err
		}
	}
	return "sha", nil
}

// awaitPush returns the number of the next push the fake gateway receives, or
// fails the test if none comes within the hang guard.
func awaitPush(t *testing.T, calls <-chan int) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), workspaceHangGuard)
	defer cancel()
	select {
	case n := <-calls:
		return n
	case <-ctx.Done():
		t.Fatalf("no push within %s", workspaceHangGuard)
		return 0
	}
}

// advanceToTick waits until the reconcile is waiting on the clock, then moves the
// clock by d, so that wait ends at its deadline.
func advanceToTick(t *testing.T, clk *clockwork.FakeClock, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), workspaceHangGuard)
	defer cancel()
	if err := clk.BlockUntilContext(ctx, 1); err != nil {
		t.Fatalf("the reconcile is not waiting on the clock: %v", err)
	}
	clk.Advance(d)
}

// gatewayEnv is the environment of a daemon with a bd gateway named.
func gatewayEnv() map[string]string {
	return map[string]string{bdgateway.WorkspaceURLEnv: "http://localhost:7440"}
}

// withPatrols returns a daemon patrol config whose reconcile interval is s.
func withPatrols(s string) *config.DaemonPatrolConfig {
	return &config.DaemonPatrolConfig{Patrols: &config.PatrolsConfig{
		WorkspaceReconcile: &config.WorkspaceReconcileConfig{IntervalStr: s},
	}}
}

// reconcileEnabled returns a daemon patrol config whose reconcile enabled flag is
// set to on, with the default interval.
func reconcileEnabled(on bool) *config.DaemonPatrolConfig {
	return &config.DaemonPatrolConfig{Patrols: &config.PatrolsConfig{
		WorkspaceReconcile: &config.WorkspaceReconcileConfig{Enabled: &on},
	}}
}

// setPatrolConfig swaps the patrol config a daemon reads, as a reload does.
func setPatrolConfig(d *Daemon, cfg *config.DaemonPatrolConfig) {
	d.patrolMu.Lock()
	defer d.patrolMu.Unlock()
	d.patrolConfig = cfg
}

// newWorkspaceDaemon builds a daemon whose environment, clock, pusher and log are
// the test's. Its patrol config is the one given, so nil takes the default
// interval.
func newWorkspaceDaemon(t *testing.T, env map[string]string, clk clockwork.Clock, p bdgateway.WorkspacePusher, logs *lockedBuffer, patrols *config.DaemonPatrolConfig) *Daemon {
	t.Helper()
	townRoot := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	d := &Daemon{
		config:          &Config{TownRoot: townRoot},
		logger:          log.New(logs, "", 0),
		ctx:             ctx,
		clock:           clk,
		getenv:          func(key string) string { return env[key] },
		patrolConfig:    patrols,
		workspacePusher: p,
	}
	// Cleanups run last-in first-out, so this one runs before the TempDir removal:
	// it cancels the loop and waits for its last push, which records into the town.
	t.Cleanup(func() {
		cancel()
		if d.workspaceReconcileDone == nil {
			return
		}
		waitCtx, stop := context.WithTimeout(context.Background(), workspaceHangGuard)
		defer stop()
		select {
		case <-d.workspaceReconcileDone:
		case <-waitCtx.Done():
			t.Errorf("the reconcile loop did not return within %s of cancel", workspaceHangGuard)
		}
	})
	return d
}

// TestWorkspaceReconcile: with a gateway named, the daemon pushes at start and at
// each tick of its clock. A push that failed is logged and retried at the next
// tick.
func TestWorkspaceReconcile(t *testing.T) {
	t.Parallel()
	failSecond := func(call int) error {
		if call == 2 {
			return errors.New("gateway unreachable")
		}
		return nil
	}
	tests := []struct {
		name       string
		fail       func(call int) error
		wantFailed int
	}{
		{name: "every push succeeds", fail: nil, wantFailed: 0},
		{name: "a failed push is retried at the next tick", fail: failSecond, wantFailed: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := newFixedClock()
			pusher := &fakeWorkspacePusher{calls: make(chan int, 10), fail: tt.fail}
			logs := &lockedBuffer{}
			d := newWorkspaceDaemon(t, gatewayEnv(), clk, pusher, logs, nil)

			if !d.startWorkspaceReconcile() {
				t.Fatal("startWorkspaceReconcile() = false with a gateway named, want true")
			}
			for want := 1; want <= 3; want++ {
				if want > 1 {
					advanceToTick(t, clk, config.DefaultWorkspaceReconcileInterval)
				}
				if got := awaitPush(t, pusher.calls); got != want {
					t.Fatalf("push = call %d, want %d", got, want)
				}
			}

			// A failure is logged after its Push returns and before the next push
			// starts, so the log is complete once push 3 has been received.
			if n := strings.Count(logs.String(), "was not updated"); n != tt.wantFailed {
				t.Errorf("failed pushes logged = %d, want %d: %q", n, tt.wantFailed, logs.String())
			}
			if tt.wantFailed > 0 && !strings.Contains(logs.String(), "retrying at the next tick") {
				t.Errorf("the failed push was not logged as retried: %q", logs.String())
			}
		})
	}
}

// TestWorkspaceReconcileInterval: each wait is the interval the patrol config
// holds when the wait starts. An unset or valid setting is used as given; a
// refused setting is logged by name and the default is used; a setting changed
// between two ticks takes effect at the next wait.
func TestWorkspaceReconcileInterval(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// start is the patrol config at daemon start.
		start *config.DaemonPatrolConfig
		// changeAtPush2 replaces the patrol config during push 2, before the
		// reconcile reads the interval for the wait after it. Nil changes nothing.
		changeAtPush2 *config.DaemonPatrolConfig
		// ticks are the waits: each advances the clock, and the push it ends is
		// the next in order.
		ticks []time.Duration
		// wantLogs are substrings the daemon log must hold. Empty checks nothing.
		wantLogs []string
	}{
		{
			name:  "an unset interval takes the default",
			start: nil,
			ticks: []time.Duration{config.DefaultWorkspaceReconcileInterval},
		},
		{
			name:  "a valid interval is used",
			start: withPatrols("1m"),
			ticks: []time.Duration{time.Minute},
		},
		{
			name:  "a refused interval falls back to the default and is logged",
			start: withPatrols("soon"),
			ticks: []time.Duration{config.DefaultWorkspaceReconcileInterval},
			wantLogs: []string{
				"patrols.workspace_reconcile.interval \"soon\"",
				"using the " + config.DefaultWorkspaceReconcileInterval.String() + " default",
			},
		},
		{
			name:          "a setting changed between ticks applies at the next wait",
			start:         nil,
			changeAtPush2: withPatrols("1m"),
			ticks:         []time.Duration{config.DefaultWorkspaceReconcileInterval, time.Minute},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := newFixedClock()
			pusher := &fakeWorkspacePusher{calls: make(chan int, 10)}
			logs := &lockedBuffer{}
			d := newWorkspaceDaemon(t, gatewayEnv(), clk, pusher, logs, tt.start)
			pusher.onCall = func(call int) {
				if call == 2 && tt.changeAtPush2 != nil {
					setPatrolConfig(d, tt.changeAtPush2)
				}
			}

			d.startWorkspaceReconcile()
			if got := awaitPush(t, pusher.calls); got != 1 {
				t.Fatalf("start push = call %d, want 1", got)
			}
			for i, wait := range tt.ticks {
				advanceToTick(t, clk, wait)
				if got := awaitPush(t, pusher.calls); got != i+2 {
					t.Fatalf("push after a %s wait = call %d, want %d", wait, got, i+2)
				}
			}
			for _, want := range tt.wantLogs {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("log does not hold %q: %q", want, logs.String())
				}
			}
		})
	}
}

// TestWorkspaceReconcileRegistration: the reconcile is in the daemon's start-up
// list exactly when a gateway is named. The list is what startWorkspaceReconcile
// reports, and Run calls it. With no gateway it installs nothing and logs
// nothing; with a gateway its first push runs.
func TestWorkspaceReconcileRegistration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		env            map[string]string
		patrols        *config.DaemonPatrolConfig
		wantRegistered bool
	}{
		{name: "no gateway: the reconcile is not registered", env: map[string]string{}, wantRegistered: false},
		{name: "a gateway named: the reconcile is registered", env: gatewayEnv(), wantRegistered: true},
		{name: "a gateway named, enabled set to true: the reconcile is registered", env: gatewayEnv(), patrols: reconcileEnabled(true), wantRegistered: true},
		{name: "a gateway named, enabled set to false: the reconcile is not registered", env: gatewayEnv(), patrols: reconcileEnabled(false), wantRegistered: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := newFixedClock()
			pusher := &fakeWorkspacePusher{calls: make(chan int, 10)}
			logs := &lockedBuffer{}
			installs := 0
			d := newWorkspaceDaemon(t, tt.env, clk, pusher, logs, tt.patrols)
			d.installWorkspacePusher = func(bdgateway.WorkspacePusher) { installs++ }

			if got := d.startWorkspaceReconcile(); got != tt.wantRegistered {
				t.Fatalf("startWorkspaceReconcile() = %v, want %v", got, tt.wantRegistered)
			}
			if !tt.wantRegistered {
				if installs != 0 {
					t.Errorf("pusher installs with no gateway = %d, want 0", installs)
				}
				if logs.String() != "" {
					t.Errorf("log with no gateway = %q, want none", logs.String())
				}
				return
			}
			if got := awaitPush(t, pusher.calls); got != 1 {
				t.Errorf("start push = call %d, want 1", got)
			}
		})
	}
}

// TestWorkspaceReconcileOff: with no gateway configured the reconcile starts
// nothing: no push is made, no pusher is installed, nothing is logged, and the
// daemon's patrol config is the one it was given.
func TestWorkspaceReconcileOff(t *testing.T) {
	t.Parallel()
	clk := newFixedClock()
	pusher := &fakeWorkspacePusher{calls: make(chan int, 10)}
	logs := &lockedBuffer{}
	installs := 0
	cfg := withPatrols("2m")
	want := withPatrols("2m")
	d := newWorkspaceDaemon(t, map[string]string{}, clk, pusher, logs, cfg)
	d.installWorkspacePusher = func(bdgateway.WorkspacePusher) { installs++ }

	if d.startWorkspaceReconcile() {
		t.Fatal("startWorkspaceReconcile() = true with no gateway, want false")
	}
	clk.Advance(3 * config.DefaultWorkspaceReconcileInterval)
	select {
	case n := <-pusher.calls:
		t.Errorf("push %d made with no gateway, want none", n)
	default:
	}
	if installs != 0 {
		t.Errorf("pusher installs with no gateway = %d, want 0", installs)
	}
	if logs.String() != "" {
		t.Errorf("log with no gateway = %q, want none", logs.String())
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("patrol config changed with no gateway: got %+v, want %+v", cfg, want)
	}
}

// TestWorkspaceReconcileInstallsGatewayPusher: with a gateway and no injected
// pusher, the daemon installs one GatewayPusher for the gateway's URL and the
// token file the environment names, once, at start.
func TestWorkspaceReconcileInstallsGatewayPusher(t *testing.T) {
	t.Parallel()
	const url = "http://localhost:7440"
	const tokenFile = "/run/secrets/bd-gateway-token"
	env := map[string]string{
		bdgateway.WorkspaceURLEnv:   url,
		bdgateway.WorkspaceTokenEnv: tokenFile,
	}
	var installed []bdgateway.WorkspacePusher
	d := newWorkspaceDaemon(t, env, newFixedClock(), nil, &lockedBuffer{}, nil)
	d.installWorkspacePusher = func(p bdgateway.WorkspacePusher) { installed = append(installed, p) }

	d.startWorkspaceReconcile()

	if len(installed) != 1 {
		t.Fatalf("installs = %d, want 1", len(installed))
	}
	gp, ok := installed[0].(bdgateway.GatewayPusher)
	if !ok {
		t.Fatalf("installed pusher = %T, want bdgateway.GatewayPusher", installed[0])
	}
	if gp.URL != url || gp.TokenFile != tokenFile {
		t.Errorf("installed pusher = {URL %q, TokenFile %q}, want {URL %q, TokenFile %q}", gp.URL, gp.TokenFile, url, tokenFile)
	}
}

// TestWorkspaceReconcilePushURLSet: with BD_GATEWAY_URL and BD_GATEWAY_PUSH_URL
// both set, the daemon installs a GatewayPusher that carries both, and its start
// log names the push URL it pushes to. A push URL that carries credentials has
// them stripped from the log, with or without a scheme, since the log never
// holds a credential.
func TestWorkspaceReconcilePushURLSet(t *testing.T) {
	t.Parallel()
	const (
		url     = "http://127.0.0.1:7440"
		pushURL = "http://127.0.0.1:7441"
	)
	tests := []struct {
		name string
		// pushURL is the push service the environment names.
		pushURL string
		// wantLog is the URL the log line must name.
		wantLog string
		// wantSecret is text the log must not hold. Empty checks nothing.
		wantSecret string
	}{
		{name: "the push URL is carried and named in the log", pushURL: pushURL, wantLog: pushURL},
		{
			name:       "credentials in the push URL are stripped from the log",
			pushURL:    "http://pusher:hunter2@127.0.0.1:7441",
			wantLog:    pushURL,
			wantSecret: "hunter2",
		},
		{
			name:       "credentials in a schemeless push URL are stripped from the log",
			pushURL:    "pusher:hunter2@127.0.0.1:7441",
			wantLog:    "127.0.0.1:7441",
			wantSecret: "hunter2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{
				bdgateway.WorkspaceURLEnv:     url,
				bdgateway.WorkspacePushURLEnv: tt.pushURL,
			}
			logs := &lockedBuffer{}
			var installed []bdgateway.WorkspacePusher
			d := newWorkspaceDaemon(t, env, newFixedClock(), nil, logs, nil)
			d.installWorkspacePusher = func(p bdgateway.WorkspacePusher) { installed = append(installed, p) }

			if !d.startWorkspaceReconcile() {
				t.Fatal("startWorkspaceReconcile() = false with a gateway and a push URL named, want true")
			}
			if len(installed) != 1 {
				t.Fatalf("installs = %d, want 1", len(installed))
			}
			gp, ok := installed[0].(bdgateway.GatewayPusher)
			if !ok {
				t.Fatalf("installed pusher = %T, want bdgateway.GatewayPusher", installed[0])
			}
			if gp.URL != url || gp.PushURL != tt.pushURL {
				t.Errorf("installed pusher = {URL %q, PushURL %q}, want {URL %q, PushURL %q}", gp.URL, gp.PushURL, url, tt.pushURL)
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log does not name the push URL %q: %q", tt.wantLog, logs.String())
			}
			if tt.wantSecret != "" && strings.Contains(logs.String(), tt.wantSecret) {
				t.Errorf("log holds the push URL's credential: %q", logs.String())
			}
		})
	}
}

// TestWorkspaceReconcilePushURLUnset: with only BD_GATEWAY_URL set, the pusher
// carries no push URL, the reconcile starts as before and its log names the
// gateway's own URL. A push URL alone names no gateway, so the reconcile starts
// nothing.
func TestWorkspaceReconcilePushURLUnset(t *testing.T) {
	t.Parallel()
	const (
		url     = "http://127.0.0.1:7440"
		pushURL = "http://127.0.0.1:7441"
	)
	t.Run("the gateway URL alone leaves the push URL empty", func(t *testing.T) {
		t.Parallel()
		logs := &lockedBuffer{}
		var installed []bdgateway.WorkspacePusher
		d := newWorkspaceDaemon(t, map[string]string{bdgateway.WorkspaceURLEnv: url}, newFixedClock(), nil, logs, nil)
		d.installWorkspacePusher = func(p bdgateway.WorkspacePusher) { installed = append(installed, p) }

		if !d.startWorkspaceReconcile() {
			t.Fatal("startWorkspaceReconcile() = false with a gateway named and no push URL, want true")
		}
		if len(installed) != 1 {
			t.Fatalf("installs = %d, want 1", len(installed))
		}
		gp, ok := installed[0].(bdgateway.GatewayPusher)
		if !ok {
			t.Fatalf("installed pusher = %T, want bdgateway.GatewayPusher", installed[0])
		}
		if gp.URL != url {
			t.Errorf("installed pusher URL = %q, want %q", gp.URL, url)
		}
		if gp.PushURL != "" {
			t.Errorf("installed pusher PushURL = %q with only %s set, want empty", gp.PushURL, bdgateway.WorkspaceURLEnv)
		}
		if !strings.Contains(logs.String(), url) {
			t.Errorf("log does not name the gateway URL %q: %q", url, logs.String())
		}
	})
	t.Run("a push URL alone starts nothing", func(t *testing.T) {
		t.Parallel()
		logs := &lockedBuffer{}
		installs := 0
		d := newWorkspaceDaemon(t, map[string]string{bdgateway.WorkspacePushURLEnv: pushURL}, newFixedClock(), nil, logs, nil)
		d.installWorkspacePusher = func(bdgateway.WorkspacePusher) { installs++ }

		if d.startWorkspaceReconcile() {
			t.Fatalf("startWorkspaceReconcile() = true with only %s set, want false", bdgateway.WorkspacePushURLEnv)
		}
		if installs != 0 {
			t.Errorf("pusher installs with no gateway = %d, want 0", installs)
		}
		if logs.String() != "" {
			t.Errorf("log with no gateway = %q, want none", logs.String())
		}
	})
}

// routingGateway records each request the pusher sends and answers as the
// gateway does: a PUT stores and echoes the document's manifest, and a GET
// reports the live tree's hash.
type routingGateway struct {
	mu   sync.Mutex
	reqs []recordedRequest
}

type recordedRequest struct {
	method string
	url    string
}

func (g *routingGateway) Do(req *http.Request) (*http.Response, error) {
	g.mu.Lock()
	g.reqs = append(g.reqs, recordedRequest{method: req.Method, url: req.URL.String()})
	g.mu.Unlock()
	if req.Method == http.MethodPut {
		var doc struct {
			ManifestSHA string `json:"manifest_sha"`
		}
		if err := json.NewDecoder(req.Body).Decode(&doc); err != nil {
			return nil, errors.New("the document is not readable")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"manifest_sha":"` + doc.ManifestSHA + `"}`)),
		}, nil
	}
	h := http.Header{}
	h.Set(bdgateway.WorkspaceHashHeader, "sha")
	return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
}

func (g *routingGateway) requests() []recordedRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]recordedRequest(nil), g.reqs...)
}

// TestWorkspaceReconcilePushURLRoutesPush: the pusher the daemon installs sends
// its push to the push URL and its probe to the gateway URL. The two URLs
// differ by port, so a request that reached the wrong one fails.
func TestWorkspaceReconcilePushURLRoutesPush(t *testing.T) {
	t.Parallel()
	const (
		url     = "http://127.0.0.1:7440"
		pushURL = "http://127.0.0.1:7441"
	)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatalf("writing the token file: %v", err)
	}
	gw := &routingGateway{}
	d := newWorkspaceDaemon(t, map[string]string{
		bdgateway.WorkspaceURLEnv:     url,
		bdgateway.WorkspacePushURLEnv: pushURL,
		bdgateway.WorkspaceTokenEnv:   token,
	}, newFixedClock(), nil, &lockedBuffer{}, nil)
	d.workspaceHTTP = gw
	var installed []bdgateway.WorkspacePusher
	d.installWorkspacePusher = func(p bdgateway.WorkspacePusher) { installed = append(installed, p) }

	if !d.startWorkspaceReconcile() {
		t.Fatal("startWorkspaceReconcile() = false with a gateway and a push URL named, want true")
	}
	if len(installed) != 1 {
		t.Fatalf("installs = %d, want 1", len(installed))
	}
	gp, ok := installed[0].(bdgateway.GatewayPusher)
	if !ok {
		t.Fatalf("installed pusher = %T, want bdgateway.GatewayPusher", installed[0])
	}
	if _, err := gp.Push(context.Background(), writeProbeTown(t)); err != nil {
		t.Fatalf("Push() through the installed pusher: %v", err)
	}
	if err := gp.Probe(context.Background()); err != nil {
		t.Fatalf("Probe() through the installed pusher: %v", err)
	}
	reqs := gw.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %v, want the push and the probe", reqs)
	}
	if reqs[0].method != http.MethodPut {
		t.Errorf("first request = %s %s, want the push PUT", reqs[0].method, reqs[0].url)
	}
	if reqs[1].method != http.MethodGet {
		t.Errorf("second request = %s %s, want the probe GET", reqs[1].method, reqs[1].url)
	}
	if !strings.HasPrefix(reqs[0].url, pushURL+"/") {
		t.Errorf("the push went to %s, want the push service %s", reqs[0].url, pushURL)
	}
	if !strings.HasPrefix(reqs[1].url, url+"/") {
		t.Errorf("the probe went to %s, want the gateway %s", reqs[1].url, url)
	}
}

// TestWorkspaceReconcileRecordsTheLastRun: a push the gateway accepts records the
// patrol's last run at the daemon clock's time; a refused push and a town with no
// gateway URL record nothing.
func TestWorkspaceReconcileRecordsTheLastRun(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		env        map[string]string
		fail       func(call int) error
		wantRecord bool
	}{
		{name: "a push the gateway accepts is recorded", env: gatewayEnv(), wantRecord: true},
		{name: "a push the gateway refuses is not recorded", env: gatewayEnv(), fail: func(int) error { return errors.New("refused") }},
		{name: "a town with no gateway URL records nothing", env: map[string]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := newFixedClock()
			pusher := &fakeWorkspacePusher{calls: make(chan int, 10), fail: tt.fail}
			d := newWorkspaceDaemon(t, tt.env, clk, pusher, &lockedBuffer{}, nil)

			if d.startWorkspaceReconcile() {
				awaitPush(t, pusher.calls)
				// The loop arms its tick after recording the push, so the wait for the
				// tick means the record is written.
				advanceToTick(t, clk, 0)
			}
			runs, err := ReadPatrolLastRuns(d.config.TownRoot)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("ReadPatrolLastRuns: %v", err)
			}
			at, ok := runs["workspace_reconcile"]
			if ok != tt.wantRecord {
				t.Fatalf("workspace_reconcile recorded = %v, want %v: %v", ok, tt.wantRecord, runs)
			}
			if ok && !at.Equal(clk.Now()) {
				t.Errorf("last run = %v, want the daemon clock's %v", at, clk.Now())
			}
		})
	}
}

// TestPatrolGuardWorkspaceReconcile: a panicking push is recovered, counted as failed, and the next tick pushes again and stores (gt-twnt2c).
func TestPatrolGuardWorkspaceReconcile(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clk := newFixedClock()
		pusher := &fakeWorkspacePusher{calls: make(chan int, 10), onCall: func(call int) {
			if call == 1 {
				panic("push boom")
			}
		}}
		logs := &lockedBuffer{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel() // Not newWorkspaceDaemon: the loop must end inside the bubble.
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(logs, "", 0), ctx: ctx, clock: clk, getenv: func(key string) string { return gatewayEnv()[key] }, workspacePusher: pusher}
		failed := func() int {
			d.workspaceDrift.push.mu.Lock()
			defer d.workspaceDrift.push.mu.Unlock()
			return d.workspaceDrift.push.failures
		}
		d.startWorkspaceReconcile()
		synctest.Wait()
		if recs := d.heartbeatPanics.since(time.Time{}); len(recs) != 1 || recs[0].step != "patrol:workspace_reconcile" || recs[0].value != "push boom" {
			t.Fatalf("heartbeat panics = %+v, want one patrol:workspace_reconcile record for the push panic", recs)
		}
		if failed() != 1 || !strings.Contains(logs.String(), "was not updated") {
			t.Fatalf("failed pushes = %d, log = %q, want one failed push counted and logged", failed(), logs.String())
		}
		clk.Advance(config.DefaultWorkspaceReconcileInterval)
		synctest.Wait()
		if pusher.n != 2 {
			t.Fatalf("push calls = %d, want 2: the second tick pushes again", pusher.n)
		}
		if failed() != 0 {
			t.Fatalf("failed pushes after the next tick = %d, want 0: the next push did not store", failed())
		}
	})
}

// panicProbeGateway panics on its first request and refuses every later one.
type panicProbeGateway struct{ calls int }

func (g *panicProbeGateway) Do(*http.Request) (*http.Response, error) {
	g.calls++
	if g.calls == 1 {
		panic("probe boom")
	}
	return nil, errors.New("connection refused")
}

// TestPatrolGuardWorkspaceReconcileProbe: a panicking probe is recovered as a
// failure that is not a no-answer: the probe-down line is logged once, the probe
// does not count toward the probe-fails push, and the probe timer re-arms (gt-twnt2c).
func TestPatrolGuardWorkspaceReconcileProbe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		token := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(token, []byte("s3cret\n"), 0o600); err != nil {
			t.Fatalf("writing the token file: %v", err)
		}
		env := gatewayEnv()
		env[bdgateway.WorkspaceTokenEnv] = token
		clk := newDriftSpyClock() // counts timers: a push adds a tick timer
		logs := &lockedBuffer{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel() // Not newWorkspaceDaemon: the loop must end inside the bubble.
		gw := &panicProbeGateway{}
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(logs, "", 0), ctx: ctx, clock: clk, getenv: func(key string) string { return env[key] }, workspaceHTTP: gw}
		d.installWorkspacePusher = func(bdgateway.WorkspacePusher) {} // keeps the process-wide pusher unset
		down := "the bd gateway did not answer the workspace probe; probing again every " + workspaceProbeInterval.String() + ": workspace probe panicked"
		d.startWorkspaceReconcile()
		synctest.Wait()
		clk.Advance(workspaceProbeInterval)
		synctest.Wait()
		if recs := d.heartbeatPanics.since(time.Time{}); len(recs) != 1 || recs[0].step != "patrol:workspace_reconcile" || recs[0].value != "probe boom" {
			t.Fatalf("heartbeat panics = %+v, want one patrol:workspace_reconcile record for the probe panic", recs)
		}
		if n := strings.Count(logs.String(), down); n != 1 || clk.timers.Load() != 3 {
			t.Fatalf("probe-down lines = %d, timers = %d, want 1 and 3: the probe timer re-arms", n, clk.timers.Load())
		}
		// Past the absent floor, so a counted panic would push and add a tick timer (5, not 4).
		clk.Advance(workspaceAbsentFloor)
		synctest.Wait()
		if n := strings.Count(logs.String(), down); n != 1 || gw.calls != 2 || clk.timers.Load() != 4 {
			t.Fatalf("second probe: calls = %d, probe-down lines = %d, timers = %d, want 2, 1 and 4", gw.calls, n, clk.timers.Load())
		}
	})
}
