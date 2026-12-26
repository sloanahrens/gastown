package peopleeater

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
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
	passErr   error
	out       *bytes.Buffer

	keyPath  string
	fetchURL string
	fetchKey string
	keyReads int
	fetches  int
	posts    int
	passes   int
	releases int
	passOut  string
}

func (f *prepareFake) deps() DecideDeps {
	return DecideDeps{
		Geteuid: func() int { return 1000 },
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
		Password: func() (func(), error) {
			f.passes++
			if f.out != nil {
				f.passOut = f.out.String()
			}
			if f.passErr != nil {
				return func() {}, f.passErr
			}
			return func() { f.releases++ }, nil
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

func TestPrepareDecisionReturnsTheDecisionWhenThePasswordSucceeds(t *testing.T) {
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
			fake.out = &out
			p, exit, ok := PrepareDecision(context.Background(), prepareArgs(tc.word), &out, &errw, fake.deps())
			if !ok || exit != 0 {
				t.Fatalf("PrepareDecision(%s) = exit %d, ok %v; want exit 0, ok true; stderr %q", tc.word, exit, ok, errw.String())
			}
			want := Prepared{
				Args: DecideArgs{URL: decideTestURL, KeyFile: decideTestKeyFile, Decision: tc.decision, ID: decideTestID},
				Key:  decideTestSentinel,
			}
			if p != want {
				t.Errorf("PrepareDecision(%s) prepared %+v; want %+v", tc.word, p, want)
			}
			if fake.keyPath != decideTestKeyFile || fake.fetchURL != decideTestURL || fake.fetchKey != decideTestSentinel {
				t.Errorf("ReadKey(%q) and Fetch(%q, key) called; want the key file and the url", fake.keyPath, fake.fetchURL)
			}
			wantOut := ProposalSummary(held) + "The sudo password entered next will " + tc.verb + " this proposal:\n"
			if fake.passOut != wantOut || out.String() != wantOut || fake.passes != 1 || fake.releases != 1 {
				t.Errorf("stdout at Password %q, final stdout %q, Password calls %d, release calls %d; want %q before Password and once each",
					fake.passOut, out.String(), fake.passes, fake.releases, wantOut)
			}
			if fake.posts != 0 {
				t.Errorf("Post called %d times; want 0, PrepareDecision sends nothing", fake.posts)
			}
			if exit := SendDecision(context.Background(), p, &out, &errw, fake.deps()); exit != 0 || fake.posts != 1 {
				t.Errorf("SendDecision = exit %d, Post calls %d; want exit 0 and one post after Password", exit, fake.posts)
			}
			assertPrepareNoKey(t, &out, &errw)
		})
	}
}

func TestPrepareDecisionRefusesWhenNotConfirmed(t *testing.T) {
	t.Parallel()
	held := prepareHeld()
	confirmedOut := ProposalSummary(held) + "The sudo password entered next will approve this proposal:\n"
	cases := []struct {
		name      string
		root      bool
		nilEuid   bool
		passErr   error
		nilPass   bool
		wantErr   string
		wantPass  int
		wantReads int
		wantOut   string
	}{
		{name: "the password fails", passErr: errors.New("sudo did not accept a password: nothing was changed"),
			wantErr: "not confirmed, nothing sent\n", wantPass: 1, wantReads: 1, wantOut: confirmedOut},
		{name: "Password is nil", nilPass: true,
			wantErr: "not confirmed, nothing sent\n", wantPass: 0, wantReads: 1, wantOut: confirmedOut},
		{name: "uid 0", root: true,
			wantErr: "gt-pe-decide: refusing to decide without a non-root euid: sudo asks for no password\n", wantPass: 0, wantReads: 0, wantOut: ""},
		{name: "Geteuid is nil", nilEuid: true,
			wantErr: "gt-pe-decide: refusing to decide without a non-root euid: sudo asks for no password\n", wantPass: 0, wantReads: 0, wantOut: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &prepareFake{key: decideTestSentinel, proposals: []Proposal{held}, passErr: tc.passErr}
			var out, errw bytes.Buffer
			d := fake.deps()
			if tc.root {
				d.Geteuid = func() int { return 0 }
			}
			if tc.nilEuid {
				d.Geteuid = nil
			}
			if tc.nilPass {
				d.Password = nil
			}
			_, exit, ok := PrepareDecision(context.Background(), prepareArgs("approve"), &out, &errw, d)
			if ok || exit != 1 || errw.String() != tc.wantErr || out.String() != tc.wantOut {
				t.Errorf("PrepareDecision = exit %d, ok %v, stdout %q, stderr %q; want exit 1, ok false, stdout %q, stderr %q",
					exit, ok, out.String(), errw.String(), tc.wantOut, tc.wantErr)
			}
			if fake.keyReads != tc.wantReads || fake.fetches != tc.wantReads || fake.posts != 0 || fake.passes != tc.wantPass || fake.releases != 0 {
				t.Errorf("key reads %d, fetches %d, Post calls %d, Password calls %d, release calls %d; want %d, %d, 0, %d, 0",
					fake.keyReads, fake.fetches, fake.posts, fake.passes, fake.releases, tc.wantReads, tc.wantReads, tc.wantPass)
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
			_, exit, ok := PrepareDecision(context.Background(), prepareArgs("approve"), &out, &errw, fake.deps())
			if ok || exit != 1 {
				t.Errorf("PrepareDecision = exit %d, ok %v; want exit 1, ok false", exit, ok)
			}
			if errw.String() != "gt-pe-decide: proposal "+decideTestID+" is not held\n" {
				t.Errorf("stderr = %q; want the not-held line", errw.String())
			}
			if out.Len() != 0 || fake.passes != 0 {
				t.Errorf("stdout %q and %d Password calls; want no question asked", out.String(), fake.passes)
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
			_, exit, ok := PrepareDecision(context.Background(), tc.args, &out, &errw, fake.deps())
			if ok || exit != 2 {
				t.Errorf("PrepareDecision = exit %d, ok %v; want exit 2, ok false", exit, ok)
			}
			if errw.String() != tc.wantErr {
				t.Errorf("stderr = %q; want %q", errw.String(), tc.wantErr)
			}
			if fake.keyReads != 0 || fake.fetches != 0 || fake.passes != 0 {
				t.Errorf("read the key %d times, fetched %d times, asked %d passwords; want none read", fake.keyReads, fake.fetches, fake.passes)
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
	_, exit, ok := PrepareDecision(context.Background(), prepareArgs("approve"), &out, &errw, fake.deps())
	if ok || exit != 1 {
		t.Errorf("PrepareDecision = exit %d, ok %v; want exit 1, ok false", exit, ok)
	}
	want := "gt-pe-decide: key: " + decideTestKeyFile + ": permission denied\n"
	if errw.String() != want {
		t.Errorf("stderr = %q; want %q", errw.String(), want)
	}
	if fake.fetches != 0 || out.Len() != 0 || fake.passes != 0 {
		t.Errorf("fetched %d times, stdout %q, asked %d passwords; want no fetch and no question", fake.fetches, out.String(), fake.passes)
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
	_, exit, ok := PrepareDecision(context.Background(), prepareArgs("approve"), &out, &errw, fake.deps())
	if ok || exit != 1 {
		t.Errorf("PrepareDecision = exit %d, ok %v; want exit 1, ok false", exit, ok)
	}
	want := "gt-pe-decide: fetch: peopleeater: fetch proposals: connection refused\n"
	if errw.String() != want {
		t.Errorf("stderr = %q; want %q", errw.String(), want)
	}
	if out.Len() != 0 || fake.passes != 0 {
		t.Errorf("stdout %q and %d Password calls; want no question asked", out.String(), fake.passes)
	}
	assertPrepareNoKey(t, &out, &errw)
}

func TestPrepareDecisionExitsOneWhenAWriteFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, failOn, wantErr string
	}{
		// The summary is not shown, so no password line is written and Password is never called.
		{"the summary write fails", "Proposal:", "gt-pe-decide: write proposal: write boom\n"},
		// The password line is not written, so Password is never called and nothing is sent.
		{"the password line write fails", "sudo password", "not confirmed, nothing sent\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &prepareFake{key: decideTestSentinel, proposals: []Proposal{prepareHeld()}}
			out := prepareWriter{buf: new(bytes.Buffer), text: tc.failOn}
			var errw bytes.Buffer
			_, exit, ok := PrepareDecision(context.Background(), prepareArgs("approve"), out, &errw, fake.deps())
			if ok || exit != 1 {
				t.Errorf("PrepareDecision = exit %d, ok %v; want exit 1, ok false", exit, ok)
			}
			if errw.String() != tc.wantErr {
				t.Errorf("stderr = %q; want %q", errw.String(), tc.wantErr)
			}
			if fake.passes != 0 || fake.releases != 0 {
				t.Errorf("Password calls %d, release calls %d; want none", fake.passes, fake.releases)
			}
			if fake.posts != 0 {
				t.Errorf("Post called %d times; want 0", fake.posts)
			}
			assertPrepareNoKey(t, out.buf, &errw)
		})
	}
}
