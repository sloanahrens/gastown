package squashrehearsal

import (
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// TestSquashRehearseLiveEnv holds LiveEnv to every seam being the production
// function: Run, Retain and Record are doltsquash's own, Open, Clock, Sleeper,
// BDTicks and BDProgram are set, BDTicks' stop can be called, and Open opens a
// valid DSN (sql.Open parses, never dials).
func TestSquashRehearseLiveEnv(t *testing.T) {
	t.Parallel()
	live := LiveEnv()
	seams := []struct {
		name       string
		production bool
	}{
		{"Open", live.Open != nil},
		{"Clock", live.Clock != nil},
		{"Sleeper", live.Sleeper != nil},
		{"BDTicks", live.BDTicks != nil},
		{"BDProgram", live.BDProgram != nil},
		{"Run", reflect.ValueOf(live.Run).Pointer() == reflect.ValueOf(doltsquash.Run).Pointer()},
		{"Retain", reflect.ValueOf(live.Retain).Pointer() == reflect.ValueOf(doltsquash.Retain).Pointer()},
		{"Record", reflect.ValueOf(live.Record).Pointer() == reflect.ValueOf(doltsquash.RecordBefore).Pointer()},
	}
	for _, seam := range seams {
		if !seam.production {
			t.Fatalf("LiveEnv does not set %s to the production function", seam.name)
		}
	}
	ticks, stopTicks := live.BDTicks()
	if ticks == nil {
		t.Fatal("LiveEnv's BDTicks returns no channel")
	}
	stopTicks()
	db, err := live.Open("root@tcp(127.0.0.1:1)/rehearsal?timeout=1s")
	if err != nil {
		t.Fatalf("Open a valid dsn: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
