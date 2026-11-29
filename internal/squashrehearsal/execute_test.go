package squashrehearsal

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// executeCase is one Execute case: its config, seam failures and expected error, steps and record.
type executeCase struct {
	name        string
	target      Target
	runErr      error
	handleClose error
	opener      recordOpener
	preexisting bool
	noBD        bool
	bdRoundFail bool
	wantErr     string
	wantEnd     string
	wantRuns    int
	wantFile    bool
	wantRecord  bool
	wantNoSteps bool
}

// failingOpen is a record opener whose start write fails on startErr and whose close fails on closeErr.
func failingOpen(startErr, closeErr error) recordOpener {
	return func(string, func() time.Time) (func(string, any) error, func() error, error) {
		return func(kind string, _ any) error {
			if kind == "start" {
				return startErr
			}
			return nil
		}, func() error { return closeErr }, nil
	}
}

// TestSquashRehearseExecute holds Execute to the record and to every error: one row per branch.
func TestSquashRehearseExecute(t *testing.T) {
	t.Parallel()
	startErr, closeErr, handleClose := errors.New("start write refused"), errors.New("record close refused"), errors.New("handle close refused")
	valid := Target{Addr: "127.0.0.1:3308", Database: "rehearsal_1", Token: proveOrCloseToken}
	cases := []executeCase{
		{name: "clean run records start, four steps and end", target: valid, wantRuns: 1, wantFile: true, wantRecord: true},
		{name: "the squash record holds the traffic", target: valid, wantRuns: 1, wantFile: true, wantRecord: true},
		{name: "failed bd prepare runs no step", target: valid, noBD: true, wantErr: "bd program is empty", wantEnd: `"kind":"end","data":{"clean":false,"error":"bd program is empty: a rehearsal without bd would check nothing"}`, wantFile: true, wantNoSteps: true},
		{name: "failed bd round fails the run", target: valid, bdRoundFail: true, wantErr: "the create call failed", wantEnd: `"kind":"end","data":{"clean":false,"error":"round 0: the create call failed`, wantFile: true},
		{name: "refused target creates no record", target: Target{Addr: "127.0.0.1:3307", Database: "rehearsal_1", Token: proveOrCloseToken}, wantErr: "the live server's port"},
		{name: "existing record runs no step", target: valid, preexisting: true, wantErr: "create run record"},
		{name: "failing start write is returned", target: valid, opener: failingOpen(startErr, nil), wantErr: startErr.Error(), wantRuns: 1},
		{name: "failing step is returned", target: valid, runErr: errors.New("squash refused"), wantErr: "squash refused", wantRuns: 1, wantFile: true},
		{name: "failing record close is returned", target: valid, opener: failingOpen(nil, closeErr), wantErr: closeErr.Error(), wantRuns: 1},
		{name: "failing handle close is returned", target: valid, handleClose: handleClose, wantErr: handleClose.Error(), wantRuns: 1, wantFile: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "run.jsonl")
				ws := filepath.Join(t.TempDir(), "ws")
				if tc.preexisting {
					if err := os.WriteFile(path, []byte("keep\n"), 0o600); err != nil {
						t.Fatalf("seed existing record: %v", err)
					}
				}
				opens, runs := 0, 0
				ticks := make(chan time.Time)
				run := fakeBDRunner(`{"data":[{"Marker":"` + scratchMarker + proveOrCloseToken + `"}]}`)
				if tc.bdRoundFail {
					ok := run
					run = func(ctx context.Context, bdEnv []string, dir string, args ...string) ([]byte, error) {
						if args[1] == "create" {
							return nil, errors.New("bd refused")
						}
						return ok(ctx, bdEnv, dir, args...)
					}
				}
				env := fakeBDEnv(ticks, run)
				env.Sleeper = &quietSleeper{}
				env.Open = func(string) (*sql.DB, error) {
					opens++
					fake := &proveFake{marked: true}
					if opens == 1 {
						fake.closeErr = tc.handleClose
					}
					return sql.OpenDB(proveConnector{fake}), nil
				}
				env.Run = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
					runs++
					ticks <- time.Time{}
					synctest.Wait()
					return doltsquash.RunResult{}, tc.runErr
				}
				env.Retain = func(context.Context, doltsquash.Exec, time.Time, time.Time) (doltsquash.RetainResult, error) {
					return doltsquash.RetainResult{Dropped: true}, nil
				}
				env.Record = func(context.Context, doltsquash.Exec) (doltsquash.Before, error) {
					return doltsquash.Before{Tip: "tip-1"}, nil
				}
				cfg := Config{Target: tc.target, KeepDays: 3, MaxRuntime: time.Minute, RecordPath: path, BD: "/usr/bin/bd", BDWorkspace: ws}
				if tc.noBD {
					cfg.BD = ""
				}
				var err error
				if tc.opener == nil {
					err = Execute(t.Context(), cfg, env)
				} else {
					err = execute(t.Context(), cfg, env, tc.opener)
				}
				if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
					t.Fatalf("execute() = %v, want an error containing %q (empty means nil)", err, tc.wantErr)
				}
				if runs != tc.wantRuns {
					t.Fatalf("ran the squash step %d times, want %d", runs, tc.wantRuns)
				}
				data, readErr := os.ReadFile(path)
				if tc.wantNoSteps && strings.Contains(string(data), `"kind":"step"`) {
					t.Fatalf("record = %q, want no step line", data)
				}
				if tc.wantEnd != "" && !strings.Contains(string(data), tc.wantEnd) {
					t.Fatalf("record = %q, want an end line holding %q", data, tc.wantEnd)
				}
				switch {
				case tc.preexisting:
					if readErr != nil || string(data) != "keep\n" {
						t.Fatalf("existing record = %q, %v, want it unchanged", data, readErr)
					}
				case tc.wantRecord:
					want := `(?s)"kind":"start","data":\{"address":"127\.0\.0\.1:3308","database":"rehearsal_1","keep_days":3,"bd":"/usr/bin/bd","bd_workspace":"` + regexp.QuoteMeta(ws) + `"\}.*"name":"squash".*"traffic":\{"Writes":\[\{"Round":0,"ID":"gt-1","Marker":"squash-rehearsal-marker-0","Started":"[^"]*","Millis":0\},\{"Round":1,"ID":"gt-2","Marker":"squash-rehearsal-marker-1","Started":"[^"]*","Millis":0\},\{"Round":-1,"ID":"gt-3","Marker":"squash-rehearsal-marker--1","Started":"[^"]*","Millis":0\}\],"During":1,"Failures":null\}.*"name":"after-swap".*"name":"retain".*"name":"gc".*"kind":"end","data":\{"clean":true\}`
					if readErr != nil || !regexp.MustCompile(want).MatchString(string(data)) || strings.Contains(string(data), proveOrCloseToken) {
						t.Fatalf("record = %q, %v, want the start line, the four steps and the end, in order, without the token value", data, readErr)
					}
				case tc.wantFile:
					if readErr != nil {
						t.Fatalf("record at %s: %v, want it created", path, readErr)
					}
				default:
					if !os.IsNotExist(readErr) {
						t.Fatalf("record at %s: %v, want no file", path, readErr)
					}
				}
			})
		})
	}
}
