package doltsquash

import (
	"context"
	"database/sql"
)

// Queryer is the query method SQLExec sends through; *sql.DB and *sql.Conn satisfy it.
type Queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// SQLExec is Exec over one database's connection: one statement per call, its
// rows read by ScanRows.
type SQLExec struct {
	Conn Queryer
}

// Exec runs one statement and returns the rows it produced.
func (e SQLExec) Exec(ctx context.Context, statement string) (Rows, error) {
	rows, err := e.Conn.QueryContext(ctx, statement)
	if err != nil {
		return Rows{}, err
	}
	defer rows.Close()
	return ScanRows(rows)
}
