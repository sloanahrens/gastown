package tiersweep

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dockerEventLine is one engine event a fake read writes.
const dockerEventLine = "{\"Action\":\"die\"}\n"

// errDiskFull stands in for a log the run cannot write.
var errDiskFull = errors.New("no space left on device")

// engineCase is one fake run's host knobs: the engine address, whether a
// ticker starts, the docker exit code, and a write or append the log fails.
type engineCase struct {
	addr       string
	tick       bool
	dockerCode int
	writeErr   error
	appendErr  error
}

// engineRun runs the integration tier over a fake repository with c's knobs and
// returns the exit code, stderr, log directory, tick interval and docker reads.
func engineRun(t *testing.T, c engineCase) (int, string, string, time.Duration, int) {
	t.Helper()
	var every time.Duration
	reads := 0
	s, errw := newIntegration(t, baseRepo(), &fakeTier{}, "", "")
	s.Exec = func(_ string, _ []string, argv []string, w io.Writer) int {
		if argv[0] != "docker" {
			return 0
		}
		reads++
		if c.dockerCode != 0 {
			return c.dockerCode
		}
		// A writer error is the 127 ProcessExec reports, so the row covers it.
		if _, err := io.WriteString(w, dockerEventLine); err != nil {
			return 127
		}
		return 0
	}
	host := ProcessHost
	host.Env = func(string) string { return c.addr }
	if c.tick {
		host.Tick = func(d time.Duration) (<-chan time.Time, func()) {
			every = d
			return make(chan time.Time), func() {}
		}
	} else {
		host.Tick = nil
	}
	if c.writeErr != nil {
		host.WriteFile = func(string, []byte, fs.FileMode) error { return c.writeErr }
	}
	if c.appendErr != nil {
		host.AppendFile = func(string, []byte) error { return c.appendErr }
	}
	code := runTiers(s, []string{TierIntegration}, io.Discard, errw, host)
	return code, errw.String(), s.Opts.LogDir, every, reads
}

// TestSweepRecordsDockerEventsOnlyWithDockerHost: an integration run writes the
// engine's events into engine-events.log on 5 s ticks only when the engine's
// address and a ticker are both there (gt-5bbmmm).
func TestSweepRecordsDockerEventsOnlyWithDockerHost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		c    engineCase
		want bool
	}{
		{"engine address and ticker", engineCase{addr: "tcp://engine:2375", tick: true}, true},
		{"no engine address", engineCase{tick: true}, false},
		{"no ticker", engineCase{addr: "tcp://engine:2375"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, logDir, every, reads := engineRun(t, tc.c)
			data, err := os.ReadFile(filepath.Join(logDir, engineEventsLog))
			if got := err == nil; got != tc.want {
				t.Fatalf("engine-events.log present = %v (err %v); want %v", got, err, tc.want)
			}
			if !tc.want {
				if reads != 0 {
					t.Fatalf("docker events read %d times; want 0", reads)
				}
				return
			}
			if string(data) != dockerEventLine || every != 5*time.Second {
				t.Fatalf("log = %q, ticker every %v; want %q, 5s", data, every, dockerEventLine)
			}
		})
	}
}

// TestSweepDockerEventsFailureNeverChangesTheResult: a failed read, a failed
// log write and an unopenable log are each named once on stderr and leave the
// tier's exit code where the same run without the engine has it (gt-5bbmmm).
func TestSweepDockerEventsFailureNeverChangesTheResult(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		c     engineCase
		reads int
	}{
		{"failed read", engineCase{addr: "tcp://engine:2375", tick: true, dockerCode: 1}, 1},
		{"failed log write", engineCase{addr: "tcp://engine:2375", tick: true, appendErr: errDiskFull}, 1},
		{"unopenable log", engineCase{addr: "tcp://engine:2375", tick: true, writeErr: errDiskFull}, 0},
	}
	base, _, _, _, _ := engineRun(t, engineCase{tick: true})
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stderr, _, _, reads := engineRun(t, tc.c)
			if code != base {
				t.Fatalf("failed engine events changed the exit: %d with the engine, %d without", code, base)
			}
			if n := strings.Count(stderr, "engine events"); n != 1 {
				t.Fatalf("stderr names the failed engine events %d times; want 1:\n%s", n, stderr)
			}
			if reads != tc.reads {
				t.Fatalf("docker events read %d times; want %d", reads, tc.reads)
			}
		})
	}
}
