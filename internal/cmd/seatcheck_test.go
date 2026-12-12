package cmd

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestSeatCheckReportCmd(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	ok, later := at.Format(time.RFC3339), at.Add(time.Hour).Format(time.RFC3339)
	runErr := errors.New("report failed")

	for _, c := range []struct {
		name       string
		args       []string
		runErr     error
		wantCalled bool
		wantErrHas string // the flag a refusal must name; empty leaves the error to the case
	}{
		{"valid flags reach run", []string{"--since", ok, "--switch", later}, nil, true, ""},
		{"missing switch is refused", []string{"--since", ok}, nil, false, `required flag(s) "switch" not set`},
		{"invalid since is refused", []string{"--since", "soon", "--switch", later}, nil, false, "--since"},
		{"run error is returned unchanged", []string{"--since", ok, "--switch", later}, runErr, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var gotSince, gotSwitch time.Time
			called := false
			cmd := newSeatCheckReportCmd(func(since, switchAt time.Time, out io.Writer) error {
				called, gotSince, gotSwitch = true, since, switchAt
				_, _ = io.WriteString(out, "reached")
				return c.runErr
			})
			var stdout bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(c.args)

			err := cmd.Execute()
			if called != c.wantCalled {
				t.Fatalf("run called = %v; want %v (err %v)", called, c.wantCalled, err)
			}
			if c.wantErrHas != "" && (err == nil || !strings.Contains(err.Error(), c.wantErrHas)) {
				t.Fatalf("err = %v; want it to name %s", err, c.wantErrHas)
			}
			if !c.wantCalled {
				return
			}
			if !gotSince.Equal(at) || !gotSwitch.Equal(at.Add(time.Hour)) {
				t.Fatalf("times = %v, %v; want %v, %v", gotSince, gotSwitch, at, at.Add(time.Hour))
			}
			// cobra prints the usage after a RunE error, so the run's write is a prefix.
			if !strings.HasPrefix(stdout.String(), "reached") {
				t.Fatalf("stdout = %q; want it to start with the run function's write", stdout.String())
			}
			if err != c.runErr {
				t.Fatalf("err = %v; want %v returned unchanged", err, c.runErr)
			}
		})
	}
}
