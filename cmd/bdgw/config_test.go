package main

import (
	"flag"
	"strings"
	"testing"
)

// TestBdgwConfigRequire: a setting the mode needs but the environment left
// empty is refused by its flag's name, and a name this command does not know is
// a refusal too rather than a setting silently left unset.
func TestBdgwConfigRequire(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		c     config
		names []string
		want  string
	}{
		{name: "missing token directory", names: []string{"tokens-dir"}, want: "--tokens-dir is required"},
		{name: "missing verbs file", names: []string{"verbs"}, want: "--verbs is required"},
		{name: "missing log directory", names: []string{"log-dir"}, want: "--log-dir is required"},
		{name: "missing workspace", names: []string{"workspace"}, want: "--workspace is required"},
		{name: "missing bd", names: []string{"bd"}, want: "--bd is required"},
		{name: "missing home", names: []string{"home"}, want: "--home is required"},
		{name: "unknown setting", names: []string{"nope"}, want: `unknown setting "nope"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.c.require(tc.names...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("require(%v) = %v, want a refusal naming %q", tc.names, err, tc.want)
			}
		})
	}
}

// TestBdgwDoltCredentialFile: the Dolt credential file is empty by default, and
// a value given on the command line reaches the executor's Options.
func TestBdgwDoltCredentialFile(t *testing.T) {
	t.Parallel()
	// A zero config keeps this test off the host environment.
	var c config
	fs := flag.NewFlagSet("bdgw", flag.ContinueOnError)
	bindShared(fs, &c)
	if err := fs.Parse([]string{"--dolt-credential-file=/run/secrets/dolt.cred"}); err != nil {
		t.Fatalf("parsing the flag: %v", err)
	}
	if got := c.options().DoltCredentialFile; got != "/run/secrets/dolt.cred" {
		t.Errorf("Options.DoltCredentialFile = %q, want the flag's value", got)
	}
	if got := (config{}).options().DoltCredentialFile; got != "" {
		t.Errorf("Options.DoltCredentialFile with no flag = %q, want empty", got)
	}
}

// TestBdgwDoltSQLCredentialFlags: --dolt-sql-credential-file and
// --require-dolt-sql-credential both reach the executor's Options; neither given
// leaves both zero, so sql runs on the general credential.
func TestBdgwDoltSQLCredentialFlags(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		args        []string
		wantFile    string
		wantRequire bool
	}{
		{
			name:        "both flags reach the options",
			args:        []string{"--dolt-sql-credential-file=/run/secrets/dolt-sql.cred", "--require-dolt-sql-credential"},
			wantFile:    "/run/secrets/dolt-sql.cred",
			wantRequire: true,
		},
		{name: "neither flag leaves both zero"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var c config
			fs := flag.NewFlagSet("bdgw", flag.ContinueOnError)
			bindShared(fs, &c)
			if err := fs.Parse(tc.args); err != nil {
				t.Fatalf("parsing the flags: %v", err)
			}
			opts := c.options()
			if opts.DoltSQLCredentialFile != tc.wantFile {
				t.Errorf("Options.DoltSQLCredentialFile = %q, want %q", opts.DoltSQLCredentialFile, tc.wantFile)
			}
			if opts.RequireDoltSQLCredential != tc.wantRequire {
				t.Errorf("Options.RequireDoltSQLCredential = %t, want %t", opts.RequireDoltSQLCredential, tc.wantRequire)
			}
		})
	}
}

// TestBdgwRequireDoltSQLCredentialNeedsFile: the executor refuses to start when
// --require-dolt-sql-credential names no --dolt-sql-credential-file, and starts
// when the file is given without the requirement.
func TestBdgwRequireDoltSQLCredentialNeedsFile(t *testing.T) {
	t.Parallel()
	const refusal = "--require-dolt-sql-credential needs --dolt-sql-credential-file"
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "requirement without a file refuses", args: []string{"--require-dolt-sql-credential"}, want: refusal},
		{name: "file without the requirement starts", args: []string{"--dolt-sql-credential-file=/run/secrets/dolt-sql.cred"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The workspace and HOME are the test's own temp directories, so the
			// executor reads nothing from the host.
			c := config{
				bd:            "/usr/local/bin/bd",
				workspaceRoot: t.TempDir(),
				home:          t.TempDir(),
				searchPath:    "/usr/local/bin:/usr/bin:/bin",
				doltHost:      "dolt",
				doltPort:      "3306",
			}
			fs := flag.NewFlagSet("bdgw", flag.ContinueOnError)
			bindShared(fs, &c)
			if err := fs.Parse(tc.args); err != nil {
				t.Fatalf("parsing the flags: %v", err)
			}
			_, err := c.executor()
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("executor() = %v, want a start", err)
			case tc.want != "" && (err == nil || err.Error() != tc.want):
				t.Fatalf("executor() = %v, want the refusal %q", err, tc.want)
			}
		})
	}
}

// TestChildMemoryLimit: --child-memory-limit reads GOMEMLIMIT's grammar; a value outside it is a usage error.
func TestChildMemoryLimit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		value string
		want  int64
		bad   bool
	}{
		{value: "512MiB", want: 512 << 20},
		{value: "1GiB", want: 1 << 30},
		{value: "1048576", want: 1 << 20},
		{value: "-1", bad: true},
		{value: "1.5GiB", bad: true},
		{value: "9007199254740992TiB", bad: true},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			t.Parallel()
			var c config
			fs := flag.NewFlagSet("bdgw", flag.ContinueOnError)
			bindShared(fs, &c)
			err := fs.Parse([]string{"--child-memory-limit=" + tc.value})
			if tc.bad != (err != nil) {
				t.Fatalf("--child-memory-limit=%q: err = %v, want a refusal %t", tc.value, err, tc.bad)
			}
			if got := c.options().ChildMemoryLimit; !tc.bad && got != tc.want {
				t.Errorf("Options.ChildMemoryLimit = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestBdgwCallLogNeedsDir: the call log refuses to open without a directory,
// so a call is never run with nowhere to be recorded.
func TestBdgwCallLogNeedsDir(t *testing.T) {
	t.Parallel()
	if _, err := (config{}).callLog(nil); err == nil || !strings.Contains(err.Error(), "--log-dir is required") {
		t.Fatalf("callLog with no directory = %v, want a --log-dir refusal", err)
	}
}
