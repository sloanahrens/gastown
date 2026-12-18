package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/tracker/store"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// The server config comes from serverConfig, which run calls, so this reads the
// levels run really passes the server. It names the store and never dials it.
func TestRunPassesTheSchemaLevelsToTheServer(t *testing.T) {
	t.Parallel()
	cfg := serverConfig(store.NewPostgres(nil), log.New(io.Discard, "", 0), time.Hour, time.Hour)
	if cfg.SchemaLevel != store.SchemaLevel() {
		t.Errorf("server SchemaLevel = %d, want store.SchemaLevel() = %d", cfg.SchemaLevel, store.SchemaLevel())
	}
	if cfg.MinClientLevel != store.MinClientLevel() {
		t.Errorf("server MinClientLevel = %d, want store.MinClientLevel() = %d", cfg.MinClientLevel, store.MinClientLevel())
	}
	// 0 is the server's unset value, an exact match. The floor run passes is
	// never 0, even when every migration is additive.
	if cfg.MinClientLevel < 1 {
		t.Errorf("server MinClientLevel = %d, want at least 1 so an all-additive set is not read as unset", cfg.MinClientLevel)
	}
}

// drainServer records, in order, the calls stopServing makes.
type drainServer struct {
	calls []string
	done  chan error
}

func (s *drainServer) SetKeepAlivesEnabled(on bool) {
	s.calls = append(s.calls, "keep-alives "+strconv.FormatBool(on))
}

func (s *drainServer) Shutdown(context.Context) error {
	s.calls = append(s.calls, "shutdown")
	s.done <- http.ErrServerClosed
	return nil
}

// The drain turns keep-alives off, waits, then shuts down; a serve error during it is returned.
func TestDrainStopsKeepAlivesWaitsThenShutsDown(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		drain     time.Duration
		serveErr  error
		wantCalls []string
		wantErr   string
	}{
		"keep-alives off, wait, then shutdown": {drain: 5 * time.Second, wantCalls: []string{"keep-alives false", "wait 5s", "shutdown"}},
		"zero drain skips the wait":            {wantCalls: []string{"keep-alives false", "shutdown"}},
		"serve error during the drain":         {drain: 5 * time.Second, serveErr: errors.New("boom"), wantCalls: []string{"keep-alives false", "wait 5s"}, wantErr: "serve: boom"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := &drainServer{done: make(chan error, 1)}
			if tc.serveErr != nil {
				srv.done <- tc.serveErr
			}
			// The wait fires only when no serve error is waiting: the error must win the drain.
			wait := func(d time.Duration) <-chan time.Time {
				srv.calls = append(srv.calls, "wait "+d.String())
				fire := make(chan time.Time, 1)
				if tc.serveErr == nil {
					fire <- time.Time{}
				}
				return fire
			}
			err := stopServing(context.Background(), srv, srv.done, tc.drain, wait)
			if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("stopServing = %v, want error %q", err, tc.wantErr)
			}
			if !slices.Equal(srv.calls, tc.wantCalls) {
				t.Errorf("calls = %q, want %q", srv.calls, tc.wantCalls)
			}
		})
	}
}

// Unit tier: argument handling fails before any connection is attempted.
func TestRunRefusesBadInvocations(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		args []string
		env  map[string]string
		want string
	}{
		"no dsn":               {[]string{}, nil, "TRACKER_DSN"},
		"non-loopback listen":  {[]string{"-listen", "0.0.0.0:7433"}, map[string]string{"TRACKER_DSN": "x"}, "loopback"},
		"localhost by name":    {[]string{"-listen", "localhost:7433"}, map[string]string{"TRACKER_DSN": "x"}, "loopback"},
		"unknown flag":         {[]string{"-nope"}, map[string]string{"TRACKER_DSN": "x"}, "nope"},
		"token without a file": {[]string{"-issue-token", "me"}, map[string]string{"TRACKER_DSN": "x"}, "-token-file"},
		"unknown scope":        {[]string{"-issue-token", "me", "-token-file", "/x", "-scope", "root"}, map[string]string{"TRACKER_DSN": "x"}, "seat, admin or proxy"},
		"file without a token": {[]string{"-token-file", "/x"}, map[string]string{"TRACKER_DSN": "x"}, "-issue-token"},
		"negative drain":       {[]string{"-drain", "-1s"}, map[string]string{"TRACKER_DSN": "x"}, "-drain must not be negative"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out, errb bytes.Buffer
			err := run(context.Background(), tc.args, env(tc.env), &out, &errb, nil)
			if err == nil || !strings.Contains(err.Error()+errb.String(), tc.want) {
				t.Errorf("run(%v) = %v (stderr %q), want an error mentioning %q", tc.args, err, errb.String(), tc.want)
			}
		})
	}
}

// A DSN the pool cannot read is refused by run before any connection, with the
// fixed message and without the password.
func TestRunRefusesADSNItCannotReadWithoutEchoingIt(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	dsn := "host=h password=hunter2 pool_max_conns=abc"
	err := run(context.Background(), []string{}, env(map[string]string{"TRACKER_DSN": dsn}), &out, &errb, nil)
	if err == nil || err.Error() != "cannot use TRACKER_DSN as a connection string" {
		t.Fatalf("run() = %v, want the fixed unreadable-DSN error", err)
	}
	if all := err.Error() + out.String() + errb.String(); strings.Contains(all, "hunter2") {
		t.Errorf("output leaks the DSN password: %q", all)
	}
}

// The DSN holds a password; it must never reach the output or an error.
func TestRunNeverEchoesTheDSN(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	err := run(context.Background(), []string{"-listen", "0.0.0.0:1"}, env(map[string]string{"TRACKER_DSN": "postgres://u:hunter2@h/db"}), &out, &errb, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if all := err.Error() + out.String() + errb.String(); strings.Contains(all, "hunter2") {
		t.Errorf("output leaks the DSN password: %q", all)
	}
}

// The serve path migrates a database behind the binary, serves one ahead only
// when every version above is additive, and refuses the rest. The count is
// asked only of a database ahead.
func TestSchemaStartup(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		level, nonAdditive int
		countErr           error
		migrate            bool
		counts             int
		wantErr            string
	}{
		"equal":                  {level: 5},
		"behind":                 {level: 4, migrate: true},
		"never migrated":         {level: 0, migrate: true},
		"ahead and additive":     {level: 6, counts: 1},
		"ahead and not additive": {level: 6, nonAdditive: 1, counts: 1, wantErr: "1 of the versions above 5"},
		"ahead, count fails":     {level: 6, countErr: errors.New("count failed"), counts: 1, wantErr: "count failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			counts := 0
			migrate, err := schemaStartup(context.Background(), tc.level, 5, func(context.Context, int) (int, error) {
				counts++
				return tc.nonAdditive, tc.countErr
			})
			if migrate != tc.migrate || counts != tc.counts || (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("schemaStartup(%d, 5) = %v, %v with %d counts; want migrate %v, error %q, %d counts", tc.level, migrate, err, counts, tc.migrate, tc.wantErr, tc.counts)
			}
		})
	}
}

// startSchema migrates only when the database is behind, says so on one line,
// and returns every failure, so nothing is served after one.
func TestSchemaStartupRunsTheMigration(t *testing.T) {
	t.Parallel()
	errRead, errMigrate := errors.New("read failed"), errors.New("migrate failed")
	for name, tc := range map[string]struct {
		level, nonAdditive  int
		readErr, migrateErr error
		migrations          int
		wantErr, wantLog    string
	}{
		"equal":              {level: 5},
		"behind":             {level: 4, migrations: 1, wantLog: "trackerd: migrated schema from level 4 to 5\n"},
		"ahead and additive": {level: 6, wantLog: "trackerd: serving schema level 6 with a binary at 5: every version above 5 is additive\n"},
		"ahead":              {level: 6, nonAdditive: 1, wantErr: "level 6, this binary needs 5"},
		"level unreadable":   {readErr: errRead, wantErr: "read failed"},
		"migration fails":    {level: 4, migrateErr: errMigrate, migrations: 1, wantErr: "migrate failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var errb bytes.Buffer
			ran := 0
			err := startSchema(context.Background(), &errb, 5,
				func(context.Context) (int, error) { return tc.level, tc.readErr },
				func(context.Context, int) (int, error) { return tc.nonAdditive, nil },
				func(context.Context) error { ran++; return tc.migrateErr })
			if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("startSchema = %v, want error %q", err, tc.wantErr)
			}
			if ran != tc.migrations || errb.String() != tc.wantLog {
				t.Errorf("migrations run = %d, stderr %q; want %d, %q", ran, errb.String(), tc.migrations, tc.wantLog)
			}
		})
	}
}
