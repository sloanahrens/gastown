package squashrehearsal

import (
	"testing"
	"time"
)

// TestSquashRehearseDSN pins the exact connection string, including the run's
// MaxRuntime as readTimeout and no password or parseTime.
func TestSquashRehearseDSN(t *testing.T) {
	t.Parallel()
	cfg := Config{Target: Target{Addr: "127.0.0.1:3308", Database: "rehearsal_1"}, MaxRuntime: 90 * time.Second}
	want := "root@tcp(127.0.0.1:3308)/rehearsal_1?timeout=5s&readTimeout=1m30s&writeTimeout=30s"
	if got := DSN(cfg); got != want {
		t.Fatalf("DSN(%+v) = %q, want %q", cfg, got, want)
	}
}
