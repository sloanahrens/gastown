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

// rollHoldFileName names the roll hold inside the update state directory.
const rollHoldFileName = "roll-hold.json"

// RollHold is a named hold on update rolls: a person at a deployer sitting
// sets it to stop the update patrol.
type RollHold struct {
	Reason string    `json:"reason"`
	Owner  string    `json:"owner"`
	Since  time.Time `json:"since"`
}

// rollHoldPath is roll-hold.json inside Dir(townRoot).
func rollHoldPath(townRoot string) string {
	return filepath.Join(Dir(townRoot), rollHoldFileName)
}

// WriteRollHold records h as the roll hold. It refuses an empty reason or
// owner and a hold already there, leaving any existing hold in place.
func WriteRollHold(townRoot string, h RollHold) error {
	if strings.TrimSpace(h.Reason) == "" {
		return errors.New("write roll hold: empty reason")
	}
	if strings.TrimSpace(h.Owner) == "" {
		return errors.New("write roll hold: empty owner")
	}
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return fmt.Errorf("encode roll hold: %w", err)
	}
	dir := Dir(townRoot)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create update state directory %s: %w", dir, err)
	}
	return writeRollHoldFile(rollHoldPath(townRoot), data, func(path string) (io.WriteCloser, error) {
		return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	})
}

// writeRollHoldFile creates the roll hold file with create and writes data to
// it, removing the file when the write or close fails so no partial hold stays.
func writeRollHoldFile(path string, data []byte, create func(path string) (io.WriteCloser, error)) error {
	f, err := create(path)
	if err != nil {
		return fmt.Errorf("create roll hold %s: %w", path, err)
	}
	_, werr := f.Write(append(data, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return errors.Join(fmt.Errorf("write roll hold %s: %w", path, werr), os.Remove(path))
	}
	return nil
}

// ReadRollHold returns the roll hold and whether one exists. An absent file is
// reported as absent with no error; an unreadable, unparseable or blank record
// is an error, never absent.
func ReadRollHold(townRoot string) (RollHold, bool, error) {
	path := rollHoldPath(townRoot)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return RollHold{}, false, nil
	}
	if err != nil {
		return RollHold{}, false, fmt.Errorf("read roll hold %s: %w", path, err)
	}
	var h RollHold
	if err := json.Unmarshal(data, &h); err != nil {
		return RollHold{}, false, fmt.Errorf("parse roll hold %s: %w", path, err)
	}
	if strings.TrimSpace(h.Reason) == "" {
		return RollHold{}, false, fmt.Errorf("read roll hold %s: blank reason", path)
	}
	if strings.TrimSpace(h.Owner) == "" {
		return RollHold{}, false, fmt.Errorf("read roll hold %s: blank owner", path)
	}
	return h, true, nil
}

// RemoveRollHold removes the roll hold and reports whether one was there.
func RemoveRollHold(townRoot string) (bool, error) {
	path := rollHoldPath(townRoot)
	err := os.Remove(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("remove roll hold %s: %w", path, err)
	}
	return err == nil, nil
}
