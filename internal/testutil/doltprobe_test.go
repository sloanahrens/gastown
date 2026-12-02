package testutil

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// fakeProbeConn scripts one probe connection: ExecContext answers the context's
// own error, so a canceled-context row needs no server, and nil when it is live.
type fakeProbeConn struct {
	execs  int
	closed bool
}

func (c *fakeProbeConn) ExecContext(ctx context.Context, _ string, _ ...any) (sql.Result, error) {
	c.execs++
	return nil, ctx.Err()
}

func (c *fakeProbeConn) Close() error {
	c.closed = true
	return nil
}

// TestProbeDoltServer pins the one bounded probe: an answering connection gives
// nil and is closed, a canceled context surfaces through the connection and
// names the port, and an opener that fails or returns nothing refuses before
// any query runs.
func TestProbeDoltServer(t *testing.T) {
	t.Parallel()
	openErr := errors.New("connect: connection refused")
	tests := []struct {
		name       string
		cancelCtx  bool
		openErr    error
		nilConn    bool
		wantIs     error
		wantErr    bool
		wantExecs  int
		wantClosed bool
	}{
		{name: "a connection that answers", wantExecs: 1, wantClosed: true},
		{name: "a canceled context", cancelCtx: true, wantIs: context.Canceled, wantErr: true, wantExecs: 1, wantClosed: true},
		{name: "a failed open", openErr: openErr, wantIs: openErr, wantErr: true},
		{name: "an opener that returns no connection", nilConn: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), doltProbeDeadline)
			defer cancel()
			if tt.cancelCtx {
				cancel()
			}
			var conn *fakeProbeConn
			open := func(string) (doltProbeConn, error) {
				switch {
				case tt.openErr != nil:
					return nil, tt.openErr
				case tt.nilConn:
					return nil, nil
				}
				conn = &fakeProbeConn{}
				return conn, nil
			}

			err := probeDoltServer(ctx, "3307", open)

			if tt.wantErr && err == nil {
				t.Fatal("probeDoltServer accepted a connection it could not use")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("probeDoltServer = %v, want nil", err)
			}
			if err != nil && !strings.Contains(err.Error(), "3307") {
				t.Errorf("probeDoltServer error = %v, want it to name port 3307", err)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("probeDoltServer error = %v, want it to wrap %v", err, tt.wantIs)
			}
			if conn != nil {
				if conn.execs != tt.wantExecs {
					t.Errorf("ExecContext ran %d times, want %d", conn.execs, tt.wantExecs)
				}
				if conn.closed != tt.wantClosed {
					t.Errorf("Close called = %v, want %v", conn.closed, tt.wantClosed)
				}
			}
		})
	}
}

// TestOpenDoltProbeRefusesANonPort pins that the real opener rejects a port
// string before sql.Open builds anything: "x" names no TCP port, so no handle
// comes back and no dial is possible.
func TestOpenDoltProbeRefusesANonPort(t *testing.T) {
	t.Parallel()
	conn, err := openDoltProbe("x")
	if err == nil {
		t.Fatal(`openDoltProbe("x") = nil error, want a refusal`)
	}
	if conn != nil {
		t.Fatalf(`openDoltProbe("x") returned a connection alongside the refusal %v`, err)
	}
	if !strings.Contains(err.Error(), "is not a TCP port") {
		t.Errorf(`openDoltProbe("x") error = %q, want it to say "is not a TCP port"`, err)
	}
}
