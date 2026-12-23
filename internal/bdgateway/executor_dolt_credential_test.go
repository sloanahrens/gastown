package bdgateway

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeDoltCredential writes a credential file with body and returns its path.
func writeDoltCredential(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dolt.cred")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("writing the credential file: %v", err)
	}
	return path
}

// newDoltCredentialExecutor builds the standard test executor with the Dolt
// credential file named. It lists the options itself rather than reusing
// newTestExecutor's, so the option under test is the one set here.
func newDoltCredentialExecutor(t *testing.T, root string, runner processRunner, file string) *Executor {
	t.Helper()
	if r, ok := runner.(*fakeRunner); ok && r.bound == nil {
		r.bound = waitCtx(t)
	}
	e, err := New(Options{
		Binary:             "/opt/bd/bd",
		WorkspaceRoot:      root,
		Home:               "/home/bdgw",
		Path:               "/usr/local/bin:/usr/bin:/bin",
		DoltHost:           "gt-dolt",
		DoltPort:           "3307",
		TrackerURL:         "http://127.0.0.1:7433",
		TrackerTokenFile:   "/run/secrets/tracker.token",
		DoltCredentialFile: file,
		runner:             runner,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

// TestExecutorDoltCredential: a credential file puts the Dolt user and password
// in bd's environment, one variable for each value the file sets, and neither
// value in its argv.
func TestExecutorDoltCredential(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		body   string
		want   map[string]string
		absent []string
	}{
		{
			name: "user and password",
			body: "user=gateway\npassword=s3cret\n",
			want: map[string]string{"BEADS_DOLT_SERVER_USER": "gateway", "BEADS_DOLT_PASSWORD": "s3cret"},
		},
		{
			name:   "user only",
			body:   "user=gateway\n",
			want:   map[string]string{"BEADS_DOLT_SERVER_USER": "gateway"},
			absent: []string{"BEADS_DOLT_PASSWORD"},
		},
		{
			name:   "password only",
			body:   "password=s3cret\n",
			want:   map[string]string{"BEADS_DOLT_PASSWORD": "s3cret"},
			absent: []string{"BEADS_DOLT_SERVER_USER"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &fakeRunner{}
			e := newDoltCredentialExecutor(t, testWorkspace(t), runner, writeDoltCredential(t, tc.body))
			if err := e.Exec(context.Background(), Request{Argv: []string{"show", "gt-abc"}, Rig: "gastown"}, nil, io.Discard); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			call := runner.only(t)
			env := envMap(call.env)
			for name, want := range tc.want {
				if got := env[name]; got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			for _, name := range tc.absent {
				if _, ok := env[name]; ok {
					t.Errorf("the environment holds %s, want it absent when the file sets no value for it", name)
				}
			}
			for _, value := range tc.want {
				for _, arg := range call.argv {
					if strings.Contains(arg, value) {
						t.Errorf("argv holds %q, which reaches bd only through its environment", value)
					}
				}
			}
		})
	}
}

// TestExecutorDoltCredentialReadEveryCall: the file is read on every call, so a
// credential rewritten between two calls reaches the second one without a new
// executor.
func TestExecutorDoltCredentialReadEveryCall(t *testing.T) {
	t.Parallel()
	runner := &fakeRunner{}
	path := writeDoltCredential(t, "user=gateway\npassword=first\n")
	e := newDoltCredentialExecutor(t, testWorkspace(t), runner, path)
	for i, password := range []string{"first", "second"} {
		if err := os.WriteFile(path, []byte("user=gateway\npassword="+password+"\n"), 0o600); err != nil {
			t.Fatalf("writing the credential file: %v", err)
		}
		if err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, io.Discard); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if got := envMap(runner.records()[i].env)["BEADS_DOLT_PASSWORD"]; got != password {
			t.Errorf("call %d carried BEADS_DOLT_PASSWORD = %q, want the file's %q", i+1, got, password)
		}
	}
}

// TestExecutorDoltCredentialCallerEnvRefused: a caller that sends either Dolt
// variable is refused and starts no bd, so the credential reaches bd only
// through the gateway's own credential file.
func TestExecutorDoltCredentialCallerEnvRefused(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"BEADS_DOLT_SERVER_USER", "BEADS_DOLT_PASSWORD"} {
		runner := &fakeRunner{}
		e := newDoltCredentialExecutor(t, testWorkspace(t), runner, "")
		err := e.Exec(context.Background(), Request{
			Argv: []string{"list"},
			Rig:  "gastown",
			Env:  map[string]string{name: "from-caller"},
		}, nil, io.Discard)
		if !errors.Is(err, ErrEnvNotAllowed) || len(runner.records()) != 0 {
			t.Fatalf("%s from the caller: Exec = %v and %d calls, want %v and no call", name, err, len(runner.records()), ErrEnvNotAllowed)
		}
	}
}

// TestExecutorDoltCredentialFileError: a credential file the gateway cannot
// trust fails the call, and the error names the file and holds no value from
// it.
func TestExecutorDoltCredentialFileError(t *testing.T) {
	t.Parallel()
	insecure := writeDoltCredential(t, "user=gateway\npassword=s3cret\n")
	// Chmod after the write, so the refusal comes from the file's mode and not
	// from the umask this host runs with.
	if err := os.Chmod(insecure, 0o644); err != nil {
		t.Fatalf("setting the credential file's mode: %v", err)
	}
	for _, path := range []string{insecure, t.TempDir()} {
		runner := &fakeRunner{}
		e := newDoltCredentialExecutor(t, testWorkspace(t), runner, path)
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, io.Discard)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("Exec with credential file %q = %v, want an error naming the path", path, err)
		}
		if strings.Contains(err.Error(), "s3cret") || len(runner.records()) != 0 {
			t.Errorf("credential file %q: err = %v, want no password in it and no bd started", path, err)
		}
	}
}

// TestExecutorDoltCredentialAbsent: with no credential file the environment is
// exactly the one the gateway sent before the file existed.
func TestExecutorDoltCredentialAbsent(t *testing.T) {
	t.Parallel()
	root := testWorkspace(t)
	runner := &fakeRunner{}
	e := newDoltCredentialExecutor(t, root, runner, "")
	if err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, io.Discard); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	want := map[string]string{
		"HOME":                   "/home/bdgw",
		"PATH":                   "/usr/local/bin:/usr/bin:/bin",
		"BEADS_DIR":              filepath.Join(root, "gastown", ".beads"),
		"BEADS_DOLT_SERVER_HOST": "gt-dolt",
		"BEADS_DOLT_SERVER_PORT": "3307",
		"TRACKER_URL":            "http://127.0.0.1:7433",
		"TRACKER_TOKEN_FILE":     "/run/secrets/tracker.token",
		"GT_TOWN_ROOT":           root,
	}
	if got := envMap(runner.only(t).env); !maps.Equal(got, want) {
		t.Errorf("the environment with no credential file = %v, want %v", got, want)
	}
}

// newDoltSQLCredentialExecutor builds the standard test executor with both Dolt
// credential files named: general is the file every verb reads, sqlFile the one
// the sql verb reads, and require the RequireDoltSQLCredential option.
func newDoltSQLCredentialExecutor(t *testing.T, runner processRunner, general, sqlFile string, require bool) *Executor {
	t.Helper()
	if r, ok := runner.(*fakeRunner); ok && r.bound == nil {
		r.bound = waitCtx(t)
	}
	e, err := New(Options{
		Binary:                   "/opt/bd/bd",
		WorkspaceRoot:            testWorkspace(t),
		Home:                     "/home/bdgw",
		Path:                     "/usr/local/bin:/usr/bin:/bin",
		DoltHost:                 "gt-dolt",
		DoltPort:                 "3307",
		TrackerURL:               "http://127.0.0.1:7433",
		TrackerTokenFile:         "/run/secrets/tracker.token",
		DoltCredentialFile:       general,
		DoltSQLCredentialFile:    sqlFile,
		RequireDoltSQLCredential: require,
		runner:                   runner,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

// TestExecutorDoltSQLCredentialVerb: a sql call runs on the sql credential alone,
// so its user and password reach bd and no value of the general credential does.
// A call that is not sql runs on the general credential and no value of the sql
// one. The sql verb is found past bd's root flags, so a root flag with a value
// cannot move the verb out of the check. An argv the policy's scan cannot place
// is read as sql, so a doubtful call takes the narrower credential.
func TestExecutorDoltSQLCredentialVerb(t *testing.T) {
	t.Parallel()
	general := writeDoltCredential(t, "user=dolt-writer\npassword=writer-pass\n")
	sqlFile := writeDoltCredential(t, "user=dolt-reader\npassword=reader-pass\n")
	cases := []struct {
		name      string
		argv      []string
		want      map[string]string
		forbidden []string
	}{
		{
			name:      "sql call",
			argv:      []string{"sql", "SELECT 1"},
			want:      map[string]string{"BEADS_DOLT_SERVER_USER": "dolt-reader", "BEADS_DOLT_PASSWORD": "reader-pass"},
			forbidden: []string{"dolt-writer", "writer-pass"},
		},
		{
			name:      "sql call after a root flag with a value",
			argv:      []string{"--db", "gastown", "sql", "SELECT 1"},
			want:      map[string]string{"BEADS_DOLT_SERVER_USER": "dolt-reader", "BEADS_DOLT_PASSWORD": "reader-pass"},
			forbidden: []string{"dolt-writer", "writer-pass"},
		},
		{
			name:      "argv the scan cannot place",
			argv:      []string{"--zzz", "list"},
			want:      map[string]string{"BEADS_DOLT_SERVER_USER": "dolt-reader", "BEADS_DOLT_PASSWORD": "reader-pass"},
			forbidden: []string{"dolt-writer", "writer-pass"},
		},
		{
			name:      "other call",
			argv:      []string{"list"},
			want:      map[string]string{"BEADS_DOLT_SERVER_USER": "dolt-writer", "BEADS_DOLT_PASSWORD": "writer-pass"},
			forbidden: []string{"dolt-reader", "reader-pass"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &fakeRunner{}
			e := newDoltSQLCredentialExecutor(t, runner, general, sqlFile, false)
			if err := e.Exec(context.Background(), Request{Argv: tc.argv, Rig: "gastown"}, nil, io.Discard); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			call := runner.only(t)
			env := envMap(call.env)
			for name, want := range tc.want {
				if got := env[name]; got != want {
					t.Errorf("%s is not the value of the credential this call runs on", name)
				}
			}
			for _, entry := range call.env {
				for _, value := range tc.forbidden {
					if strings.Contains(entry, value) {
						t.Errorf("the environment holds a value of the other credential, which this call must not carry")
					}
				}
			}
		})
	}
}

// TestIsSQLCallPolicyLoadFails: a policy that fails to load reads every argv as
// sql, so a doubtful call takes the narrower credential rather than the general one.
func TestIsSQLCallPolicyLoadFails(t *testing.T) {
	t.Parallel()
	failed := func() (*Policy, error) { return nil, errors.New("verbs file does not parse") }
	if !isSQLCall(failed, []string{"list"}) {
		t.Errorf("isSQLCall(list) with the policy unloaded = false, want true")
	}
}

// TestExecutorDoltSQLCredentialFileError: an sql credential the gateway cannot
// read refuses the sql call before bd starts, and the error names the file and no
// value from it. A call that is not sql is not refused for it.
func TestExecutorDoltSQLCredentialFileError(t *testing.T) {
	t.Parallel()
	general := writeDoltCredential(t, "user=dolt-writer\npassword=writer-pass\n")
	insecure := writeDoltCredential(t, "user=dolt-reader\npassword=reader-pass\n")
	// Chmod after the write, so the refusal comes from the file's mode and not
	// from the umask this host runs with.
	if err := os.Chmod(insecure, 0o644); err != nil {
		t.Fatalf("setting the credential file's mode: %v", err)
	}
	for _, path := range []string{insecure, t.TempDir()} {
		runner := &fakeRunner{}
		e := newDoltSQLCredentialExecutor(t, runner, general, path, false)
		err := e.Exec(context.Background(), Request{Argv: []string{"sql", "SELECT 1"}, Rig: "gastown"}, nil, io.Discard)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("sql call with sql credential file %q = %v, want an error naming the path", path, err)
		}
		if strings.Contains(err.Error(), "reader-pass") || len(runner.records()) != 0 {
			t.Errorf("sql call with sql credential file %q: err = %v and %d calls, want no password in the error and no bd started", path, err, len(runner.records()))
		}
		if err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, io.Discard); err != nil {
			t.Fatalf("list call with sql credential file %q: Exec = %v, want it to run on the general credential", path, err)
		}
		if got := envMap(runner.only(t).env)["BEADS_DOLT_SERVER_USER"]; got != "dolt-writer" {
			t.Errorf("list call with sql credential file %q carried the wrong BEADS_DOLT_SERVER_USER, want the general credential's", path)
		}
	}
}

// TestExecutorDoltSQLCredentialRequired: with no sql credential configured, a sql
// call runs on the general credential unless RequireDoltSQLCredential is set, in
// which case it is refused before bd starts. A call that is not sql is never
// refused for the missing sql credential.
func TestExecutorDoltSQLCredentialRequired(t *testing.T) {
	t.Parallel()
	general := writeDoltCredential(t, "user=dolt-writer\npassword=writer-pass\n")
	cases := []struct {
		name    string
		argv    []string
		require bool
		wantErr error
		calls   int
	}{
		{name: "required, sql call", argv: []string{"sql", "SELECT 1"}, require: true, wantErr: errDoltSQLRequired},
		{name: "not required, sql call", argv: []string{"sql", "SELECT 1"}, require: false, calls: 1},
		{name: "required, other call", argv: []string{"list"}, require: true, calls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &fakeRunner{}
			e := newDoltSQLCredentialExecutor(t, runner, general, "", tc.require)
			err := e.Exec(context.Background(), Request{Argv: tc.argv, Rig: "gastown"}, nil, io.Discard)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Exec = %v, want %v", err, tc.wantErr)
			}
			if got := len(runner.records()); got != tc.calls {
				t.Errorf("bd started %d times, want %d", got, tc.calls)
			}
		})
	}
}

// TestExecutorReadonlyFlagForSQLVerb: bd starts with --readonly as its first
// word for a sql call, ahead of any root flag the caller sent, so the store opens
// read-only and skips the writable open's migrations and maintenance. No other
// verb gets the flag, and the argv bd starts with is the caller's own.
func TestExecutorReadonlyFlagForSQLVerb(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		argv []string
		want []string
	}{
		{name: "sql", argv: []string{"sql", "SELECT 1"}, want: []string{"--readonly", "sql", "SELECT 1"}},
		{name: "sql after a root flag with a value", argv: []string{"--actor", "x", "sql", "SELECT 1"}, want: []string{"--readonly", "--actor", "x", "sql", "SELECT 1"}},
		{name: "show", argv: []string{"show", "gt-abc"}, want: []string{"show", "gt-abc"}},
		{name: "comments add", argv: []string{"comments", "add", "gt-abc", "hi"}, want: []string{"comments", "add", "gt-abc", "hi"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &fakeRunner{}
			e := newDoltCredentialExecutor(t, testWorkspace(t), runner, "")
			if err := e.Exec(context.Background(), Request{Argv: tc.argv, Rig: "gastown"}, nil, io.Discard); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if got := runner.only(t).argv; !slices.Equal(got, tc.want) {
				t.Errorf("bd started with argv %q, want %q", got, tc.want)
			}
		})
	}
}

// TestExecutorReadonlyLeavesRequestArgv: the --readonly flag goes into the argv
// bd starts with, never into the request's own argv, which the caller still holds.
func TestExecutorReadonlyLeavesRequestArgv(t *testing.T) {
	t.Parallel()
	req := Request{Argv: []string{"--actor", "x", "sql", "SELECT 1"}, Rig: "gastown"}
	want := slices.Clone(req.Argv)
	e := newDoltCredentialExecutor(t, testWorkspace(t), &fakeRunner{}, "")
	if err := e.Exec(context.Background(), req, nil, io.Discard); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if !slices.Equal(req.Argv, want) {
		t.Errorf("Exec changed the request's argv to %q, want %q", req.Argv, want)
	}
}

// TestSQLCallUnknownFlagAheadOfVerb: sqlCall answers true for an unknown flag
// ahead of the verb, since the scan cannot place the verb past it and the call
// takes the stricter flag and credential. A separator before sql, and a verb that
// is not sql, are not sql.
func TestSQLCallUnknownFlagAheadOfVerb(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		argv []string
		want bool
	}{
		{name: "unknown flag ahead of sql", argv: []string{"--unknown", "gastown", "sql"}, want: true},
		{name: "unknown flag ahead of dep cycles", argv: []string{"--frobnicate", "dep", "cycles"}, want: true},
		{name: "sql", argv: []string{"sql"}, want: true},
		{name: "show", argv: []string{"show", "gt-abc"}, want: false},
		{name: "sql after a separator", argv: []string{"--", "sql"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := sqlCall(tc.argv); got != tc.want {
				t.Errorf("sqlCall(%q) = %v, want %v", tc.argv, got, tc.want)
			}
		})
	}
}
