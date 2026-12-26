package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/peopleeater"
	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) { os.Exit(unittier.Main(m)) }

const (
	testURL     = "http://people-eater.test"
	testKeyPath = "/run/secrets/operator-key"
	testKey     = "operator-key-for-test"
	testID      = "held-0a1b2c3d"
)

// roundTripFunc is an http.RoundTripper over a function, so a test client never dials.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// decideFake is a DecideDeps that records each seam call in order and holds one proposal.
type decideFake struct {
	calls       []string
	passwordErr error
}

func (f *decideFake) deps() peopleeater.DecideDeps {
	return peopleeater.DecideDeps{
		Geteuid: func() int { return 1000 },
		ReadKey: func(path string) (string, error) {
			f.calls = append(f.calls, "read "+path)
			return testKey, nil
		},
		Fetch: func(_ context.Context, _, _ string) ([]peopleeater.Proposal, error) {
			f.calls = append(f.calls, "fetch")
			return []peopleeater.Proposal{{ID: testID, Kind: "spend", Text: "pay the vendor"}}, nil
		},
		Password: func() (func(), error) {
			f.calls = append(f.calls, "password")
			if f.passwordErr != nil {
				return func() {}, f.passwordErr
			}
			return func() { f.calls = append(f.calls, "release") }, nil
		},
		Post: func(_ context.Context, _, _, id, decision string) error {
			f.calls = append(f.calls, "post "+id+" "+decision)
			return nil
		},
	}
}

func TestRunSendsOnlyAfterThePasswordIsAccepted(t *testing.T) {
	t.Parallel()
	args := []string{"--url", testURL, "--key-file", testKeyPath, "approve", testID}
	read := "read " + testKeyPath
	cases := []struct {
		name        string
		passwordErr error
		wantExit    int
		wantCalls   []string
	}{
		{name: "an accepted password sends once and returns 0", wantExit: 0,
			wantCalls: []string{read, "fetch", "password", "release", "post " + testID + " approved"}},
		{name: "a failed password sends nothing and returns 1", passwordErr: errors.New("password refused"), wantExit: 1,
			wantCalls: []string{read, "fetch", "password"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &decideFake{passwordErr: tc.passwordErr}
			var out, errw bytes.Buffer
			exit := run(args, &out, &errw, f.deps())
			if exit != tc.wantExit {
				t.Errorf("run exit = %d, want %d; stderr %q", exit, tc.wantExit, errw.String())
			}
			if !reflect.DeepEqual(f.calls, tc.wantCalls) {
				t.Errorf("run seam calls = %q, want %q", f.calls, tc.wantCalls)
			}
		})
	}
}

// seenRequest is one request a fake people-eater received.
type seenRequest struct{ method, path, auth string }

// fakeAPI returns a client whose every request is answered with reply and recorded in seen. It
// is the whole network these tests reach.
func fakeAPI(reply string, seen *[]seenRequest) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		*seen = append(*seen, seenRequest{r.Method, r.URL.Path, r.Header.Get("Authorization")})
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(rec, reply)
		return rec.Result(), nil
	})}
}

// neverOpenKeyFS is a KeyFS that reports any open: Fetch and Post take the key they are given
// and must never read the key file.
func neverOpenKeyFS(t *testing.T) peopleeater.KeyFS {
	return peopleeater.KeyFS{
		Open: func(path string) (peopleeater.KeyFile, error) {
			t.Errorf("key file %s was opened; Fetch and Post must use the key they are given", path)
			return nil, errors.New("not opened")
		},
		Euid: func() int { return 0 },
	}
}

func TestRealDepsFetchGetsProposalsWithBearer(t *testing.T) {
	t.Parallel()
	var seen []seenRequest
	d := realDeps(fakeAPI(`{"proposals":[]}`, &seen), neverOpenKeyFS(t), func([]string) error { return errors.New("sudo must not run") })
	if _, err := d.Fetch(context.Background(), testURL, testKey); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	want := []seenRequest{{http.MethodGet, "/v1/proposals", "Bearer " + testKey}}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("Fetch requests = %+v, want %+v", seen, want)
	}
}

func TestRealDepsPostSendsDecisionWithBearer(t *testing.T) {
	t.Parallel()
	var seen []seenRequest
	d := realDeps(fakeAPI("", &seen), neverOpenKeyFS(t), func([]string) error { return errors.New("sudo must not run") })
	if err := d.Post(context.Background(), testURL, testKey, testID, "approved"); err != nil {
		t.Fatalf("Post: %v", err)
	}
	want := []seenRequest{{http.MethodPost, "/v1/proposals/" + testID + "/decision", "Bearer " + testKey}}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("Post requests = %+v, want %+v", seen, want)
	}
}

func TestSudoRunRefusesAnyArgvButKAndV(t *testing.T) {
	t.Parallel()
	for _, argv := range [][]string{nil, {"sh", "-c", "true"}, {"/usr/bin/env", "true"}, {"/usr/bin/sudo"}, {"/usr/bin/sudo", "-i"}, {"/usr/bin/sudo", "-k", "-v"}} {
		if err := sudoRun(argv); err == nil || !strings.Contains(err.Error(), "must be /usr/bin/sudo") {
			t.Errorf("sudoRun(%q) = %v; want a refusal naming /usr/bin/sudo", argv, err)
		}
	}
}

func TestRealDepsBindsEuidAndPassword(t *testing.T) {
	t.Parallel()
	var argvs [][]string
	d := realDeps(&http.Client{}, neverOpenKeyFS(t), func(argv []string) error {
		argvs = append(argvs, argv)
		return nil
	})
	if d.Geteuid == nil || d.Geteuid() != os.Geteuid() || d.Password == nil {
		t.Fatalf("realDeps Geteuid nil = %v, differs from os.Geteuid = %v, Password nil = %v", d.Geteuid == nil, d.Geteuid != nil && d.Geteuid() != os.Geteuid(), d.Password == nil)
	}
	release, err := d.Password()
	if err != nil {
		t.Fatalf("Password: %v", err)
	}
	release()
	want := [][]string{{"/usr/bin/sudo", "-k"}, {"/usr/bin/sudo", "-v"}, {"/usr/bin/sudo", "-k"}}
	if !reflect.DeepEqual(argvs, want) {
		t.Errorf("Password handed its runner %q, want %q", argvs, want)
	}
}

func TestRealDepsReadKeyOpensThroughKeyFS(t *testing.T) {
	t.Parallel()
	errOpen := errors.New("open refused")
	var opened []string
	k := peopleeater.KeyFS{
		Open: func(path string) (peopleeater.KeyFile, error) {
			opened = append(opened, path)
			return nil, errOpen
		},
		Euid: func() int { return 0 },
	}
	_, err := realDeps(&http.Client{}, k, func([]string) error { return errors.New("sudo must not run") }).ReadKey(testKeyPath)
	if !reflect.DeepEqual(opened, []string{testKeyPath}) {
		t.Errorf("ReadKey opened %q, want [%s]", opened, testKeyPath)
	}
	if !errors.Is(err, errOpen) {
		t.Errorf("ReadKey error = %v, want one wrapping the open error", err)
	}
}
