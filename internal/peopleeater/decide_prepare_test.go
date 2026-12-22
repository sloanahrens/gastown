package peopleeater

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// errPrepareWrite is the error prepareWriter returns for the write it fails.
var errPrepareWrite = errors.New("write boom")

// prepareFake is a DecideDeps that records what PrepareDecision asks of it. Each test builds its
// own, so no state is shared between parallel tests.
type prepareFake struct {
	key       string
	keyErr    error
	proposals []Proposal
	fetchErr  error

	keyPath  string
	fetchURL string
	fetchKey string
	keyReads int
	fetches  int
	posts    int
}

func (f *prepareFake) deps() DecideDeps {
	return DecideDeps{
		ReadKey: func(path string) (string, error) {
			f.keyReads++
			f.keyPath = path
			return f.key, f.keyErr
		},
		Fetch: func(_ context.Context, baseURL, key string) ([]Proposal, error) {
			f.fetches++
			f.fetchURL, f.fetchKey = baseURL, key
			return f.proposals, f.fetchErr
		},
		Post: func(context.Context, string, string, string, string) error {
			f.posts++
			return nil
		},
	}
}

// prepareWriter fails any write that contains text and writes every other one to buf.
type prepareWriter struct {
	buf  *bytes.Buffer
	text string
}

func (w prepareWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.text) {
		return 0, errPrepareWrite
	}
	return w.buf.Write(p)
}

// prepareHeld is the held proposal the decide command names in these tests.
func prepareHeld() Proposal {
	return Proposal{
		ID:           decideTestID,
		Kind:         "spend",
		Text:         "Pay the vendor invoice 77",
		AmountMicros: 2500000,
		ExpiresAt:    time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC),
	}
}

// prepareArgs returns the decide arguments for word on decideTestID.
func prepareArgs(word string) []string {
	return []string{"--url", decideTestURL, "--key-file", decideTestKeyFile, word, decideTestID}
}

// assertPrepareNoKey fails the test when out or errw holds the operator key. It names the stream,
// never its contents, since the contents are the key.
func assertPrepareNoKey(t *testing.T, out, errw *bytes.Buffer) {
	t.Helper()
	for name, buf := range map[string]*bytes.Buffer{"stdout": out, "stderr": errw} {
		if strings.Contains(buf.String(), decideTestSentinel) {
			t.Errorf("%s holds the operator key; want none", name)
		}
	}
}

func TestPrepareDecisionReturnsTheDecisionWhenOperatorTypesYes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		word, decision, verb string
	}{
		{"approve", "approved", "approve"},
		{"refuse", "rejected", "refuse"},
	}
	for _, tc := range cases {
		t.Run(tc.word, func(t *testing.T) {
			t.Parallel()
			held := prepareHeld()
			fake := &prepareFake{key: decideTestSentinel, proposals: []Proposal{held}}
			var out, errw bytes.Buffer
			p, exit, ok := PrepareDecision(context.Background(), prepareArgs(tc.word), strings.NewReader("yes\n"), &out, &errw, fake.deps())
			if !ok || exit != 0 {
				t.Fatalf("PrepareDecision(%s, yes) = exit %d, ok %v; want exit 0, ok true; stderr %q", tc.word, exit, ok, errw.String())
			}
			want := Prepared{
				Args: DecideArgs{URL: decideTestURL, KeyFile: decideTestKeyFile, Decision: tc.decision, ID: decideTestID},
				Key:  decideTestSentinel,
			}
			if p != want {
				t.Errorf("PrepareDecision(%s, yes) prepared %+v; want %+v", tc.word, p, want)
			}
			if fake.keyPath != decideTestKeyFile || fake.fetchURL != decideTestURL || fake.fetchKey != decideTestSentinel {
				t.Errorf("ReadKey(%q) and Fetch(%q, key) called; want the key file and the url", fake.keyPath, fake.fetchURL)
			}
			wantOut := ProposalSummary(held) + "Type yes to " + tc.verb + " this proposal: "
			if out.String() != wantOut {
				t.Errorf("stdout = %q; want %q", out.String(), wantOut)
			}
			if fake.posts != 0 {
				t.Errorf("Post called %d times; want 0, PrepareDecision sends nothing", fake.posts)
			}
			assertPrepareNoKey(t, &out, &errw)
		})
	}
}

func TestPrepareDecisionRefusesWhenOperatorDoesNotConfirm(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   io.Reader
	}{
		{"types no", strings.NewReader("no\n")},
		{"types only a newline", strings.NewReader("\n")},
		{"ends the input at once", strings.NewReader("")},
		{"the read fails", iotest.ErrReader(errors.New("tty gone"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := prepareHeld()
			fake := &prepareFake{key: decideTestSentinel, proposals: []Proposal{held}}
			var out, errw bytes.Buffer
			_, exit, ok := PrepareDecision(context.Background(), prepareArgs("approve"), tc.in, &out, &errw, fake.deps())
			if ok || exit != 1 {
				t.Errorf("PrepareDecision = exit %d, ok %v; want exit 1, ok false", exit, ok)
			}
			if errw.String() != "not confirmed, nothing sent\n" {
				t.Errorf("stderr = %q; want %q", errw.String(), "not confirmed, nothing sent\n")
			}
			if !strings.HasPrefix(out.String(), ProposalSummary(held)) {
				t.Errorf("stdout = %q; want the proposal summary shown before the question", out.String())
			}
			if fake.posts != 0 {
				t.Errorf("Post called %d times; want 0", fake.posts)
			}
			assertPrepareNoKey(t, &out, &errw)
		})
	}
}

func TestPrepareDecisionRefusesAProposalThatIsNotHeld(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		proposals []Proposal
	}{
		{"the list holds another proposal", []Proposal{{ID: "proposal-89abcdef", Kind: "spend"}}},
		{"the list is empty", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &prepareFake{key: decideTestSentinel, proposals: tc.proposals}
			var out, errw bytes.Buffer
			const input = "yes\n"
			in := strings.NewReader(input)
			_, exit, ok := PrepareDecision(context.Background(), prepareArgs("approve"), in, &out, &errw, fake.deps())
			if ok || exit != 1 {
				t.Errorf("PrepareDecision = exit %d, ok %v; want exit 1, ok false", exit, ok)
			}
			if errw.String() != "gt-pe-decide: proposal "+decideTestID+" is not held\n" {
				t.Errorf("stderr = %q; want the not-held line", errw.String())
			}
			if out.Len() != 0 || in.Len() != len(input) {
				t.Errorf("stdout %q and %d unread input bytes; want no question asked", out.String(), in.Len())
			}
			assertPrepareNoKey(t, &out, &errw)
		})
	}
}

func TestPrepareDecisionParseErrorExitsTwoBeforeReadingAnything(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			"url is missing",
			[]string{"--key-file", decideTestKeyFile, "approve", decideTestID},
			"gt-pe-decide: peopleeater: --url is required\n",
		},
		{
			"decision word is unknown",
			[]string{"--url", decideTestURL, "--key-file", decideTestKeyFile, "accept", decideTestID},
			"gt-pe-decide: peopleeater: decision word must be approve or refuse\n",
		},
		{
			// A pasted key in the wrong place must not be echoed back in the refusal.
			"a pasted key follows the id",
			append(prepareArgs("approve"), decideTestSentinel),
			"gt-pe-decide: peopleeater: unexpected extra argument after the proposal id\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &prepareFake{key: decideTestSentinel, proposals: []Proposal{prepareHeld()}}
			var out, errw bytes.Buffer
			const input = "yes\n"
			in := strings.NewReader(input)
			_, exit, ok := PrepareDecision(context.Background(), tc.args, in, &out, &errw, fake.deps())
			if ok || exit != 2 {
				t.Errorf("PrepareDecision = exit %d, ok %v; want exit 2, ok false", exit, ok)
			}
			if errw.String() != tc.wantErr {
				t.Errorf("stderr = %q; want %q", errw.String(), tc.wantErr)
			}
			if fake.keyReads != 0 || fake.fetches != 0 || in.Len() != len(input) {
				t.Errorf("read the key %d times, fetched %d times, %d input bytes unread; want none read", fake.keyReads, fake.fetches, in.Len())
			}
			assertPrepareNoKey(t, &out, &errw)
		})
	}
}

func TestPrepareDecisionExitsOneWhenKeyReadFails(t *testing.T) {
	t.Parallel()
	fake := &prepareFake{
		key:    decideTestSentinel,
		keyErr: errors.New(decideTestKeyFile + ": permission denied"),
	}
	var out, errw bytes.Buffer
	const input = "yes\n"
	in := strings.NewReader(input)
	_, exit, ok := PrepareDecision(context.Background(), prepareArgs("approve"), in, &out, &errw, fake.deps())
	if ok || exit != 1 {
		t.Errorf("PrepareDecision = exit %d, ok %v; want exit 1, ok false", exit, ok)
	}
	want := "gt-pe-decide: key: " + decideTestKeyFile + ": permission denied\n"
	if errw.String() != want {
		t.Errorf("stderr = %q; want %q", errw.String(), want)
	}
	if fake.fetches != 0 || out.Len() != 0 || in.Len() != len(input) {
		t.Errorf("fetched %d times, stdout %q, %d input bytes unread; want no fetch and no question", fake.fetches, out.String(), in.Len())
	}
	assertPrepareNoKey(t, &out, &errw)
}

func TestPrepareDecisionExitsOneWhenFetchFails(t *testing.T) {
	t.Parallel()
	fake := &prepareFake{
		key:      decideTestSentinel,
		fetchErr: errors.New("peopleeater: fetch proposals: connection refused"),
	}
	var out, errw bytes.Buffer
	const input = "yes\n"
	in := strings.NewReader(input)
	_, exit, ok := PrepareDecision(context.Background(), prepareArgs("approve"), in, &out, &errw, fake.deps())
	if ok || exit != 1 {
		t.Errorf("PrepareDecision = exit %d, ok %v; want exit 1, ok false", exit, ok)
	}
	want := "gt-pe-decide: fetch: peopleeater: fetch proposals: connection refused\n"
	if errw.String() != want {
		t.Errorf("stderr = %q; want %q", errw.String(), want)
	}
	if out.Len() != 0 || in.Len() != len(input) {
		t.Errorf("stdout %q, %d input bytes unread; want no question asked", out.String(), in.Len())
	}
	assertPrepareNoKey(t, &out, &errw)
}

func TestPrepareDecisionExitsOneWhenAWriteFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, failOn, wantErr string
	}{
		// The summary is not shown, so no question is asked and the input stays unread.
		{"the summary write fails", "Proposal:", "gt-pe-decide: write proposal: write boom\n"},
		// The question is not written, so the answer is never read and the operator is not asked.
		{"the question write fails", "Type yes", "not confirmed, nothing sent\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &prepareFake{key: decideTestSentinel, proposals: []Proposal{prepareHeld()}}
			out := prepareWriter{buf: new(bytes.Buffer), text: tc.failOn}
			var errw bytes.Buffer
			const input = "yes\n"
			in := strings.NewReader(input)
			_, exit, ok := PrepareDecision(context.Background(), prepareArgs("approve"), in, out, &errw, fake.deps())
			if ok || exit != 1 {
				t.Errorf("PrepareDecision = exit %d, ok %v; want exit 1, ok false", exit, ok)
			}
			if errw.String() != tc.wantErr {
				t.Errorf("stderr = %q; want %q", errw.String(), tc.wantErr)
			}
			if in.Len() != len(input) {
				t.Errorf("%d input bytes unread; want the answer never read", in.Len())
			}
			if fake.posts != 0 {
				t.Errorf("Post called %d times; want 0", fake.posts)
			}
			assertPrepareNoKey(t, out.buf, &errw)
		})
	}
}
