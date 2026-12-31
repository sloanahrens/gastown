package bdgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The gateway's HTTP surface, the one the design's "The gateway protocol"
// section names: POST /v1/exec runs one bd call, /healthz and /readyz answer
// health, PUT /v1/workspace takes the workspace tree, GET /v1/stats the
// counters and GET /v1/calls the call log's recent entries. The command in
// cmd/bdgw builds a Gateway from the pieces and serves it; exec mode reuses the
// same policy, executor and call log without HTTP.
const (
	execPath      = "/v1/exec"
	healthPath    = "/healthz"
	readyPath     = "/readyz"
	workspacePath = "/v1/workspace"
	statsPath     = "/v1/stats"
	callsPath     = "/v1/calls"
)

// The refusal codes a JSON refusal carries. The forwarder shows them to the
// caller, so they are stable names, not sentences.
const (
	codeUnauthorized       = "unauthorized"
	codeRefusalsSuppressed = "refusals_suppressed"
	codeForbidden          = "forbidden"
	codeSQLNotReadOnly     = "sql-not-read-only"
	codeSQLNotCataloged    = "sql-not-cataloged"
	codeBadRequest         = "bad_request"
	codeStdinTooLarge      = "stdin_too_large"
	codeTooManyCalls       = "too_many_calls"
	codeUnavailable        = "unavailable"
	codeMethod             = "method_not_allowed"
	codeNotFound           = "not_found"
	codeInternal           = "gateway_failed"
)

const (
	// readTimeoutCap is the design's maximum for a read verb.
	readTimeoutCap = 30 * time.Second
	// writeTimeoutCap is the maximum for a write or admin verb.
	writeTimeoutCap = 60 * time.Second
	// largeReadTimeoutCap is the maximum for the two reads that grow with a
	// rig: list and ready on a large rig take longer than a show.
	largeReadTimeoutCap = 120 * time.Second
	// doltProbeTimeout bounds the Dolt check /readyz makes: a dial that has not
	// answered inside it is Dolt not reachable for this readiness check.
	doltProbeTimeout = 2 * time.Second
	// doltUnreachableMessage is what /readyz answers when the probe fails. It is
	// fixed: the probe's error names the endpoint's host and port, which the
	// readiness body does not carry.
	doltUnreachableMessage = "bdgateway: dolt is not reachable"
	// statusClientClosed is nginx's 499: the caller ended the request before
	// the gateway answered. It is only sent when the executor refused before
	// starting bd because the request was already over; nobody reads it.
	statusClientClosed = 499
)

// CallRunner runs one authorized bd call. *Executor is the production one; a
// test injects a stand-in, so it can return each refusal or hold a call in
// flight without a process starting.
type CallRunner interface {
	Exec(ctx context.Context, req Request, stdin io.Reader, frames io.Writer) error
}

// CapCounters reports the executor's concurrency-cap counters, which GET
// /v1/stats serves beside the call log's. *Executor is the production value; a
// test injects a fixed snapshot.
type CapCounters interface {
	CapStats() CapSnapshot
}

// GatewayOptions is what a Gateway is built from. Every field is required: a
// gateway missing one refuses to start rather than serving with the check it
// stands for silently off.
type GatewayOptions struct {
	// Auth loads and checks the token directory.
	Auth *Authenticator
	// Policy is the loaded verbs file.
	Policy *Policy
	// Workspaces is the workspace tree PUT /v1/workspace swaps.
	Workspaces *WorkspaceStore
	// Log records one line per bd call that ran.
	Log *CallLog
	// CallsDir is the directory GET /v1/calls merges: the shared log root that
	// holds every pod's directory under --log-per-pod. Empty means the log's own
	// directory, which is the whole log when the gateway is not per pod.
	CallsDir string
	// Runner runs the calls. The production value is New's *Executor.
	Runner CallRunner
	// Caps reports the concurrency-cap counters the calls run under. The
	// production value is the same *Executor as Runner.
	Caps CapCounters
	// DoltProbe reports whether Dolt answers at the endpoint the calls run
	// against. Ready does not cover it: every file can be loaded while Dolt is
	// still starting after a reboot, and then each call fails. serveReady calls
	// it; Ready and the push routes never do. Nil means no check.
	DoltProbe func(context.Context) error
	// Reserved is the set of actor names only an operator token may speak as.
	// Nil reserves nothing.
	Reserved *ReservedActors
}

// Gateway is the HTTP handler: it authenticates a request, applies the policy,
// runs the call through Runner, logs it, and answers health, the workspace and
// the counters. It refuses new calls once BeginShutdown is called and lets the
// ones already running finish.
type Gateway struct {
	auth       *Authenticator
	policy     *Policy
	workspaces *WorkspaceStore
	log        *CallLog
	callsDir   string
	runner     CallRunner
	caps       CapCounters
	doltProbe  func(context.Context) error
	// heldEditLogf records a failed held-bead read, the fail-open lines of the
	// held-edit check. NewGateway sets it to standard error.
	heldEditLogf func(format string, args ...any)
	// Reserved is set once, by NewGateway from GatewayOptions.Reserved; nothing
	// assigns it after construction. Nil reserves nothing.
	Reserved *ReservedActors
	closing  atomic.Bool
	// preAuth bounds the refusal lines a request that has not authenticated writes.
	preAuth refusalWindow
}

// NewGateway builds a Gateway. A missing piece is refused by name: an unwired
// dependency is not a pass, and the refusal names it so the operator fixes the
// wiring instead of watching every call fail.
func NewGateway(opts GatewayOptions) (*Gateway, error) {
	for _, f := range []struct {
		name  string
		empty bool
	}{
		{"authenticator", opts.Auth == nil},
		{"policy", opts.Policy == nil},
		{"workspace store", opts.Workspaces == nil},
		{"call log", opts.Log == nil},
		{"call runner", opts.Runner == nil},
		{"cap counters", opts.Caps == nil},
	} {
		if f.empty {
			return nil, fmt.Errorf("%w: no %s", ErrUnconfigured, f.name)
		}
	}
	callsDir := opts.CallsDir
	if callsDir == "" {
		callsDir = opts.Log.Dir()
	}
	return &Gateway{
		auth:       opts.Auth,
		policy:     opts.Policy,
		workspaces: opts.Workspaces,
		log:        opts.Log,
		callsDir:   callsDir,
		runner:     opts.Runner,
		caps:       opts.Caps,
		doltProbe:  opts.DoltProbe,
		heldEditLogf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, format+"\n", args...)
		},
		Reserved: opts.Reserved,
	}, nil
}

// BeginShutdown refuses every call that has not started yet. A call already in
// Exec keeps its slot and finishes; the caller of BeginShutdown waits for the
// HTTP server's drain to see them return.
func (g *Gateway) BeginShutdown() { g.closing.Store(true) }

// Ready reports the first reason the gateway cannot serve a call. The token
// table and the verbs file are loaded before a Gateway is built, since a failed
// load stops the process, so the state that changes while it serves is the
// workspace: a fresh volume has none until the first push, and readiness is
// false until then. A dependency that is missing entirely is still a reason, so
// a Gateway built without one never reports ready. The bd binary is not probed:
// readiness never starts bd, so a missing binary surfaces on the first call.
func (g *Gateway) Ready() error {
	switch {
	case g.auth == nil:
		return errors.New("bdgateway: no token loader is configured")
	case !g.auth.Loaded():
		return errors.New("bdgateway: no token table is loaded")
	case g.policy == nil:
		return errors.New("bdgateway: no verbs file is loaded")
	case g.workspaces == nil || !g.workspaces.Loaded():
		return errors.New("bdgateway: no workspace is loaded")
	}
	return nil
}

// ServeHTTP routes one request. Every response, refusal included, carries the
// live workspace hash, which the forwarder and the doctor compare with the
// files they believe current.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g.workspaces != nil {
		g.workspaces.AddWorkspaceHeader(w.Header())
	}
	switch r.URL.Path {
	case healthPath:
		g.serveHealth(w, r)
	case readyPath:
		g.serveReady(w, r)
	case execPath:
		g.serveExec(w, r)
	case workspacePath:
		g.serveWorkspace(w, r)
	case statsPath:
		g.serveStats(w, r)
	case callsPath:
		g.serveCalls(w, r)
	default:
		refuse(w, http.StatusNotFound, codeNotFound, "no such endpoint")
	}
}

// serveHealth answers 200 whenever the process is serving. It takes no token:
// a health check that needed one would be the readiness check.
func (g *Gateway) serveHealth(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	// The status is already sent; a body that cannot be written is the caller
	// having gone, which needs no second answer.
	_, _ = io.WriteString(w, "ok\n")
}

// serveReady answers 200 only when the gateway can serve a call: a read-class
// token authenticates, the token table, the verbs file and a workspace are
// loaded, no shutdown is under way, and Dolt answers when a probe is wired.
func (g *Gateway) serveReady(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	ident, err := g.auth.Authenticate(r.Header.Get("Authorization"))
	if err != nil {
		refuseAuth(w, err)
		return
	}
	if err := ident.Require(ClassRead); err != nil {
		refuse(w, http.StatusForbidden, codeForbidden, err.Error())
		return
	}
	if g.closing.Load() {
		refuse(w, http.StatusServiceUnavailable, codeUnavailable, "the gateway is shutting down")
		return
	}
	if err := g.Ready(); err != nil {
		refuse(w, http.StatusServiceUnavailable, codeUnavailable, err.Error())
		return
	}
	// The Dolt check runs last, and only for readiness: a gateway whose files
	// are loaded but whose Dolt is still starting would otherwise answer ready
	// and then fail every call.
	if g.doltProbe != nil {
		ctx, cancel := context.WithTimeout(r.Context(), doltProbeTimeout)
		defer cancel()
		if err := doltProbeWithin(ctx, g.doltProbe); err != nil {
			refuse(w, http.StatusServiceUnavailable, codeUnavailable, doltUnreachableMessage)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// doltProbeWithin returns within ctx's deadline even when the probe's dial
// ignores the context: the probe answers on its own goroutine, and whichever of
// that answer and ctx's end comes first is the readiness result. A dial that
// never returns parks its goroutine; the readiness answer no longer waits on it.
func doltProbeWithin(ctx context.Context, probe func(context.Context) error) error {
	done := make(chan error, 1)
	go func() { done <- probe(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CallActor is the acting agent a call log line names: the last non-empty
// --actor in argv, else BEADS_ACTOR, else BD_ACTOR, else nothing.
//
// bd ranks the flag above the environment, so the log does too: a call that
// names its actor with the flag is logged under that name. The flag
// and the env both come from the caller, so the line bounds the value. Both call
// log sites — the HTTP handler and bdgw exec — read it here, so they cannot
// disagree about which name wins.
func CallActor(env map[string]string, argv []string) string {
	if actor := flagActor(argv); actor != "" {
		return actor
	}
	if actor := env["BEADS_ACTOR"]; actor != "" {
		return actor
	}
	return env["BD_ACTOR"]
}

// reservedNames is every actor name a call could resolve in bd: each non-empty
// --actor value in argv, then BEADS_ACTOR and BD_ACTOR, then the author a call
// writes a comment as: each non-empty --author value, and on comments add each
// non-empty -a value, its short form. It also reads each non-empty --event-actor
// value, the entity an event is recorded as caused by. The reserved check reads
// all of them rather than CallActor's one pick, since the name bd acts or writes
// as may come from any of them. -a is no author outside comments add, where it
// names an assignee.
func reservedNames(env map[string]string, argv []string) []string {
	names := append(flagActors(argv), env["BEADS_ACTOR"], env["BD_ACTOR"])
	names = append(names, flagValues(argv, "--author")...)
	names = append(names, flagValues(argv, "--event-actor")...)
	if commentsAdd(argv) {
		names = append(names, flagValues(argv, "-a")...)
	}
	return names
}

// commentsAdd reports whether argv's command path is comments add: its first two
// words before a bare "--" are comments then add. A value-taking root flag such as
// --actor takes the word after it, so that word is not read as a command word.
func commentsAdd(argv []string) bool {
	var words []string
	for i := 0; i < len(argv) && len(words) < 2; i++ {
		arg := argv[i]
		if arg == "--" {
			break
		}
		if arg == "" || arg == "-" {
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			words = append(words, arg)
			continue
		}
		if kind, known, attached := rootFlag(arg); known && kind == flagValue && !attached {
			i++
		}
	}
	return len(words) == 2 && words[0] == "comments" && words[1] == "add"
}

// flagActor is the last non-empty --actor value in argv before a bare "--", in
// either spelling. A --actor with no word after it, or an empty value, names
// nothing.
func flagActor(argv []string) string {
	actors := flagActors(argv)
	if len(actors) == 0 {
		return ""
	}
	return actors[len(actors)-1]
}

// flagActors is every non-empty --actor value in argv before a bare "--", in
// either spelling and in order. A --actor with no word after it, or an empty
// value, names nothing.
func flagActors(argv []string) []string {
	return flagValues(argv, "--actor")
}

// flagValues is every non-empty value of the flags named in names that argv holds
// before a bare "--", in order. A flag takes its value as the next word or after
// "="; a short flag such as -a also takes it attached (-aNAME). A flag with no
// word after it, or an empty value, names nothing.
func flagValues(argv []string, names ...string) []string {
	var values []string
	add := func(value string) {
		if value != "" {
			values = append(values, value)
		}
	}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			break
		}
		if slices.Contains(names, arg) {
			if i+1 < len(argv) {
				i++
				add(argv[i])
			}
			continue
		}
		for _, name := range names {
			if value, ok := attachedValue(arg, name); ok {
				add(value)
				break
			}
		}
	}
	return values
}

// attachedValue reads arg as the flag name with its value attached: name=value in
// either spelling, and for a short flag nameValue. It reports false when arg is
// not that spelling, the bare name included.
func attachedValue(arg, name string) (string, bool) {
	if value, ok := strings.CutPrefix(arg, name+"="); ok {
		return value, true
	}
	if len(name) == 2 && name[0] == '-' && name[1] != '-' {
		if value, ok := strings.CutPrefix(arg, name); ok && value != "" {
			return value, true
		}
	}
	return "", false
}

// reservedRefused reports whether a token of class may not run this call: it
// names a reserved actor in any source reservedNames reads.
func (g *Gateway) reservedRefused(class TokenClass, env map[string]string, argv []string) bool {
	for _, name := range reservedNames(env, argv) {
		if g.Reserved.Check(class, name) != nil {
			return true
		}
	}
	return false
}

// provenName is the identity a token proves, as the call log names it: the class
// and the caller its token file name carries, joined by a dot.
func provenName(ident Identity) string {
	return string(ident.Class) + "." + ident.Caller
}

// CallWrite reports whether a call of verb may change beads: every class but a
// read does.
func CallWrite(verb Verb) bool {
	return verb.Class != ClassRead
}

// actorlessWrite reports whether a call is a write that names no actor: CallWrite
// marks the verb a write, its root word is neither "sql" nor "sample", and
// CallActor reads no actor from env or argv. It reads its arguments only and
// changes nothing. serveExec calls it to refuse a write that names no actor.
func actorlessWrite(verb Verb, env map[string]string, argv []string) bool {
	if !CallWrite(verb) || CallActor(env, argv) != "" {
		return false
	}
	root, _, _ := strings.Cut(verb.Name(), " ")
	return root != sqlVerb && root != "sample"
}

// actorlessWriteMessage is the refusal for a write that names no actor. It names
// the two ways to set one and quotes no value from the call.
const actorlessWriteMessage = "a write must name its actor: set BD_ACTOR or pass --actor"

// serveExec is POST /v1/exec: authenticate, apply the policy, run the call and
// stream its frames. The HTTP status is decided before anything is written: a
// refusal the executor makes before it starts bd is still an HTTP status, and
// the 200 goes out with the first frame.
func (g *Gateway) serveExec(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	start := time.Now()
	caller := r.Header.Get("X-Gt-Caller")
	if g.closing.Load() {
		g.refuseLogged(w, true, CallRecord{Caller: caller}, start, http.StatusServiceUnavailable, codeUnavailable, "the gateway is shutting down")
		return
	}
	req, stdin, err := ReadRequest(r.Body)
	if err != nil {
		g.refuseLogged(w, true, CallRecord{Caller: caller}, start, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}
	origin := r.Header.Get("X-Gt-Origin")
	ident, err := g.auth.Authenticate(r.Header.Get("Authorization"))
	if err != nil {
		// A 401 is a refusal and gets its line. Any other status is a failure inside
		// the gateway: refuseAuth answers it 500, and it writes no refusal line.
		if HTTPStatus(err) != http.StatusUnauthorized {
			refuseAuth(w, err)
			return
		}
		g.refuseLogged(w, true, CallRecord{Caller: caller, Origin: origin, Argv: req.Argv}, start, http.StatusUnauthorized, codeUnauthorized, err.Error())
		return
	}
	verb, err := g.policy.Authorize(ident.Class, req.Argv)
	if err != nil {
		g.refuseLogged(w, false, CallRecord{Class: string(ident.Class), Caller: caller, Origin: origin, Proven: provenName(ident), Actor: CallActor(req.Env, req.Argv), Argv: req.Argv}, start, http.StatusForbidden, authorizeRefusalCode(err), err.Error())
		return
	}
	actor := CallActor(req.Env, req.Argv)
	// The check's error names the actor, and the list is the operator's, so the
	// answer and the line carry the fixed text and only the refusal is used.
	if g.reservedRefused(ident.Class, req.Env, req.Argv) {
		g.refuseLogged(w, false, CallRecord{Class: string(ident.Class), Caller: caller, Origin: origin, Proven: provenName(ident), Actor: actor, Argv: req.Argv, Write: CallWrite(verb)}, start, http.StatusForbidden, codeForbidden, "actor is reserved to the operator")
		return
	}
	// A write that names no actor would be recorded as unknown, so it is refused
	// before bd runs and before the held-edit check's reads.
	if actorlessWrite(verb, req.Env, req.Argv) {
		g.refuseLogged(w, false, CallRecord{Class: string(ident.Class), Caller: caller, Origin: origin, Proven: provenName(ident), Actor: actor, Argv: req.Argv, Write: true}, start, http.StatusForbidden, codeForbidden, actorlessWriteMessage)
		return
	}
	// The held-edit check reads the bead through the gateway's runner, so it runs
	// after the reserved check and before bd does. Its failed reads are logged.
	if message := heldEditCheck(verb.Name(), req.Argv, ident.Class, actor, g.heldBeadReader(r.Context(), req), g.heldEditLogf); message != "" {
		g.refuseLogged(w, false, CallRecord{Class: string(ident.Class), Caller: caller, Origin: origin, Proven: provenName(ident), Actor: actor, Argv: req.Argv, Write: true}, start, http.StatusForbidden, codeForbidden, message)
		return
	}
	req.TimeoutMS = CapTimeout(req.TimeoutMS, verb)

	write := CallWrite(verb)

	frames := &httpFrames{w: w}
	if err := g.runner.Exec(r.Context(), req, stdin, frames); !frames.Started() {
		status, code, message := execRefusal(err)
		rec := CallRecord{
			Class:    string(ident.Class),
			Caller:   r.Header.Get("X-Gt-Caller"),
			Origin:   origin,
			Proven:   provenName(ident),
			Actor:    actor,
			Argv:     req.Argv,
			Write:    write,
			ExitCode: ExitRefused,
			Duration: time.Since(start),
			CPUMS:    frames.Result().CPUMS,
			Error:    internalDetail(err),
		}
		rec.StdoutBytes = frames.Result().StdoutBytes
		rec.MaxRSSKB = frames.Result().MaxRSSKB
		switch status {
		case http.StatusInternalServerError:
			// The caller reads the fixed message; the operator reads the cause in the
			// call log, which counts this refusal as the gateway's failed call.
			g.log.Log(rec)
		case http.StatusTooManyRequests:
			// A call refused at the concurrency cap is one the gateway never served,
			// so its line moves none of the call, error and verb counters GET
			// /v1/stats serves; the executor counts it as too_many_calls there. The
			// record costs the one line the log makes of it (its scan and marshal),
			// and the queue never blocks: a full buffer drops the line and counts it,
			// so the refusal is not delayed by the log.
			rec.Refusal = codeTooManyCalls
			g.log.LogUncounted(rec)
		}
		refuse(w, status, code, message)
		return
	}
	// A call that started is answered by its own frames: the executor writes the
	// error frame and the exit frame that pairs with any ending it caused, so
	// nothing is left for this handler to say to the caller.
	status, seen := frames.ExitStatus()
	if !seen {
		// The stream began but no exit frame reached the caller: it stopped
		// reading, and the executor's ending is the reason. Count it as the
		// gateway's failed call rather than a status bd chose.
		status = ExitRefused
	}
	rec := CallRecord{
		Class:    string(ident.Class),
		Caller:   r.Header.Get("X-Gt-Caller"),
		Origin:   origin,
		Proven:   provenName(ident),
		Actor:    actor,
		Argv:     req.Argv,
		Write:    write,
		ExitCode: status,
		Duration: time.Since(start),
		CPUMS:    frames.Result().CPUMS,
		Conflict: frames.Conflict(),
	}
	rec.StdoutBytes = frames.Result().StdoutBytes
	rec.MaxRSSKB = frames.Result().MaxRSSKB
	if !seen {
		// Say in the log that the reply was lost, so a reader does not take the
		// ExitRefused status for a cause bd reported. It is set before
		// SetStderrError so bd's stderr cannot replace the fixed text.
		rec.Error = lostExitFrameError
	}
	rec.SetStderrError(frames.StderrHead())
	g.log.Log(rec)
}

// serveWorkspace is PUT /v1/workspace. Only a class that may write may push:
// the workspace is what every call's BEADS_DIR resolves under, so a read token
// changing it would let a reader aim a writer's calls.
func (g *Gateway) serveWorkspace(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPut) {
		return
	}
	if g.closing.Load() {
		refuse(w, http.StatusServiceUnavailable, codeUnavailable, "the gateway is shutting down")
		return
	}
	ident, err := g.auth.Authenticate(r.Header.Get("Authorization"))
	if err != nil {
		refuseAuth(w, err)
		return
	}
	if err := ident.Require(ClassWrite); err != nil {
		refuse(w, http.StatusForbidden, codeForbidden, err.Error())
		return
	}
	g.workspaces.ServeHTTP(w, r)
}

// statsBody is GET /v1/stats's answer. Both parts are embedded, so the log's
// counters keep their names and values and the executor's three are added
// beside them.
type statsBody struct {
	Stats
	CapSnapshot
}

// serveStats is GET /v1/stats: the counters the call log and the executor keep.
func (g *Gateway) serveStats(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	ident, err := g.auth.Authenticate(r.Header.Get("Authorization"))
	if err != nil {
		refuseAuth(w, err)
		return
	}
	if err := ident.Require(ClassRead); err != nil {
		refuse(w, http.StatusForbidden, codeForbidden, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, statsBody{Stats: g.log.Stats(), CapSnapshot: g.caps.CapStats()})
}

// The bounds GET /v1/calls applies to its limit. A caller's window is refused
// rather than clamped when it is out of bounds, so a dashboard never shows
// fewer entries than it asked for and believes it saw them all.
const (
	// defaultCallsLimit is how many entries one request returns when it names
	// no limit.
	defaultCallsLimit = 200
	// maxCallsLimit is the most entries one request may ask for.
	maxCallsLimit = 500
	// maxNewestCallsLimit is the most entries one newest=true request may ask for.
	maxNewestCallsLimit = 5000
	// callsLogUnreadableMessage is what GET /v1/calls answers when the log
	// exists but cannot be read. It is fixed: the read error names the log's
	// host path, which the caller does not carry. The operator reads the cause
	// in the gateway's call log instead.
	callsLogUnreadableMessage = "the gateway could not read its call log"
	// callsLogReadFailurePrefix introduces the cause GET /v1/calls records for
	// a log it could not read; fsMsg drops the filesystem error's path.
	callsLogReadFailurePrefix = "reading the call log: "
)

// callsBody is GET /v1/calls's answer: the entries ReadCalls returned and the
// log's dropped counter, so a dashboard can tell a quiet window from a log that
// lost lines.
type callsBody struct {
	Calls   []CallEntry `json:"calls"`
	Dropped uint64      `json:"dropped"`
	// Newest is true only when newest=true was asked, so a client can tell a
	// gateway that honored the parameter from one that ignored it.
	Newest bool `json:"newest,omitempty"`
	// Matched is true only when match was asked and applied, so a client can tell
	// a gateway that honored the parameter from one that ignored it.
	Matched bool `json:"matched,omitempty"`
}

// serveCalls is GET /v1/calls: the recent entries the call log holds, which
// the dashboard's activity pane follows.
func (g *Gateway) serveCalls(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	ident, err := g.auth.Authenticate(r.Header.Get("Authorization"))
	if err != nil {
		refuseAuth(w, err)
		return
	}
	if err := ident.Require(ClassRead); err != nil {
		refuse(w, http.StatusForbidden, codeForbidden, err.Error())
		return
	}
	since, limit, newest, match, err := callsQuery(r.URL.Query())
	if err != nil {
		refuse(w, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}
	calls, err := ReadMatchingCalls(g.callsDir, since, limit, newest, match)
	if err != nil {
		// The caller reads the fixed message; the operator reads the cause in
		// the call log, uncounted because no bd call ran. fsMsg drops the host
		// path: GET /v1/calls serves this same log.
		g.log.LogUncounted(CallRecord{ExitCode: ExitRefused, Error: callsLogReadFailurePrefix + fsMsg(err)})
		refuse(w, http.StatusInternalServerError, codeInternal, callsLogUnreadableMessage)
		return
	}
	writeJSON(w, http.StatusOK, callsBody{Calls: calls, Dropped: g.log.Stats().Dropped, Newest: newest, Matched: match != nil})
}

// callsQuery reads GET /v1/calls's since, limit, newest and match. An absent since
// is the zero time, which every stamped entry follows; an absent limit is
// defaultCallsLimit. newest is only "true" or absent, raising the cap to 5000.
// match is a Go regexp each entry's JSON line must match, or nil when absent; a
// regexp that does not compile is refused.
func callsQuery(q url.Values) (time.Time, int, bool, *regexp.Regexp, error) {
	var since time.Time
	if s := q.Get("since"); s != "" {
		parsed, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return time.Time{}, 0, false, nil, errors.New("since is not an RFC3339 time")
		}
		since = parsed
	}
	newest := q.Get("newest") == "true"
	if q.Has("newest") && !newest {
		return time.Time{}, 0, false, nil, errors.New("newest must be true or absent")
	}
	limit := defaultCallsLimit
	maxLimit := maxCallsLimit
	if newest {
		maxLimit = maxNewestCallsLimit
	}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxLimit {
			return time.Time{}, 0, false, nil, fmt.Errorf("limit is not a whole number from 1 to %d", maxLimit)
		}
		limit = n
	}
	var match *regexp.Regexp
	if s := q.Get("match"); s != "" {
		re, err := regexp.Compile(s)
		if err != nil {
			return time.Time{}, 0, false, nil, fmt.Errorf("match is not a Go regexp: %w", err)
		}
		match = re
	}
	return since, limit, newest, match, nil
}

// requireMethod answers 405 when the request's method is not want, and reports
// whether the handler should go on.
func requireMethod(w http.ResponseWriter, r *http.Request, want string) bool {
	if r.Method == want {
		return true
	}
	w.Header().Set("Allow", want)
	refuse(w, http.StatusMethodNotAllowed, codeMethod, "this endpoint takes "+want)
	return false
}

// refuseAuth answers an authentication refusal with the status HTTPStatus maps
// it to: 401 for no or unknown token, 500 for a failure this package does not
// know, never a 200.
func refuseAuth(w http.ResponseWriter, err error) {
	status := HTTPStatus(err)
	code := codeUnauthorized
	if status != http.StatusUnauthorized {
		code = codeInternal
	}
	refuse(w, status, code, err.Error())
}

// authorizeRefusalCode is the refusal code of a policy refusal. The two sql
// refusals carry codes of their own, so the call log tells a statement that is
// not read-only from one outside the catalog; every other refusal is forbidden.
func authorizeRefusalCode(err error) string {
	switch {
	case errors.Is(err, ErrSQLNotReadOnly):
		return codeSQLNotReadOnly
	case errors.Is(err, ErrSQLNotCataloged):
		return codeSQLNotCataloged
	default:
		return codeForbidden
	}
}

// refuseLogged answers a refusal the gateway makes before bd runs. A pre-auth
// refusal (preAuth) is bounded per window: its line is written for the first few
// and only counted for the rest, and the refusal that finds the window turned
// writes one line first naming how many the last window dropped; the 403, which
// follows authentication, is always written. The line keeps no request text.
func (g *Gateway) refuseLogged(w http.ResponseWriter, preAuth bool, rec CallRecord, start time.Time, status int, code, message string) {
	rec.ExitCode = ExitRefused
	rec.Duration = time.Since(start)
	rec.Refusal = code
	write, suppressed := true, uint64(0)
	if preAuth {
		write, suppressed = g.preAuth.take()
	}
	if suppressed > 0 {
		g.log.LogUncounted(CallRecord{ExitCode: ExitRefused, Refusal: codeRefusalsSuppressed, Error: fmt.Sprintf("%d pre-auth refusal lines were not written in the last window", suppressed)})
	}
	if write {
		g.log.Log(rec)
	} else {
		g.log.CountOnly(rec)
	}
	refuse(w, status, code, message)
}

// refuse answers with a JSON error body. The status line goes out with the
// headers, so an encode failure after it has no second answer to give.
func refuse(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, ErrorPayload{Code: code, Message: message})
}

// writeJSON answers with a JSON body. The status line goes out with the
// headers, so an encode failure after it has no second answer to give.
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// ExitRefused is the exit status of a call the gateway refused or could not
// finish: the HTTP handler records it for a stream that never sent an exit frame,
// and cmd/bdgw's exec returns it for a call refused before bd started.
const ExitRefused = 125

// lostExitFrameError is the call log's error for a call that started but whose
// exit frame never reached the caller. The text is fixed: the gateway does not
// know why the caller stopped reading or how far the call got, and it says so
// rather than leaving the ExitRefused line with no cause.
const lostExitFrameError = "the exit frame did not reach the caller: it stopped reading; the call may have run to its end, check before repeating"

// internalFailureMessage is what a caller reads for a failure inside the gateway.
const internalFailureMessage = "the gateway failed the call"

// noFrameMessage is the detail of a runner that returned without a frame or an
// error: the caller reads it and the call log keeps it.
const noFrameMessage = "the call returned without a frame"

// internalDetail is the cause the call log keeps for an internal failure: the
// error's text, or the no-frame cause when the runner returned no error.
func internalDetail(err error) string {
	if err == nil {
		return noFrameMessage
	}
	return err.Error()
}

// execRefusal maps a refusal the executor made before it started bd to the HTTP
// status the design lists. An error this function does not know is a 500, never
// a 200: a run that did not start must not read as one that did.
func execRefusal(err error) (status int, code, message string) {
	switch {
	case err == nil:
		// Started and returned no error without a frame cannot happen: every
		// path that starts bd writes an exit frame. A nil here is a runner that
		// broke that contract, and it is not read as success.
		return http.StatusInternalServerError, codeInternal, noFrameMessage
	case errors.Is(err, ErrStdinTooLarge):
		return http.StatusRequestEntityTooLarge, codeStdinTooLarge, err.Error()
	case errors.Is(err, ErrTooManyCalls):
		return http.StatusTooManyRequests, codeTooManyCalls, err.Error()
	case errors.Is(err, ErrBadRig), errors.Is(err, ErrCwdOutsideWorkspace), errors.Is(err, ErrNoWorkspace),
		errors.Is(err, ErrBadTimeout), errors.Is(err, ErrEnvNotAllowed):
		return http.StatusBadRequest, codeBadRequest, err.Error()
	case errors.Is(err, ErrClientGone):
		return statusClientClosed, codeUnavailable, err.Error()
	case errors.Is(err, ErrUnconfigured):
		// The gateway's own configuration is not the caller's to read: the detail
		// names host paths and the bd binary, so it stays inside the gateway.
		return http.StatusInternalServerError, codeInternal, internalFailureMessage
	default:
		// An unknown failure may carry anything the executor or the host wrote, so
		// the caller gets the fixed message and never the error text.
		return http.StatusInternalServerError, codeInternal, internalFailureMessage
	}
}

const (
	// conflictScanLimit bounds the stderr bytes one call is scanned for a
	// conflict; a call that writes more is not scanned further.
	conflictScanLimit = 64 << 10
	// conflictTailBytes is how much of the stderr already scanned the scan
	// carries into the next frame, so a phrase split across frames is found
	// however short the frames are. It is the length of the longer phrase
	// ("serialization failure") minus one: enough for all but that phrase's
	// last byte to arrive in earlier frames.
	conflictTailBytes = 20
)

// conflictMarkers are the two phrases bd writes to stderr when Dolt rolled the
// transaction back (MySQL Error 1213, SQLSTATE 40001, or the serialization
// failure beside it). They are matched case-insensitively, so they are stored
// lower-cased.
var conflictMarkers = [][]byte{
	[]byte("error 1213"),
	[]byte("serialization failure"),
}

// httpFrames forwards the executor's frames to an HTTP response. It reads each
// frame the executor writes (WriteFrame writes a whole frame in one Write) so it
// knows whether the stream began and what exit status it carried. The 200 and
// the workspace header go out with the first frame, which is what keeps a
// pre-start refusal an HTTP status. It also scans the stderr frames for a lost
// Dolt transaction, keeping only whether one appeared and the rolling tail a
// phrase split across frames is found with. The executor keeps the bounded
// start of stderr beside that scan, so a failed call's log line can name bd's
// error; the frames themselves pass through unchanged.
type httpFrames struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	started bool
	status  int
	exited  bool

	conflict      bool
	stderrScanned int                     // stderr payload bytes scanned so far
	tail          [conflictTailBytes]byte // last bytes of the stderr scanned so far
	tailLen       int
	window        []byte // reused scan buffer holding tail + frame

	// headMu guards stderrHead apart from mu: a pump blocked writing to a
	// client that stopped reading holds mu, and SetStderrHead must not wait on
	// it when the call ends.
	headMu     sync.Mutex
	stderrHead string

	// resultMu guards result apart from mu for the same reason as headMu: the
	// executor sets it after a pump may hold mu on a client that stopped reading.
	resultMu sync.Mutex
	result   ExecResult
}

// Write forwards one frame. A frame it cannot read is returned as a write
// failure, so the executor kills bd and ends the call rather than streaming
// bytes this gateway does not understand.
func (f *httpFrames) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	frame, err := ReadFrame(bytes.NewReader(p))
	if err != nil {
		return 0, err
	}
	if frame.Kind == FrameStderr {
		f.noteStderr(frame.Payload)
	}
	if !f.started {
		f.w.WriteHeader(http.StatusOK)
		f.started = true
	}
	n, err := f.w.Write(p)
	if err != nil {
		return n, err
	}
	if frame.Kind == FrameExit {
		if status, err := frame.ExitStatus(); err == nil {
			f.status, f.exited = status, true
		}
	}
	if flusher, ok := f.w.(http.Flusher); ok {
		flusher.Flush()
	}
	return len(p), nil
}

// noteStderr scans one stderr frame for a conflict, within the call's scan
// budget, together with the tail of all the stderr scanned before it. Only the
// boolean is kept between frames, plus the tail the next frame is searched with.
func (f *httpFrames) noteStderr(payload []byte) {
	if f.conflict || f.stderrScanned >= conflictScanLimit {
		return
	}
	if remaining := conflictScanLimit - f.stderrScanned; len(payload) > remaining {
		payload = payload[:remaining]
	}
	f.stderrScanned += len(payload)

	f.window = append(f.window[:0], f.tail[:f.tailLen]...)
	f.window = append(f.window, payload...)
	if containsConflict(f.window) {
		f.conflict = true
	}

	// Carry the end of what was scanned so far, so a phrase split across the
	// next frame boundary is still found when the next frame arrives.
	tailLen := len(f.window)
	if tailLen > conflictTailBytes {
		tailLen = conflictTailBytes
	}
	copy(f.tail[:], f.window[len(f.window)-tailLen:])
	f.tailLen = tailLen
}

// containsConflict reports whether b holds either conflict marker, folding
// ASCII case, without allocating.
func containsConflict(b []byte) bool {
	for i := 0; i < len(b); i++ {
		for _, marker := range conflictMarkers {
			if len(b)-i >= len(marker) && foldEqualASCII(b[i:i+len(marker)], marker) {
				return true
			}
		}
	}
	return false
}

// foldEqualASCII reports whether a equals the lower-case marker m once ASCII
// letters in a are folded to lower case.
func foldEqualASCII(a, m []byte) bool {
	for i := 0; i < len(m); i++ {
		c := a[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != m[i] {
			return false
		}
	}
	return true
}

// SetStderrHead takes the start of bd's stderr the executor kept for this
// call. It implements StderrHeadSink.
func (f *httpFrames) SetStderrHead(head string) {
	f.headMu.Lock()
	defer f.headMu.Unlock()
	f.stderrHead = head
}

// StderrHead returns the start of bd's stderr the executor kept, for the log
// line's error text.
func (f *httpFrames) StderrHead() string {
	f.headMu.Lock()
	defer f.headMu.Unlock()
	return f.stderrHead
}

// SetExecResult takes the executor's result for this call. It implements
// ExecResultSink.
func (f *httpFrames) SetExecResult(res ExecResult) {
	f.resultMu.Lock()
	defer f.resultMu.Unlock()
	f.result = res
}

// Result returns the executor's result for this call, for the log line's CPU
// figure. A runner that is not an Executor leaves it empty.
func (f *httpFrames) Result() ExecResult {
	f.resultMu.Lock()
	defer f.resultMu.Unlock()
	return f.result
}

// Conflict reports whether bd's stderr carried a Dolt commit conflict during
// this call.
func (f *httpFrames) Conflict() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conflict
}

// Started reports whether any frame reached the caller, which is whether bd
// started and the stream is a 200 rather than a refusal.
func (f *httpFrames) Started() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started
}

// ExitStatus returns the status the exit frame carried, if one did.
func (f *httpFrames) ExitStatus() (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, f.exited
}

// CapTimeout clamps a head's timeout_ms to the design's class maximum. A zero
// is left to the executor's default, and a negative one to its refusal, so this
// only narrows a limit the caller named. Both transports apply it, so a local
// bdgw exec call runs under the same class bounds as an HTTP one.
func CapTimeout(ms int, verb Verb) int {
	if ms <= 0 {
		return ms
	}
	limit := timeoutCap(verb).Milliseconds()
	if int64(ms) > limit {
		return int(limit)
	}
	return ms
}

// timeoutCap is the longest one verb may run: reads 30 s, with list and ready
// 120 s on a large rig, and writes and admin verbs 60 s (the design's class
// maximums).
func timeoutCap(verb Verb) time.Duration {
	if verb.Class != ClassRead {
		return writeTimeoutCap
	}
	switch verb.Name() {
	case "list", "ready":
		return largeReadTimeoutCap
	}
	return readTimeoutCap
}
