package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// sweepHoldFileName names the sweep hold inside the update state directory.
const sweepHoldFileName = "sweep-hold.json"

// SweepHoldMax is the longest window a sweep hold may cover, Since to Until.
const SweepHoldMax = 4 * time.Hour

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

// WriteSweepHold records h as the sweep hold. It refuses a blank owner or
// reason, an Until not after Since, not after now, or more than SweepHoldMax
// after Since, an unexpired hold already there from any owner, and a file it
// cannot read or parse, leaving the file as it was. An expired hold is
// removed and overwritten.
func WriteSweepHold(townRoot string, h SweepHold) error {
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
	if _, ok, err := ReadSweepHold(townRoot, now); err != nil {
		return err
	} else if ok {
		return errors.New("write sweep hold: a hold is already set")
	}
	dir := Dir(townRoot)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create update state directory %s: %w", dir, err)
	}
	path := sweepHoldPath(townRoot)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove expired sweep hold %s: %w", path, err)
	}
	return writeSweepHoldFile(path, data, func(path string) (io.WriteCloser, error) {
		return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	})
}

// writeSweepHoldFile creates the file with create, writes data, and removes
// the file when the write or close fails.
func writeSweepHoldFile(path string, data []byte, create func(string) (io.WriteCloser, error)) error {
	f, err := create(path)
	if err != nil {
		return fmt.Errorf("create sweep hold %s: %w", path, err)
	}
	_, werr := f.Write(append(data, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return errors.Join(fmt.Errorf("write sweep hold %s: %w", path, werr), os.Remove(path))
	}
	return nil
}

// ReadSweepHold returns the sweep hold and whether it is active at now. A
// missing file or a hold whose Until is at or before now is absent with no
// error; an unreadable or unparseable file is an error, never absent.
func ReadSweepHold(townRoot string, now time.Time) (SweepHold, bool, error) {
	path := sweepHoldPath(townRoot)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return SweepHold{}, false, nil
	}
	if err != nil {
		return SweepHold{}, false, fmt.Errorf("read sweep hold %s: %w", path, err)
	}
	var h SweepHold
	if err := json.Unmarshal(data, &h); err != nil {
		return SweepHold{}, false, fmt.Errorf("parse sweep hold %s: %w", path, err)
	}
	if !h.Until.After(now) {
		return SweepHold{}, false, nil
	}
	return h, true, nil
}

// RemoveSweepHold removes the sweep hold file and reports whether one was there.
func RemoveSweepHold(townRoot string) (bool, error) {
	path := sweepHoldPath(townRoot)
	err := os.Remove(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("remove sweep hold %s: %w", path, err)
	}
	return err == nil, nil
}
