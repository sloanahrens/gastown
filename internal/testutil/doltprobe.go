package testutil

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"

	_ "github.com/go-sql-driver/mysql" // driver for openDoltProbe
)

// doltProbeDeadline is the deadline the caller gives ctx for one probe: the
// same 10s bd allows a read to take. It is the probe's own and changes no
// existing timeout.
const doltProbeDeadline = 10 * time.Second

// doltProbeConn is the part of a database handle one probe uses, so a test
// scripts the connection instead of opening a socket. *sql.DB satisfies it.
type doltProbeConn interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	Close() error
}

// probeDoltServer asks the Dolt server on port one bounded question, SELECT 1,
// so a caller learns whether it answers rather than whether a port is open.
// open is the seam: the real opener builds a handle, a test scripts the
// connection. The connection is closed on every path so a probe leaks nothing.
func probeDoltServer(ctx context.Context, port string, open func(port string) (doltProbeConn, error)) error {
	conn, err := open(port)
	if err != nil {
		return fmt.Errorf("probe Dolt server on port %q: %w", port, err)
	}
	if conn == nil {
		return fmt.Errorf("probe Dolt server on port %q: opener returned no connection", port)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "SELECT 1"); err != nil {
		return fmt.Errorf("probe Dolt server on port %q: %w", port, err)
	}
	return nil
}

// openDoltProbe builds the handle probeDoltServer's real caller passes, with
// the driver and credentials doltpool.go uses for 127.0.0.1. sql.Open dials
// nothing, so a successful return means only that the DSN parses.
func openDoltProbe(port string) (doltProbeConn, error) {
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return nil, fmt.Errorf("%q is not a TCP port", port)
	}
	return sql.Open("mysql", fmt.Sprintf("root:@tcp(127.0.0.1:%s)/?timeout=30s", port))
}
