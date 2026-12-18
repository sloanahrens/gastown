package beads

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/util"
)

// bdCall is one bd subprocess: the argv after "bd", the working directory,
// the complete environment and optional stdin.
type bdCall struct {
	// bin is the bd binary to run; "" is the bd on PATH.
	bin  string
	dir  string
	env  []string // the whole environment; nil inherits the process's (plain calls only)
	args []string
	// stdin is piped to bd when non-nil.
	stdin []byte
	// plain marks a call built the way CommandWithEnv builds one: the
	// caller's environment as given, bd in the caller's process group.
	plain bool
	// group runs the call in its own process group (plain calls only).
	group bool
}

// bdRunFunc runs one bd call and returns its stdout and stderr. Every bd
// invocation a *Beads makes goes through one, including the --allow-stale
// capability probe, so the package's own tests can record and answer them
// without starting processes. Errors that carry an exit status implement
// interface{ ExitCode() int }, as *exec.ExitError does.
type bdRunFunc func(ctx context.Context, c bdCall) (stdout, stderr []byte, err error)

// runBDProcess is the real bdRunFunc: it runs c.bin, or bd from PATH.
func runBDProcess(ctx context.Context, c bdCall) ([]byte, []byte, error) {
	var stdout, stderr bytes.Buffer
	err := newBDProcess(ctx, c, &stdout, &stderr).Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// newBDProcess builds the subprocess for c: a plain call the way
// CommandWithEnv built one (newPlainBDCmd), any other the routed way
// (newBDCmd).
func newBDProcess(ctx context.Context, c bdCall, stdout, stderr *bytes.Buffer) *exec.Cmd {
	if c.plain {
		return newPlainBDCmd(ctx, c, stdout, stderr)
	}
	return newBDCmd(ctx, c.bin, c.dir, c.env, c.stdin, c.args, stdout, stderr)
}

// bdBinary is bin, or "bd" (resolved on PATH) when bin is "".
func bdBinary(bin string) string {
	if bin == "" {
		return "bd"
	}
	return bin
}

// newPlainBDCmd builds a plain call's bd subprocess the way CommandWithEnv
// builds one: c.bin (or bd from PATH) in c.dir with exactly c.env (nil
// inherits the process environment, with PWD set to the directory), in the
// caller's process group, nothing added.
func newPlainBDCmd(ctx context.Context, c bdCall, stdout, stderr *bytes.Buffer) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bdBinary(c.bin), c.args...) //nolint:gosec // G204: args are constructed internally
	cmd.Dir = c.dir
	cmd.Env = c.env
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	if c.group {
		util.SetProcessGroup(cmd)
	}
	return cmd
}

// runner returns the bd seam, falling back to the real bd for a Beads built
// without one. It is the single point every started subprocess passes through,
// so the call observer (WithCallObserver) is applied here: each call that
// reaches the seam is one bd call, and the two run paths — runPlainOut and
// the policy path's runBdOnce — share it.
func (b *Beads) runner() bdRunFunc {
	run := runBDProcess
	if b.exec != nil {
		run = b.exec
	}
	observe := b.observe
	if observe == nil {
		return run
	}
	return func(ctx context.Context, c bdCall) ([]byte, []byte, error) {
		observe()
		return run(ctx, c)
	}
}

// allowStaleArgs prepends --allow-stale to args when bd accepts it. The real
// bd is probed once per binary path (BdSupportsAllowStaleWithEnv); an
// injected runner is asked on every call, with the same probe argv, so a test
// decides the answer and never reaches the bd on PATH.
func (b *Beads) allowStaleArgs(env, args []string) []string {
	if b.exec == nil {
		if bdSupportsAllowStale(b.bin, env) {
			return append([]string{"--allow-stale"}, args...)
		}
		return args
	}
	ctx, cancel := context.WithTimeout(context.Background(), resolveBdAllowStaleProbeTimeout())
	defer cancel()
	stdout, stderr, err := b.exec(ctx, bdCall{bin: b.bin, dir: b.workDir, env: env, args: []string{"--allow-stale", "version"}})
	out := strings.TrimSpace(string(stdout) + string(stderr))
	if err == nil && out != "" && !strings.Contains(out, "unknown flag") {
		return append([]string{"--allow-stale"}, args...)
	}
	return args
}

// NewPlain returns a Beads that runs bd in dir with exactly env (nil
// inherits the process environment), the way CommandWithEnv builds a bd
// command. None of the routing policy New applies is added: no BEADS_DIR pin,
// no --allow-stale probe, no subprocess deadline, no retries, no prefix
// routing. It exists so callers that managed bd's environment themselves
// can move from raw argv onto typed methods without changing what bd sees.
func NewPlain(dir string, env []string, opts ...Option) *Beads {
	b := newBeads(applyOptions(beadsFields{workDir: dir, noRoute: true}, opts))
	b.plain = true
	b.plainEnv = env
	return b
}

// WithTimeout returns a copy of a plain wrapper whose bd calls are killed
// after d. It panics on a wrapper not built by NewPlain.
func (b *Beads) WithTimeout(d time.Duration) *Beads {
	if !b.plain {
		panic("beads: WithTimeout on a wrapper not built by NewPlain")
	}
	c := NewPlain(b.workDir, b.plainEnv, WithBin(b.bin), WithCallObserver(b.observe), WithTrackerOpener(b.trackerOpen))
	c.exec = b.exec
	c.plainTimeout = d
	c.plainGroup = b.plainGroup
	return c
}

// WithProcessGroup returns a copy of a plain wrapper whose bd calls run in
// their own process group, so a timeout kills bd and every process it started,
// not only bd. It panics on a wrapper not built by NewPlain.
func (b *Beads) WithProcessGroup() *Beads {
	if !b.plain {
		panic("beads: WithProcessGroup on a wrapper not built by NewPlain")
	}
	c := NewPlain(b.workDir, b.plainEnv, WithBin(b.bin), WithCallObserver(b.observe), WithTrackerOpener(b.trackerOpen))
	c.exec = b.exec
	c.plainTimeout = b.plainTimeout
	c.plainGroup = true
	return c
}

// CLIError is a failed bd call made by a plain wrapper (NewPlain). It keeps
// bd's output apart, because callers of the raw commands it replaces read
// stderr or combined output themselves.
type CLIError struct {
	Args   []string
	Stdout []byte
	Stderr []byte
	Err    error
}

func (e *CLIError) Error() string {
	if msg := strings.TrimSpace(string(e.Stderr)); msg != "" {
		return fmt.Sprintf("bd %s: %s", strings.Join(e.Args, " "), msg)
	}
	return fmt.Sprintf("bd %s: %v", strings.Join(e.Args, " "), e.Err)
}

// summarizedError is a failed bd call worded as the reason bd gave. It unwraps
// to the call's error, so errors.Is and errors.As reach the same chain.
type summarizedError struct {
	summary string
	err     error
}

func (e summarizedError) Error() string { return e.summary }

func (e summarizedError) Unwrap() error { return e.err }

// Summarize returns err worded as the reason bd gave for failing, so a message
// built from it names that reason rather than bd's permissions warning. An
// error holding no reason is returned as is, and so is any error that is not a
// failed bd call.
func Summarize(err error) error {
	var cliErr *CLIError
	var unavailable *unavailableError
	var reason string
	switch {
	case errors.As(err, &cliErr):
		reason = failureReason(cliErr.Stdout, cliErr.Stderr)
	case errors.As(err, &unavailable):
		reason = failureReason(unavailable.stdout, unavailable.stderr)
	}
	if reason == "" {
		return err
	}
	return summarizedError{summary: reason, err: err}
}

// failureReason is the reason bd gave for a failure: the message of the error
// envelope on stdout, else the last non-warning line of stderr, else the last
// non-warning line of stdout. bd prints a permissions warning on every run, so
// a failure whose only other text is that warning names no reason (gt-xnv94x).
func failureReason(stdout, stderr []byte) string {
	if msg := envelopeMessage(stdout); msg != "" {
		return msg
	}
	if msg := lastNonWarningLine(stderr); msg != "" {
		return msg
	}
	return lastNonWarningLine(stdout)
}

// envelopeMessage is the message of the JSON error object in out: the error
// envelope bd writes in machine mode ({"error": {"message": ...}}), or a flat
// object's top-level message. It is "" when out holds neither.
func envelopeMessage(out []byte) string {
	lines := strings.Split(string(out), "\n")
	for i, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(line), "{") {
			continue
		}
		var obj struct {
			Message string `json:"message"`
			Error   *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		// Decode reads the first JSON value and ignores any text after it.
		if err := json.NewDecoder(strings.NewReader(strings.Join(lines[i:], "\n"))).Decode(&obj); err != nil {
			continue
		}
		if obj.Error != nil && obj.Error.Message != "" {
			return obj.Error.Message
		}
		if obj.Message != "" {
			return obj.Message
		}
	}
	return ""
}

// lastNonWarningLine is the last line of out that is not a "Warning:" line or
// bare JSON punctuation, or "" when there is none.
func lastNonWarningLine(out []byte) string {
	lines := strings.Split(string(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "Warning:") || strings.Trim(line, "{}[],") == "" {
			continue
		}
		return line
	}
	return ""
}

// Output is bd's stdout followed by its stderr, trimmed: what the
// CombinedOutput of the raw command reported.
func (e *CLIError) Output() string {
	return strings.TrimSpace(string(e.Stdout) + string(e.Stderr))
}

// Unwrap exposes the process error, plus ErrNotInstalled when bd was not
// there to run, ErrNotFound when bd said the id does not exist
// (bdSaidNotFound) or ErrUnavailable for every other failure, as wrapError
// does for the policy path.
func (e *CLIError) Unwrap() []error {
	var execErr *exec.Error
	if errors.As(e.Err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound) {
		return []error{e.Err, ErrNotInstalled}
	}
	if bdSaidNotFound(exitCodeOf(e.Err), e.Stdout) {
		return []error{e.Err, ErrNotFound}
	}
	return []error{e.Err, ErrUnavailable}
}

// runPlain runs one bd call for a plain wrapper. A non-nil ctx is the call's
// parent, so a caller's own budget bounds it.
func (b *Beads) runPlain(ctx context.Context, stdin []byte, args []string) ([]byte, error) {
	stdout, stderr, err := b.runPlainOut(ctx, stdin, args)
	if err != nil && bdRejectedFlat(string(stderr)) {
		// run injects --flat into every "list --json", and a bd older than
		// v0.59 refuses it; retry once without the flag, as runBdOnce does for
		// the policy path.
		retried, _, retryErr := b.runPlainOut(ctx, stdin, stripFlatFlag(args))
		return retried, retryErr
	}
	return stdout, err
}

// runPlainOut is runPlain that keeps bd's stderr on success too, for a call
// whose answer bd writes there: machine mode keeps stdout for the JSON
// envelope.
func (b *Beads) runPlainOut(callCtx context.Context, stdin []byte, args []string) (stdout, stderr []byte, err error) {
	ctx, stopParent := callParent(callCtx, b.callCtx)
	defer stopParent()
	if b.plainTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, b.plainTimeout)
		defer cancel()
	}
	env := b.withActor(machineEnvForCall(b.workDir, b.plainEnv, args))
	// gt install initializes the town database through a plain wrapper, so the
	// new-database opt-in rides this path too (be-d4v).
	env = applyNewDatabaseOptIn(env, args)
	stdout, stderr, err = b.runner()(ctx, bdCall{bin: b.bin, dir: b.workDir, env: env, args: args, stdin: stdin, plain: true, group: b.plainGroup})
	if err != nil {
		return stdout, stderr, &CLIError{Args: args, Stdout: stdout, Stderr: stderr, Err: SubprocessFailureError(ctx, b.plainTimeout, err)}
	}
	return stdout, stderr, nil
}
