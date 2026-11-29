package daemon

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// The waits on the trim Job and the log reads a failed Job's last line comes
// from, as the fixture's kubectl seam names them.
const (
	cacheTrimFailWaitCompleteVerb = "wait --for=condition=complete job/" + cacheTrimJob + " -n " + cacheTrimNamespace + " --timeout=1200s"
	cacheTrimFailWaitFailedVerb   = "wait --for=condition=failed job/" + cacheTrimJob + " -n " + cacheTrimNamespace + " --timeout=1200s"
	cacheTrimFailWaitTrimLogVerb  = "logs job/" + cacheTrimJob + " -n " + cacheTrimNamespace + " -c trim --tail=1"
	cacheTrimFailWaitPlanLogVerb  = "logs job/" + cacheTrimJob + " -n " + cacheTrimNamespace + " -c plan --tail=5"
)

// heldLeg is a kubectl call the fixture holds, as a wait on a condition the Job
// never reaches does. started closes when the call begins and ended when it
// returns; stuck is set when the hold ran to the hang guard, which is how a
// wait that wrongly waits on this leg shows: as a failure, not as a hang.
type heldLeg struct {
	started <-chan struct{}
	ended   <-chan struct{}
	stuck   *atomic.Bool
}

// await fails the test if the held call never began within the hang guard or
// if the wait under test sat on it until the guard ended it. A caller that
// abandons the wait leaves the leg running, so a returned wait checks ended
// in its own test.
func (h heldLeg) await(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), workspaceHangGuard)
	defer cancel()
	select {
	case <-h.started:
	case <-ctx.Done():
		t.Fatalf("the held leg never started within %s", workspaceHangGuard)
	}
	if h.stuck.Load() {
		t.Fatalf("the wait sat on the held leg for %s: it must end without it", workspaceHangGuard)
	}
}

// cacheTrimFailWaitHold makes the kubectl call for verb hang until the command's
// context is canceled, the test ends or the hang guard does. The call runs under
// the context the cacheTrimCtxSeen seam hands over, so a canceled wait leg ends
// the hold as a killed kubectl would, and a wait that runs both legs to their
// return does not hang on this one. stuck is set only when the guard's timer
// fired.
func cacheTrimFailWaitHold(t *testing.T, f *cacheTrimFixture, verb string) heldLeg {
	t.Helper()
	started := make(chan struct{})
	ended := make(chan struct{})
	release := make(chan struct{})
	var once, endOnce sync.Once
	stuck := &atomic.Bool{}
	t.Cleanup(func() { close(release) })
	seen := f.d.cacheTrimCtxSeen
	var mu sync.Mutex
	var callCtx context.Context
	f.d.cacheTrimCtxSeen = func(ctx context.Context, v string) {
		if seen != nil {
			seen(ctx, v)
		}
		if v == verb {
			mu.Lock()
			callCtx = ctx
			mu.Unlock()
		}
	}
	answer := f.d.execCmd
	f.d.execCmd = func(cmd *exec.Cmd) ([]byte, []byte, error) {
		if len(cmd.Args) > 1 && cacheTrimVerb(cmd.Args[1:]) == verb {
			once.Do(func() { close(started) })
			defer endOnce.Do(func() { close(ended) })
			mu.Lock()
			ctx := callCtx
			mu.Unlock()
			if ctx == nil {
				ctx = context.Background()
			}
			guard, cancel := context.WithTimeout(ctx, workspaceHangGuard)
			defer cancel()
			select {
			case <-release:
			case <-ctx.Done():
			case <-guard.Done():
				// The guard also ends when the command's context ends; only its
				// own timer says the wait sat on a leg it should have ended.
				if guard.Err() == context.DeadlineExceeded {
					stuck.Store(true)
				}
			}
			return nil, []byte("error: timed out waiting for the condition\n"), &cliExitError{code: 1}
		}
		return answer(cmd)
	}
	return heldLeg{started: started, ended: ended, stuck: stuck}
}

// TestCacheTrimFailWaitReturnsWhenTheJobFails pins that a Job whose failed
// condition answers at once ends the wait at once, with the failed error naming
// the trim container's last log line. The complete wait is held the whole time,
// as it is for a Job that never completes, so the wait returning shows it did
// not wait on the bound.
func TestCacheTrimFailWaitReturnsWhenTheJobFails(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimFailWaitFailedVerb: {},
		cacheTrimFailWaitTrimLogVerb: {
			stdout: "removing 3 files\ncould not remove /claim/x: permission denied\n",
		},
	})
	held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitCompleteVerb)
	finished, err := f.d.cacheTrimWaitJob(context.Background(), "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
	if finished || err == nil {
		t.Fatalf("cacheTrimWaitJob = %v, %v; want the failed error", finished, err)
	}
	want := "the trim Job " + cacheTrimJob + " failed: could not remove /claim/x: permission denied"
	if err.Error() != want {
		t.Errorf("error = %q; want %q", err, want)
	}
	if _, ok := f.indexOf(cacheTrimFailWaitFailedVerb); !ok {
		t.Errorf("the failed wait did not run: calls %v", f.verbs())
	}
	if _, ok := f.indexOf(cacheTrimFailWaitPlanLogVerb); ok {
		t.Errorf("the plan container was read though the trim container had a line: calls %v", f.verbs())
	}
	held.await(t)
}

// TestCacheTrimFailWaitNamesOneCutLine pins the shape of the failed error's
// line: at most cacheTrimFailLineLimit characters, and no line at all when
// neither container's log can be read or holds one.
func TestCacheTrimFailWaitNamesOneCutLine(t *testing.T) {
	t.Parallel()
	unreadable := cliReply{stderr: "Error from server: pod is not found\n", code: 1}
	failed := "the trim Job " + cacheTrimJob + " failed"
	for _, tc := range []struct {
		name       string
		trim, plan cliReply
		want       string
	}{
		{"a long line is cut", cliReply{stdout: strings.Repeat("x", 250) + "\n"}, unreadable, failed + ": " + strings.Repeat("x", cacheTrimFailLineLimit)},
		{"neither log holds a line", cliReply{stdout: "\n"}, cliReply{stdout: ""}, failed + "; its logs hold no line"},
		{"neither log can be read", unreadable, unreadable, failed + "; its logs hold no line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimFailWaitFailedVerb:  {},
				cacheTrimFailWaitTrimLogVerb: tc.trim,
				cacheTrimFailWaitPlanLogVerb: tc.plan,
			})
			held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitCompleteVerb)
			finished, err := f.d.cacheTrimWaitJob(context.Background(), "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
			if finished || err == nil {
				t.Fatalf("cacheTrimWaitJob = %v, %v; want the failed error", finished, err)
			}
			if err.Error() != tc.want {
				t.Errorf("error = %q; want %q", err, tc.want)
			}
			held.await(t)
		})
	}
}

// TestCacheTrimFailWaitCutsTheLineByCharacters pins that the cut the failed
// error's line takes counts characters, not bytes: a line of 250 three-byte
// characters is cut to cacheTrimFailLineLimit of them, 600 bytes of valid
// UTF-8. A cut by bytes would spend the limit on 200 bytes and end inside a
// character.
func TestCacheTrimFailWaitCutsTheLineByCharacters(t *testing.T) {
	t.Parallel()
	const snowman = "☃" // three bytes each
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimFailWaitFailedVerb:  {},
		cacheTrimFailWaitTrimLogVerb: {stdout: strings.Repeat(snowman, 250) + "\n"},
	})
	held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitCompleteVerb)
	finished, err := f.d.cacheTrimWaitJob(context.Background(), "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
	if finished || err == nil {
		t.Fatalf("cacheTrimWaitJob = %v, %v; want the failed error", finished, err)
	}
	held.await(t)
	prefix := "the trim Job " + cacheTrimJob + " failed: "
	line, named := strings.CutPrefix(err.Error(), prefix)
	if !named {
		t.Fatalf("error = %q; want it to name the line after %q", err, prefix)
	}
	if !utf8.ValidString(line) {
		t.Errorf("the error's line is not valid UTF-8; want whole characters")
	}
	if got, want := len(line), 3*cacheTrimFailLineLimit; got != want {
		t.Errorf("the error's line is %d bytes; want %d", got, want)
	}
	if got := strings.Count(line, snowman); got != cacheTrimFailLineLimit {
		t.Errorf("the error's line holds %d characters; want %d", got, cacheTrimFailLineLimit)
	}
}

// TestCacheTrimFailWaitMakesTheLinePrintable pins that the failed error's line
// is printable text: the container's own output can hold an escape sequence or
// a carriage return, and each control character in it becomes a space, so the
// line reaches the daemon's log and the park's summary as one line of printable
// text.
func TestCacheTrimFailWaitMakesTheLinePrintable(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimFailWaitFailedVerb: {},
		cacheTrimFailWaitTrimLogVerb: {
			stdout: "removing 3 files\n\x1b[31mcould not remove /claim/x\r\x7f: permission denied\x1b[0m\n",
		},
	})
	held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitCompleteVerb)
	finished, err := f.d.cacheTrimWaitJob(context.Background(), "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
	if finished || err == nil {
		t.Fatalf("cacheTrimWaitJob = %v, %v; want the failed error", finished, err)
	}
	want := "the trim Job " + cacheTrimJob + " failed:  [31mcould not remove /claim/x  : permission denied [0m"
	if err.Error() != want {
		t.Errorf("error = %q; want %q", err, want)
	}
	for _, r := range err.Error() {
		if r < 0x20 || r == 0x7f {
			t.Errorf("the error holds control character %U; want printable text only", r)
		}
	}
	held.await(t)
}

// TestCacheTrimFailWaitReadsThePlanLogAndStillCompletes pins the two outcomes
// the wait's two legs can reach. A Job whose plan init container failed has no
// trim log, so the failed error names the plan container's last line. A Job
// that completes returns true, and the failed wait it leaves running is not
// read.
func TestCacheTrimFailWaitReadsThePlanLogAndStillCompletes(t *testing.T) {
	t.Parallel()
	t.Run("the plan init container failed", func(t *testing.T) {
		f := newCacheTrimFixture(t, "", map[string]cliReply{
			cacheTrimFailWaitFailedVerb: {},
			cacheTrimFailWaitTrimLogVerb: {
				stderr: "Error from server: container \"trim\" is waiting to start: PodInitializing\n",
				code:   1,
			},
			cacheTrimFailWaitPlanLogVerb: {stdout: "the claim list is unreadable\n"},
		})
		held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitCompleteVerb)
		finished, err := f.d.cacheTrimWaitJob(context.Background(), "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
		if finished || err == nil {
			t.Fatalf("cacheTrimWaitJob = %v, %v; want the failed error", finished, err)
		}
		want := "the trim Job " + cacheTrimJob + " failed: the claim list is unreadable"
		if err.Error() != want {
			t.Errorf("error = %q; want %q", err, want)
		}
		held.await(t)
	})
	t.Run("the Job completes", func(t *testing.T) {
		f := newCacheTrimFixture(t, "", map[string]cliReply{
			cacheTrimFailWaitCompleteVerb: {},
		})
		held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitFailedVerb)
		finished, err := f.d.cacheTrimWaitJob(context.Background(), "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
		if !finished || err != nil {
			t.Errorf("cacheTrimWaitJob = %v, %v; want finished with no error", finished, err)
		}
		if _, ok := f.indexOf(cacheTrimFailWaitTrimLogVerb); ok {
			t.Errorf("a completed Job's trim log was read: calls %v", f.verbs())
		}
		held.await(t)
	})
}

// cacheTrimFailWaitAnswerAfter holds the answer to verb until started closes, so
// the verb answers only once the other leg's call has begun. The complete wait
// then always has its context recorded before the failed wait's answer lands.
func cacheTrimFailWaitAnswerAfter(f *cacheTrimFixture, verb string, started <-chan struct{}) {
	answer := f.d.execCmd
	f.d.execCmd = func(cmd *exec.Cmd) ([]byte, []byte, error) {
		if len(cmd.Args) > 1 && cacheTrimVerb(cmd.Args[1:]) == verb {
			ctx, cancel := context.WithTimeout(context.Background(), workspaceHangGuard)
			defer cancel()
			select {
			case <-started:
			case <-ctx.Done():
			}
		}
		return answer(cmd)
	}
}

// cacheTrimFailWaitCtxs records the context each kubectl call runs under. A wait
// leg runs on a context derived from the parent; a log read runs on the parent
// itself. completeLiveAtLog is set at the first log read: whether the complete
// wait's context was still live then. errsAtCall holds, per call in call order,
// the context's Err at the moment the seam handed it over, before the call ran.
// legs[0] is the complete wait, because the test answers the failed wait only
// once the complete call has begun.
type cacheTrimFailWaitCtxs struct {
	parent            context.Context
	mu                sync.Mutex
	legs              []context.Context
	errsAtCall        []error
	logReads          int
	completeLiveAtLog bool
}

func (c *cacheTrimFailWaitCtxs) record(ctx context.Context, _ string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.errsAtCall = append(c.errsAtCall, ctx.Err())
	if ctx != c.parent {
		c.legs = append(c.legs, ctx)
		return
	}
	if c.logReads == 0 && len(c.legs) > 0 {
		c.completeLiveAtLog = c.legs[0].Err() == nil
	}
	c.logReads++
}

// cacheTrimFailWaitRecordCtxs hands the fixture's seam to a recorder for parent.
func cacheTrimFailWaitRecordCtxs(f *cacheTrimFixture, parent context.Context) *cacheTrimFailWaitCtxs {
	c := &cacheTrimFailWaitCtxs{parent: parent}
	f.d.cacheTrimCtxSeen = c.record
	return c
}

// TestCacheTrimFailWaitCancelsTheCompleteLegWhenTheJobFails pins that a Job whose
// failed condition answers cancels the complete wait it leaves held before it
// reads the log, and that both wait legs are canceled once the wait returns.
func TestCacheTrimFailWaitCancelsTheCompleteLegWhenTheJobFails(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimFailWaitFailedVerb:  {},
		cacheTrimFailWaitTrimLogVerb: {stdout: "could not remove /claim/x: permission denied\n"},
	})
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	ctxs := cacheTrimFailWaitRecordCtxs(f, parent)
	held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitCompleteVerb)
	cacheTrimFailWaitAnswerAfter(f, cacheTrimFailWaitFailedVerb, held.started)
	finished, err := f.d.cacheTrimWaitJob(parent, "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
	if finished || err == nil {
		t.Fatalf("cacheTrimWaitJob = %v, %v; want the failed error", finished, err)
	}
	held.await(t)
	ctxs.mu.Lock()
	defer ctxs.mu.Unlock()
	if ctxs.logReads == 0 {
		t.Fatalf("no log read ran: calls %v", f.verbs())
	}
	if len(ctxs.legs) != 2 {
		t.Fatalf("the pass ran %d wait legs on derived contexts; want the complete and the failed wait", len(ctxs.legs))
	}
	if ctxs.completeLiveAtLog {
		t.Errorf("the complete wait was live when the log was read; want it canceled before the read")
	}
	for i, leg := range ctxs.legs {
		if leg.Err() == nil {
			t.Errorf("wait leg %d is live once the wait returned; want it canceled", i)
		}
	}
}

// TestCacheTrimFailWaitReadsTheLogOnALiveContext pins that every cluster call
// the failed Job's wait makes, and so its log read, runs on a context that is
// live at the moment of the call. The wait cancels its two legs as soon as the
// failed condition answers and reads the log after that; a read handed a leg
// would see a canceled context. The fixture's kubectl ignores its context, so
// only the Err sampled when each call is made shows it.
func TestCacheTrimFailWaitReadsTheLogOnALiveContext(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimFailWaitFailedVerb:  {},
		cacheTrimFailWaitTrimLogVerb: {stdout: "could not remove /claim/x: permission denied\n"},
	})
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	ctxs := cacheTrimFailWaitRecordCtxs(f, parent)
	held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitCompleteVerb)
	cacheTrimFailWaitAnswerAfter(f, cacheTrimFailWaitFailedVerb, held.started)
	finished, err := f.d.cacheTrimWaitJob(parent, "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
	if finished || err == nil {
		t.Fatalf("cacheTrimWaitJob = %v, %v; want the failed error", finished, err)
	}
	held.await(t)
	if _, ok := f.indexOf(cacheTrimFailWaitTrimLogVerb); !ok {
		t.Fatalf("the failed Job's log was not read: calls %v", f.verbs())
	}
	ctxs.mu.Lock()
	defer ctxs.mu.Unlock()
	if len(ctxs.errsAtCall) == 0 {
		t.Fatalf("the seam saw no cluster call")
	}
	for i, errAtCall := range ctxs.errsAtCall {
		if errAtCall != nil {
			t.Errorf("cluster call %d was made on a context that had already ended (%v); want a live context", i, errAtCall)
		}
	}
	if ctxs.logReads == 0 {
		t.Errorf("no call ran on the parent context; the log read must not run on a canceled leg")
	}
}

// TestCacheTrimFailWaitCancelsTheFailedLegWhenTheJobCompletes pins that a Job
// whose complete condition answers cancels the failed wait it leaves held.
func TestCacheTrimFailWaitCancelsTheFailedLegWhenTheJobCompletes(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimFailWaitCompleteVerb: {},
	})
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	ctxs := cacheTrimFailWaitRecordCtxs(f, parent)
	held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitFailedVerb)
	finished, err := f.d.cacheTrimWaitJob(parent, "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
	if !finished || err != nil {
		t.Fatalf("cacheTrimWaitJob = %v, %v; want finished with no error", finished, err)
	}
	held.await(t)
	ctxs.mu.Lock()
	defer ctxs.mu.Unlock()
	if len(ctxs.legs) != 2 {
		t.Fatalf("the pass ran %d wait legs on derived contexts; want the complete and the failed wait", len(ctxs.legs))
	}
	for i, leg := range ctxs.legs {
		if leg.Err() == nil {
			t.Errorf("wait leg %d is live once the wait returned; want it canceled", i)
		}
	}
}

// TestCacheTrimWaitEndsItsHeldLegBeforeItReturns pins that the wait does not
// return while one of its legs is still inside its call: the sweep saw that
// straggler answer after the pass returned, and the next pass counted one more
// cluster call than the first made (gt-q37vlc). The held leg ends on the
// canceled wait context, so a wait that returns first leaves ended open.
func TestCacheTrimWaitEndsItsHeldLegBeforeItReturns(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimFailWaitCompleteVerb: {},
	})
	held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitFailedVerb)
	// The complete leg answers only once the failed leg has begun, so the held
	// call is running when the decision is made whatever the scheduler does.
	cacheTrimFailWaitAnswerAfter(f, cacheTrimFailWaitCompleteVerb, held.started)
	finished, err := f.d.cacheTrimWaitJob(context.Background(), "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
	if !finished || err != nil {
		t.Fatalf("cacheTrimWaitJob = %v, %v; want finished with no error", finished, err)
	}
	select {
	case <-held.ended:
	default:
		t.Fatal("the held leg was still running when the wait returned; want both legs ended first")
	}
}

// cacheTrimDeadlineJobJSON is the Job status the wait's failure line reads,
// built from the Job's spec deadline in seconds (0 names none), its failed
// count, and the reason of its Failed condition ("" for no condition).
func cacheTrimDeadlineJobJSON(deadlineSeconds, failed int, reason string) string {
	spec := ""
	if deadlineSeconds > 0 {
		spec = `"spec":{"activeDeadlineSeconds":` + strconv.Itoa(deadlineSeconds) + `},`
	}
	status := `"status":{"failed":` + strconv.Itoa(failed) + `}`
	if reason != "" {
		status = `"status":{"failed":` + strconv.Itoa(failed) + `,` +
			`"conditions":[{"type":"Failed","status":"True","reason":"` + reason + `"}]}`
	}
	return `{` + spec + status + `}`
}

// TestCacheTrimWaitFailureNamesTheDeadline pins that a Job Kubernetes failed for
// passing its activeDeadlineSeconds says so in the line the wait logs, naming
// the deadline the Job carried: the two trim routes carry different ones, and a
// line that says only "the Job failed" hides that the Job was cut off rather
// than failing on its own. A Job that failed for another reason keeps the
// plain line.
func TestCacheTrimWaitFailureNamesTheDeadline(t *testing.T) {
	t.Parallel()
	const (
		failed  = "the Job failed"
		jobRead = "get job " + cacheTrimJob + " -n " + cacheTrimNamespace + " -o json"
	)
	for _, tc := range []struct {
		name string
		job  string
		want string
	}{
		{
			"the shard route's deadline",
			cacheTrimDeadlineJobJSON(600, 1, "DeadlineExceeded"),
			failed + ": it passed its activeDeadlineSeconds of 10m0s",
		},
		{
			"the claim route's longer deadline",
			cacheTrimDeadlineJobJSON(1800, 1, "DeadlineExceeded"),
			failed + ": it passed its activeDeadlineSeconds of 30m0s",
		},
		{
			// A deadline failure sets the failed count beside the condition;
			// the condition's reason is what names the deadline, so the count
			// must not end the read first.
			"a failed count beside the condition",
			cacheTrimDeadlineJobJSON(600, 2, "DeadlineExceeded"),
			failed + ": it passed its activeDeadlineSeconds of 10m0s",
		},
		{
			"a spec that names no deadline",
			cacheTrimDeadlineJobJSON(0, 1, "DeadlineExceeded"),
			failed + ": it passed its activeDeadlineSeconds",
		},
		{
			// Kubernetes bounds the field far below this. Read as a duration,
			// this value overflows to under a second, and a spec that names no
			// value a duration holds must not reach the line as one.
			"a deadline beyond a duration's range",
			`{"spec":{"activeDeadlineSeconds":18446744074},` +
				`"status":{"failed":1,"conditions":[{"type":"Failed","status":"True","reason":"DeadlineExceeded"}]}}`,
			failed + ": it passed its activeDeadlineSeconds",
		},
		{
			"a Job that failed for another reason",
			cacheTrimDeadlineJobJSON(600, 1, "BackoffLimitExceeded"),
			failed,
		},
		{
			"a failed count with no condition",
			cacheTrimDeadlineJobJSON(600, 1, ""),
			failed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimFailWaitCompleteVerb: {stderr: "error: timed out waiting for the condition\n", code: 1},
				cacheTrimFailWaitFailedVerb:   {stderr: "error: timed out waiting for the condition\n", code: 1},
				jobRead:                       {stdout: tc.job},
			})
			finished, err := f.d.cacheTrimWaitJob(context.Background(), "/kubeconfig", cacheTrimNamespace, cacheTrimJob, cacheTrimClaimWaitTimeout)
			if finished || err != nil {
				t.Fatalf("cacheTrimWaitJob = %v, %v; want the pass to carry on", finished, err)
			}
			want := "cache trim " + cacheTrimJob + ": " + tc.want + "; the trim is left for the next run"
			if logged := f.log.String(); !strings.Contains(logged, want) {
				t.Errorf("the log = %q; want it to hold %q", logged, want)
			}
		})
	}
}

// TestCacheTrimNothingRemovableLineOrder pins the plan container log line the
// failed Job's error names when its two streams fill the log in the order that
// used to lose the verdict: the refusal printed before the plan line is still
// the verdict, so an under-cap claim is recorded ok and left unparked, while a
// plan log with no refusal line names its last line and parks the claim, as
// does one that cannot be read, which names no line.
func TestCacheTrimNothingRemovableLineOrder(t *testing.T) {
	t.Parallel()
	const (
		planLine = "plan files=2583027 total_bytes=10736849839 planned_bytes=0"
		refusal  = "trim-list-write: the claim at /cache is under its 10737418240-byte cap: nothing to trim"
		tail     = "the claim could not be listed"
	)
	unreadable := cliReply{stderr: "Error from server: pod is not found\n", code: 1}
	for _, tc := range []struct {
		name, outcome, named string
		plan                 cliReply
		ok                   bool
	}{
		{"the refusal printed before the plan line", cacheTrimRunOK, "", cliReply{stdout: refusal + "\n" + planLine + "\n"}, true},
		{"no refusal line names the last line", cacheTrimRunFailed,
			"the trim Job " + cacheTrimJob + " failed: " + tail, cliReply{stdout: "reading the claim\n" + tail + "\n"}, false},
		{"an unreadable plan log names no line", cacheTrimRunFailed,
			"the trim Job " + cacheTrimJob + " failed; its logs hold no line", unreadable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimFailWaitFailedVerb:  {},
				cacheTrimFailWaitTrimLogVerb: {stdout: "\n"},
				cacheTrimFailWaitPlanLogVerb: tc.plan,
			})
			held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitCompleteVerb)
			if ok := viaJob(t, f, true, map[string]string{}); ok != tc.ok {
				t.Errorf("the pass = %v, want %v; log: %s", ok, tc.ok, f.log.String())
			}
			held.await(t)
			if parked := f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName); parked != !tc.ok {
				t.Errorf("parked = %v, want %v; log: %s", parked, !tc.ok, f.log.String())
			}
			if runs := f.jobRuns(t); len(runs) != 1 || runs[0].Outcome != tc.outcome {
				t.Errorf("the ledger holds %+v, want one run with outcome %q", runs, tc.outcome)
			}
			if tc.named != "" && !strings.Contains(f.log.String(), tc.named) {
				t.Errorf("the log lacks %q; log: %s", tc.named, f.log.String())
			}
		})
	}
}
