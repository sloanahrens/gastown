package squashrehearsal

import (
	"context"
	"database/sql"
)

// Opener opens a connection to dsn.
type Opener func(dsn string) (*sql.DB, error)

// Connect opens DSN(c) only after CheckTarget and returns the handle only when
// ProveOrClose accepts it. On any refusal it returns a nil handle with the error.
func Connect(ctx context.Context, c Config, open Opener) (*sql.DB, error) {
	if err := CheckTarget(c.Target); err != nil {
		return nil, err
	}
	db, err := open(DSN(c))
	if err != nil {
		return nil, err
	}
	if err := ProveOrClose(ctx, db, c.Target.Token); err != nil {
		return nil, err
	}
	return db, nil
}
