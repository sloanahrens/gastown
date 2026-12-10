package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/dispatch"
)

// writeHostDaemonStarts gives the host town a daemon log holding two "Daemon
// starting" lines, the shape a live town's log has when the seed stream copies it
// whole.
func writeHostDaemonStarts(t *testing.T, town string) {
	t.Helper()
	writeProfileFile(t, filepath.Join(town, "daemon", "daemon.log"),
		"2026/12/09 10:00:00 Daemon starting\n2026/12/09 18:00:00 Daemon starting\n")
}

// TestTownStateSeedRehearsalRemovesTheDaemonLog: a rehearsal seed removes the
// daemon log the stream copied from the host, so the pod's day-one check reads only
// the starts the pod writes, and prints the removal before it places the dispatch
// hold. A removal that fails leaves the claim partial and names the daemon log; a
// host with no log is not an error. The cut-over form keeps the log, which its
// day-one checks read from the cut-over.
func TestTownStateSeedRehearsalRemovesTheDaemonLog(t *testing.T) {
	t.Parallel()
	const logRel = "daemon/daemon.log"
	const removedLine = "daemon log " + logRel + " removed from claim " + seedClaim
	const holdLine = "dispatch hold " + dispatch.HoldFileName + " placed in claim"

	t.Run("rehearsal", func(t *testing.T) {
		t.Parallel()
		town := cutoverTown(t)
		writeHostDaemonStarts(t, town)
		env, fv, _ := flagPathSession(t, town, true)
		var out bytes.Buffer
		env.out = &out
		if err := runTownStateSeedIn(env); err != nil {
			t.Fatalf("rehearsal seed: %v\n%s", err, out.String())
		}
		if _, err := os.Stat(filepath.Join(fv.dir, filepath.FromSlash(logRel))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the claim holds the daemon log after the rehearsal (stat %v)", err)
		}
		text := out.String()
		removed := strings.Index(text, removedLine)
		held := strings.Index(text, holdLine)
		if removed < 0 || held < 0 || removed > held {
			t.Errorf("output does not print the removal before the dispatch hold (removal %d, hold %d):\n%s", removed, held, text)
		}
	})

	t.Run("removal fails", func(t *testing.T) {
		t.Parallel()
		town := cutoverTown(t)
		writeHostDaemonStarts(t, town)
		env, fv, _ := flagPathSession(t, town, true)
		var out bytes.Buffer
		env.out = &out
		fv.rmErr = errors.New("rm refused")
		err := runTownStateSeedIn(env)
		if err == nil || !strings.Contains(err.Error(), "the claim "+seedClaim+" is partial and not to be used") || !strings.Contains(err.Error(), "removing the daemon log") {
			t.Fatalf("rehearsal seed = %v, want the claim named partial and the daemon log named\n%s", err, out.String())
		}
	})

	t.Run("host has no log", func(t *testing.T) {
		t.Parallel()
		town := cutoverTown(t)
		env, _, _ := flagPathSession(t, town, true)
		var out bytes.Buffer
		env.out = &out
		if _, err := os.Stat(filepath.Join(town, filepath.FromSlash(logRel))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the host holds a daemon log before the run (stat %v), so the row proves nothing", err)
		}
		if err := runTownStateSeedIn(env); err != nil {
			t.Fatalf("a rehearsal whose host has no daemon log was refused: %v\n%s", err, out.String())
		}
	})

	t.Run("cut-over form keeps the log", func(t *testing.T) {
		t.Parallel()
		town := cutoverTown(t)
		writeHostDaemonStarts(t, town)
		env, fv, _, out := cutoverSession(t, town)
		if err := runTownStateSeedIn(env); err != nil {
			t.Fatalf("live seed: %v\n%s", err, out.String())
		}
		got, err := os.ReadFile(filepath.Join(fv.dir, filepath.FromSlash(logRel)))
		if err != nil {
			t.Fatalf("the claim holds no daemon log after the live copy: %v", err)
		}
		if want := hostFileText(t, town, logRel); string(got) != want {
			t.Errorf("the claim's daemon log = %q, want the host's %q", got, want)
		}
	})
}
