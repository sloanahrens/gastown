package squashrehearsal

import (
	"database/sql"

	_ "github.com/go-sql-driver/mysql" // the driver Open sends main's statements over
	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/doltsquash"
)

// LiveEnv is the production Env: the MySQL driver, the real clock and sleeper,
// and doltsquash's own Run, Retain and RecordBefore. TestSquashRehearseLiveEnv
// compares the function identities, so a wrapper is not accepted.
func LiveEnv() Env {
	clock := clockwork.NewRealClock()
	return Env{
		Open: func(dsn string) (*sql.DB, error) {
			return sql.Open("mysql", dsn)
		},
		Clock:   clock,
		Sleeper: clock,
		Run:     doltsquash.Run,
		Retain:  doltsquash.Retain,
		Record:  doltsquash.RecordBefore,
	}
}
