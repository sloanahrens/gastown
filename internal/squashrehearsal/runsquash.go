package squashrehearsal

import (
	"context"
	"database/sql"
	"time"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// squashInput is the run input the proven handle carries: the Dolt seam over
// it, a server marker over the same seam, the caller's clock and sleeper, and
// the cut that leaves c.KeepDays of history unsquashed.
func squashInput(ctx context.Context, c Config, db *sql.DB, clock doltsquash.Clock, sleeper doltsquash.Sleeper) doltsquash.RunInput {
	exec := doltsquash.SQLExec{Conn: db}
	now := clock.Now()
	return doltsquash.RunInput{
		Exec:    exec,
		Marker:  &ServerMarker{Ctx: ctx, Exec: exec},
		Clock:   clock,
		Sleeper: sleeper,
		Cut:     now.Add(-time.Duration(c.KeepDays) * 24 * time.Hour),
	}
}
