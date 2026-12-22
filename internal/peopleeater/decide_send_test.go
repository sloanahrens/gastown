package peopleeater

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// sendTestKey is the operator key the send tests carry. No output may contain it.
const sendTestKey = "operator-key-0123456789abcdef"

// errSendWrite is the error sendFailWriter returns for every write.
var errSendWrite = errors.New("write boom")

// sendFake is a DecideDeps whose Post records what SendDecision passes it and returns err.
type sendFake struct {
	err                    error
	calls                  int
	url, key, id, decision string
}

func (f *sendFake) deps() DecideDeps {
	return DecideDeps{Post: func(_ context.Context, baseURL, key, id, decision string) error {
		f.calls++
		f.url, f.key, f.id, f.decision = baseURL, key, id, decision
		return f.err
	}}
}

// sendFailWriter fails every write.
type sendFailWriter struct{}

func (sendFailWriter) Write([]byte) (int, error) { return 0, errSendWrite }

// sendPrepared returns the decision for decision as PrepareDecision would hand it to SendDecision.
func sendPrepared(decision string) Prepared {
	return Prepared{
		Args: DecideArgs{URL: decideTestURL, KeyFile: decideTestKeyFile, Decision: decision, ID: decideTestID},
		Key:  sendTestKey,
	}
}

// runSend runs SendDecision for decision with post returning err, and returns the fake and output.
func runSend(decision string, err error) (f *sendFake, exit int, out, errw string) {
	f = &sendFake{err: err}
	var ob, eb bytes.Buffer
	exit = SendDecision(context.Background(), sendPrepared(decision), &ob, &eb, f.deps())
	return f, exit, ob.String(), eb.String()
}

func TestSendDecisionPostsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ decision, want string }{
		{"approved", decideTestID + " approved\n"},
		{"rejected", decideTestID + " rejected\n"},
	} {
		t.Run(tc.decision, func(t *testing.T) {
			t.Parallel()
			f, exit, out, errw := runSend(tc.decision, nil)
			if f.calls != 1 {
				t.Errorf("Post called %d times; want 1", f.calls)
			}
			if f.url != decideTestURL || f.key != sendTestKey || f.id != decideTestID || f.decision != tc.decision {
				t.Errorf("Post got url %q, key match %t, id %q, decision %q; want url %q, key match true, id %q, decision %q",
					f.url, f.key == sendTestKey, f.id, f.decision, decideTestURL, decideTestID, tc.decision)
			}
			if exit != 0 || out != tc.want || errw != "" {
				t.Errorf("SendDecision = %d, out %q, errw %q; want 0, out %q, errw empty", exit, out, errw, tc.want)
			}
		})
	}
}

func TestSendDecisionNamesFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"settled", fmt.Errorf("%w: HTTP 409", ErrSettled), "gt-pe-decide: proposal " + decideTestID + " is no longer held\n"},
		{"refused key", fmt.Errorf("%w: HTTP 403", ErrUnauthorized), "gt-pe-decide: the operator key was refused\n"},
		{"other", errors.New("dial tcp: connection refused"), "gt-pe-decide: post failed: dial tcp: connection refused\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, exit, out, errw := runSend("approved", tc.err)
			if f.calls != 1 {
				t.Errorf("Post called %d times; want 1", f.calls)
			}
			if exit != 1 || out != "" || errw != tc.want {
				t.Errorf("SendDecision = %d, out %q, errw %q; want 1, out empty, errw %q", exit, out, errw, tc.want)
			}
		})
	}
}

func TestSendDecisionNeverPrintsKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		decision string
		err      error
	}{
		{"approved", "approved", nil},
		{"rejected", "rejected", nil},
		{"settled", "approved", ErrSettled},
		{"refused key", "rejected", ErrUnauthorized},
		{"other", "approved", errors.New("boom")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, out, errw := runSend(tc.decision, tc.err)
			if strings.Contains(out, sendTestKey) || strings.Contains(errw, sendTestKey) {
				t.Errorf("output holds the operator key: out %q, errw %q", out, errw)
			}
		})
	}
}

func TestSendDecisionNamesFailedWrite(t *testing.T) {
	t.Parallel()
	f := &sendFake{}
	var eb bytes.Buffer
	exit := SendDecision(context.Background(), sendPrepared("approved"), sendFailWriter{}, &eb, f.deps())
	want := "gt-pe-decide: decision posted, but writing the result failed: write boom\n"
	if f.calls != 1 || exit != 1 || eb.String() != want {
		t.Errorf("Post calls %d, SendDecision = %d, errw %q; want 1 call, exit 1, errw %q", f.calls, exit, eb.String(), want)
	}
}
