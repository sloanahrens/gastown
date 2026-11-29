package squashrehearsal

import (
	"fmt"
	"os"
	"time"
)

// OpenRecord creates the file at path and returns its writer and close; an
// existing path or a missing directory is refused and nothing changes.
func OpenRecord(path string, now func() time.Time) (write func(kind string, data any) error, close func() error, err error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("create run record %s: %w", path, err)
	}
	return func(kind string, data any) error {
		return AppendRecord(file, now(), kind, data)
	}, file.Close, nil
}
