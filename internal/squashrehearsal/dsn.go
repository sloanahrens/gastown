package squashrehearsal

import (
	"fmt"
	"time"
)

// dsnConnectTimeout bounds dialing and dsnWriteTimeout one statement's send;
// a read is bounded by the run's own MaxRuntime.
const dsnConnectTimeout, dsnWriteTimeout = 5 * time.Second, 30 * time.Second

// DSN returns the connection string Config's target is dialed with: no
// password, and no parseTime, because the engine reads dates as text.
func DSN(c Config) string {
	return fmt.Sprintf("root@tcp(%s)/%s?timeout=%s&readTimeout=%s&writeTimeout=%s",
		c.Target.Addr, c.Target.Database, dsnConnectTimeout, c.MaxRuntime, dsnWriteTimeout)
}
