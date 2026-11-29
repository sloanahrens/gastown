package squashrehearsal

import (
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// record is one run-record line: when, what kind of fact, and its data.
type record struct {
	At   string `json:"at"`
	Kind string `json:"kind"`
	Data any    `json:"data"`
}

// AppendRecord appends one synced JSON line to the run record so a killed run
// keeps what it had, returning any marshal, write or sync failure.
func AppendRecord(w interface {
	io.Writer
	Sync() error
}, at time.Time, kind string, data any) error {
	line, err := json.Marshal(record{at.UTC().Format(time.RFC3339Nano), kind, data})
	if err != nil {
		return fmt.Errorf("marshal run record: %w", err)
	}
	if _, err := w.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write run record: %w", err)
	}
	if err := w.Sync(); err != nil {
		return fmt.Errorf("sync run record: %w", err)
	}
	return nil
}
