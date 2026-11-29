package squashrehearsal

import (
	"context"
	"database/sql"
	"io"
	"time"

	_ "github.com/go-sql-driver/mysql" // the driver Open sends main's statements over
	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/doltsquash"
)

// BDTickInterval is how often the production traffic ticker fires at main.
const BDTickInterval = 2 * time.Second

// LiveEnv is the production Env: the MySQL driver, the real clock and sleeper,
// a traffic ticker, a bd runner over bdCommand, and doltsquash's own Run,
// Retain and RecordBefore. TestSquashRehearseLiveEnv compares the function
// identities of Run, Retain and Record, so a wrapper is not accepted there.
func LiveEnv() Env {
	clock := clockwork.NewRealClock()
	return Env{
		Open: func(dsn string) (*sql.DB, error) {
			return sql.Open("mysql", dsn)
		},
		Clock:   clock,
		Sleeper: clock,
		BDTicks: func() (<-chan time.Time, func()) {
			ticker := time.NewTicker(BDTickInterval)
			return ticker.C, ticker.Stop
		},
		BDProgram: func(path string) BDRunner {
			return func(ctx context.Context, env []string, dir string, args ...string) ([]byte, error) {
				cmd := bdCommand(ctx, path, env, dir, args)
				// Output captures stderr into the ExitError when Stderr is nil,
				// which would put bd's output in a returned error.
				cmd.Stderr = io.Discard
				return cmd.Output()
			}
		},
		Run:    doltsquash.Run,
		Retain: doltsquash.Retain,
		Record: doltsquash.RecordBefore,
	}
}
