package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/steveyegge/gastown/internal/atomicfile"
)

// sweepHoldFileName names the sweep hold inside the update state directory.
const sweepHoldFileName = "sweep-hold.json"

// sweepHoldLockName names the flock WriteSweepHold and RemoveSweepHold take so
// two writers never both see an expired hold and delete each other's fresh one.
const sweepHoldLockName = "sweep-hold.lock"

// SweepHoldMax is the longest window a sweep hold may cover, Since to Until.
const SweepHoldMax = 4 * time.Hour

// ErrSweepHoldLocked reports a sweep hold write or remove while another holds
// the sweep hold lock.
var ErrSweepHoldLocked = errors.New("another sweep hold write is in progress")

// errSweepHoldBoundPassed marks a broken sweep hold file whose mtime bound has
// passed, so WriteSweepHold may replace it.
var errSweepHoldBoundPassed = errors.New("sweep hold bound passed")

// SweepHold is a named, time-limited hold on the start of tier sweeps.
type SweepHold struct {
	Reason string    `json:"reason"`
	Owner  string    `json:"owner"`
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
}

func sweepHoldPath(townRoot string) string {
	return filepath.Join(Dir(townRoot), sweepHoldFileName)
}

// lockSweepHold takes the exclusive sweep hold flock without waiting. A lock
// another writer holds is ErrSweepHoldLocked. The caller releases unlock.
func lockSweepHold(townRoot string) (func(), error) {
	lockPath := filepath.Join(Dir(townRoot), sweepHoldLockName)
	fl := flock.New(lockPath)
	ok, err := fl.TryLock()
	if err != nil {
		return nil, fmt.Errorf("lock sweep hold %s: %w", lockPath, err)
	}
	if !ok {
		return nil, ErrSweepHoldLocked
	}
	return func() { _ = fl.Unlock() }, nil
}

// WriteSweepHold records h as the sweep hold. It refuses a blank owner or
// reason, an Until not after Since, not after now, or more than SweepHoldMax
// after Since, an unexpired hold already there from any owner, and a file it
// cannot read or parse inside its bound or cannot examine, leaving the file
// as it was. It holds the sweep hold lock across the read, check and write,
// refuses with ErrSweepHoldLocked when another holds it, and replaces an
// expired hold or a file whose bound has passed atomically.
func WriteSweepHold(townRoot string, h SweepHold) error {
	return writeSweepHold(townRoot, h, atomicfile.WriteFile, lockSweepHold)
}

// writeSweepHold is WriteSweepHold with the file write and the lock injected
// so a test can drive a failed write or a failed lock without a read-only
// directory or a directory at the lock path.
func writeSweepHold(townRoot string, h SweepHold, write func(string, []byte, os.FileMode) error, lock func(string) (func(), error)) error {
	if strings.TrimSpace(h.Reason) == "" {
		return errors.New("write sweep hold: empty reason")
	}
	if strings.TrimSpace(h.Owner) == "" {
		return errors.New("write sweep hold: empty owner")
	}
	now := time.Now()
	if !h.Until.After(h.Since) {
		return errors.New("write sweep hold: Until not after Since")
	}
	if !h.Until.After(now) {
		return errors.New("write sweep hold: Until is already past")
	}
	if h.Until.Sub(h.Since) > SweepHoldMax {
		return fmt.Errorf("write sweep hold: window exceeds %s", SweepHoldMax)
	}
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return fmt.Errorf("encode sweep hold: %w", err)
	}
	dir := Dir(townRoot)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create update state directory %s: %w", dir, err)
	}
	unlock, err := lock(townRoot)
	if err != nil {
		return err
	}
	defer unlock()
	_, ok, err := ReadSweepHold(townRoot, now)
	if err != nil && !errors.Is(err, errSweepHoldBoundPassed) {
		return err
	}
	if ok {
		return errors.New("write sweep hold: a hold is already set")
	}
	path := sweepHoldPath(townRoot)
	if err := write(path, append(data, '\n'), fileMode); err != nil {
		return fmt.Errorf("write sweep hold %s: %w", path, err)
	}
	return nil
}

// ReadSweepHold returns the sweep hold and whether it is active at now, with
// Until capped at Since plus SweepHoldMax. A missing file or capped Until at
// or before now is absent. An unreadable or unparseable file errors, held
// SweepHoldMax after its mtime or absent once past it; a file whose stat
// fails errors and is absent.
func ReadSweepHold(townRoot string, now time.Time) (SweepHold, bool, error) {
	path := sweepHoldPath(townRoot)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return SweepHold{}, false, nil
	}
	if err != nil {
		return brokenSweepHold(path, now, fmt.Errorf("read sweep hold %s: %w", path, err))
	}
	var h SweepHold
	if err := json.Unmarshal(data, &h); err != nil {
		return brokenSweepHold(path, now, fmt.Errorf("parse sweep hold %s: %w", path, err))
	}
	if end := h.Since.Add(SweepHoldMax); h.Until.After(end) {
		h.Until = end
	}
	if !h.Until.After(now) {
		return SweepHold{}, false, nil
	}
	return h, true, nil
}

// brokenSweepHold returns the error with a hold ending at the file's
// modification time plus SweepHoldMax, or absent once past it or unstatable.
func brokenSweepHold(path string, now time.Time, err error) (SweepHold, bool, error) {
	info, statErr := os.Stat(path)
	if statErr != nil {
		return SweepHold{}, false, errors.Join(err, fmt.Errorf("stat sweep hold %s: %w", path, statErr))
	}
	end := info.ModTime().Add(SweepHoldMax)
	if !end.After(now) {
		return SweepHold{}, false, errors.Join(err, errSweepHoldBoundPassed)
	}
	return SweepHold{Since: info.ModTime(), Until: end}, true, err
}

// RemoveSweepHold removes the sweep hold file and reports whether one was
// there. It holds the sweep hold lock across the removal and refuses with
// ErrSweepHoldLocked when another holds it. A missing state directory has no
// hold and returns (false, nil).
func RemoveSweepHold(townRoot string) (bool, error) {
	return removeSweepHold(townRoot, lockSweepHold)
}

// removeSweepHold is RemoveSweepHold with the lock injected so a test can
// drive a failed lock without a directory at the lock path.
func removeSweepHold(townRoot string, lock func(string) (func(), error)) (bool, error) {
	unlock, err := lock(townRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer unlock()
	path := sweepHoldPath(townRoot)
	err = os.Remove(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("remove sweep hold %s: %w", path, err)
	}
	return err == nil, nil
}
