package daemon

import (
	"bytes"
	"errors"
	"io/fs"
	"log"
	"strings"
	"testing"
)

// hmSkewInHandDaemon is a daemon over a temp checkout whose pins file place
// writes, with its log recorded and a live context for the pin read.
func hmSkewInHandDaemon(t *testing.T, place func(*testing.T, string)) (*Daemon, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	d := skewPinnedDaemon(t, place, nil)
	d.logger = log.New(&logs, "", 0)
	d.ctx = t.Context()
	return d, &logs
}

// TestHMSkewInHandLandedPin: a behind reading whose pin on main names a commit
// other than the installed hm comes back not behind, and the line naming the
// pinned short sha is logged once over two calls on one daemon. A second daemon
// has its own latch, so one call on it logs the line again.
func TestHMSkewInHandLandedPin(t *testing.T) {
	t.Parallel()
	r := hmSkewReading{installed: strings.Repeat("1", 40), remote: strings.Repeat("2", 40), behind: true}
	short := pinsReadHMCommit[:8]
	d, logs := hmSkewInHandDaemon(t, writePinsFile(pinsReadFixture(pinsReadPinURL)))
	for i := 0; i < 2; i++ {
		got := d.hmSkewInHand(r)
		if got.behind || got.err != nil || got.installed != r.installed || got.remote != r.remote {
			t.Fatalf("call %d: hmSkewInHand = %+v, want not behind, no error and the same shas", i+1, got)
		}
	}
	if n := strings.Count(logs.String(), short); n != 1 {
		t.Errorf("the log names the pinned short sha %s %d times, want once:\n%s", short, n, logs.String())
	}
	d2, logs2 := hmSkewInHandDaemon(t, writePinsFile(pinsReadFixture(pinsReadPinURL)))
	if got := d2.hmSkewInHand(r); got.behind || got.err != nil {
		t.Fatalf("second daemon: hmSkewInHand = %+v, want not behind and no error", got)
	}
	if n := strings.Count(logs2.String(), short); n != 1 {
		t.Errorf("second daemon logs the pinned short sha %s %d times, want once:\n%s", short, n, logs2.String())
	}
}

// TestHMSkewInHandPassesThrough: a pin at the installed commit, a reading not
// behind and a reading with an error come back unchanged with nothing logged;
// an unreadable pins file gives a reading with that error and not behind.
func TestHMSkewInHandPassesThrough(t *testing.T) {
	t.Parallel()
	in, remote := strings.Repeat("1", 40), strings.Repeat("2", 40)
	readErr := errors.New("hm reading failed")
	for _, tc := range []struct {
		name string
		r    hmSkewReading
	}{
		{"pin at installed", hmSkewReading{installed: pinsReadHMCommit, remote: remote, behind: true}},
		{"not behind", hmSkewReading{installed: in, remote: remote}},
		{"reading with an error", hmSkewReading{installed: in, remote: remote, err: readErr}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, logs := hmSkewInHandDaemon(t, writePinsFile(pinsReadFixture(pinsReadPinURL)))
			if got := d.hmSkewInHand(tc.r); got != tc.r {
				t.Errorf("hmSkewInHand = %+v, want %+v unchanged", got, tc.r)
			}
			if logs.Len() != 0 {
				t.Errorf("hmSkewInHand logged %q, want nothing", logs.String())
			}
		})
	}
	t.Run("unreadable pins file", func(t *testing.T) {
		t.Parallel()
		d, logs := hmSkewInHandDaemon(t, nil)
		got := d.hmSkewInHand(hmSkewReading{installed: in, remote: remote, behind: true})
		if !errors.Is(got.err, fs.ErrNotExist) {
			t.Errorf("hmSkewInHand error = %v, want it to wrap %v", got.err, fs.ErrNotExist)
		}
		if got.behind || got.installed != in || got.remote != remote {
			t.Errorf("hmSkewInHand = %+v, want not behind and the shas kept", got)
		}
		if logs.Len() != 0 {
			t.Errorf("hmSkewInHand logged %q, want nothing", logs.String())
		}
	})
}
