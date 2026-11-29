package squashrehearsal

import (
	"context"
	"database/sql"
	"errors"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// ProveOrClose keeps db open only on a proven scratch server; otherwise it closes db and returns the proof error joined with the close error.
func ProveOrClose(ctx context.Context, db *sql.DB, token string) error {
	db.SetMaxOpenConns(1)
	if err := ProveScratch(ctx, doltsquash.SQLExec{Conn: db}, token); err != nil {
		return errors.Join(err, db.Close())
	}
	return nil
}
