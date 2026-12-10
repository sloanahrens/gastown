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

// TestTownStateSeedRehearsalPlacesTheDispatchHold: a rehearsal seed places the
// empty dispatch hold the live copy places, mode 0600, at the claim's town root,
// reports it, and rewrites the state record after it and before the settings step.
// A hold that does not reach the claim, or that the claim does not hold
// afterwards, fails the rehearsal as partial and is removed. The cut-over form
// still places the hold before its state record, and a rehearsal needs no hold on
// the host.
func TestTownStateSeedRehearsalPlacesTheDispatchHold(t *testing.T) {
	t.Parallel()
	const holdLine = "dispatch hold " + dispatch.HoldFileName + " placed in claim"
	const recordLine = "daemon state record written into claim " + seedClaim

	t.Run("rehearsal", func(t *testing.T) {
		t.Parallel()
		town := cutoverTown(t)
		writeHostStateRecord(t, town, seedHostStateRecord)
		env, fv, _ := flagPathSession(t, town, true)
		var out bytes.Buffer
		env.out = &out
		if err := runTownStateSeedIn(env); err != nil {
			t.Fatalf("rehearsal seed: %v\n%s", err, out.String())
		}
		assertClaimHold(t, fv.dir, out.String())
		text := out.String()
		held := strings.Index(text, holdLine)
		recorded := strings.Index(text, recordLine)
		settings := strings.Index(text, "(the rehearsal's own copy)")
		if held < 0 || recorded < 0 || settings < 0 || !(held < recorded && recorded < settings) {
			t.Errorf("output order is not the hold, then the state record, then the settings step (hold %d, record %d, settings %d):\n%s", held, recorded, settings, text)
		}
	})

	t.Run("stream fails", func(t *testing.T) {
		t.Parallel()
		town := cutoverTown(t)
		env, fv, kube := flagPathSession(t, town, true)
		var out bytes.Buffer
		env.out = &out
		// The dispatch hold is the first stream a rehearsal sends.
		kube.failSettingsCall = 1
		err := runTownStateSeedIn(env)
		if err == nil || !strings.Contains(err.Error(), "partial") || !strings.Contains(err.Error(), "stream the dispatch hold") {
			t.Fatalf("rehearsal seed = %v, want the claim partial and the hold stream named\n%s", err, out.String())
		}
		if _, statErr := os.Stat(filepath.Join(fv.dir, dispatch.HoldFileName)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("the claim still holds the dispatch hold (stat %v)", statErr)
		}
	})

	t.Run("claim holds other bytes", func(t *testing.T) {
		t.Parallel()
		town := cutoverTown(t)
		env, fv, kube := flagPathSession(t, town, true)
		var out bytes.Buffer
		env.out = &out
		kube.onSettingsCall = func(n int, dir string) {
			if n == 1 {
				writeProfileFile(t, filepath.Join(dir, dispatch.HoldFileName), "x\n")
			}
		}
		err := runTownStateSeedIn(env)
		if err == nil || !strings.Contains(err.Error(), "partial") || !strings.Contains(err.Error(), "does not hold the dispatch hold") {
			t.Fatalf("rehearsal seed = %v, want the claim partial and the held bytes refused\n%s", err, out.String())
		}
		if _, statErr := os.Stat(filepath.Join(fv.dir, dispatch.HoldFileName)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("the claim still holds the dispatch hold (stat %v)", statErr)
		}
	})

	t.Run("cut-over form unchanged", func(t *testing.T) {
		t.Parallel()
		town := cutoverTown(t)
		writeHostStateRecord(t, town, seedHostStateRecord)
		env, fv, _, out := cutoverSession(t, town)
		if err := runTownStateSeedIn(env); err != nil {
			t.Fatalf("live seed: %v\n%s", err, out.String())
		}
		assertClaimHold(t, fv.dir, out.String())
		text := out.String()
		held := strings.Index(text, holdLine)
		recorded := strings.Index(text, recordLine)
		if held < 0 || recorded < 0 || recorded < held {
			t.Errorf("the live copy does not place the hold before its state record (hold %d, record %d):\n%s", held, recorded, text)
		}
	})

	t.Run("rehearsal needs no host hold", func(t *testing.T) {
		t.Parallel()
		town := cutoverTown(t)
		if _, err := os.Stat(filepath.Join(town, dispatch.HoldFileName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the host holds a dispatch hold before the run (stat %v), so the row proves nothing", err)
		}
		env, fv, _ := flagPathSession(t, town, true)
		var out bytes.Buffer
		env.out = &out
		if err := runTownStateSeedIn(env); err != nil {
			t.Fatalf("a rehearsal without a host hold was refused: %v\n%s", err, out.String())
		}
		assertClaimHold(t, fv.dir, out.String())
	})
}

// assertClaimHold fails unless dir holds the empty dispatch hold at mode 0600 and
// text reports it.
func assertClaimHold(t *testing.T, dir, text string) {
	t.Helper()
	info, err := os.Stat(filepath.Join(dir, dispatch.HoldFileName))
	if err != nil {
		t.Fatalf("the claim has no dispatch hold: %v\n%s", err, text)
	}
	if info.Size() != 0 {
		t.Errorf("dispatch hold has %d bytes, want an empty file", info.Size())
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("dispatch hold mode = %o, want 0600", perm)
	}
	if !strings.Contains(text, "dispatch hold "+dispatch.HoldFileName+" placed in claim") {
		t.Errorf("output does not report the dispatch hold:\n%s", text)
	}
}
