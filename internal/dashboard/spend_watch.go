package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"time"
)

// spendWatchName is the file a balance reading is written to by WriteSpendReading:
// <town>/.runtime/watch/spend.json.
const spendWatchName = "spend.json"

// spendWatch is the document that file carries, the one the hourly snapshot
// (internal/metrics moneyAddDeepSeek), gt tail's rate and gt report's spend
// section read as the town's live DeepSeek reading. TS is the instant the
// balance was read at, as the caller stamps it, so a reading that nothing
// advances carries its age rather than being passed off as live. The readers
// take ts as the reading's instant and both figures as optional, so a reading
// that carries no rate writes no per_hour rather than a zero.
type spendWatch struct {
	TS      time.Time `json:"ts"`
	PerHour *float64  `json:"per_hour,omitempty"`
	Balance float64   `json:"balance"`
}

// WriteSpendReading writes one balance reading to the watch file in dir for a
// caller with no hub, stamped with at in UTC. A nil perHour writes no per_hour,
// and a file already holding a newer reading is left alone.
func WriteSpendReading(dir string, at time.Time, balance float64, perHour *float64) error {
	if dir == "" {
		return errors.New("spend watch: no directory to write the reading to")
	}
	if at.IsZero() {
		return errors.New("spend watch: the reading has no instant")
	}
	if onDisk, ok := spendWatchOnDisk(dir); ok && onDisk.After(at) {
		return nil
	}
	data, err := json.Marshal(spendWatch{TS: at.UTC(), PerHour: perHour, Balance: balance})
	if err != nil {
		return fmt.Errorf("spend watch: encoding the reading: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("spend watch: creating %s: %w", dir, err)
	}
	return writeSpendWatchVia(dir, data, createSpendTemp)
}

// spendWatchOnDisk is the instant of the reading the watch file in dir already
// holds. ok is false when the file is absent, unreadable or carries no usable ts:
// then there is no newer reading to protect and the report is written.
func spendWatchOnDisk(dir string) (ts time.Time, ok bool) {
	data, err := os.ReadFile(filepath.Join(dir, spendWatchName))
	if err != nil {
		return time.Time{}, false
	}
	var cur spendWatch
	if json.Unmarshal(data, &cur) != nil || cur.TS.IsZero() {
		return time.Time{}, false
	}
	return cur.TS, true
}

// spendSampleLayouts are the forms a report's last_sample is written in: the
// ledger's own stamp, which the Go report gives to the minute, and the same
// stamp with seconds as some writers format it. Both are naive local times,
// the way the watcher writes balance.log.
var spendSampleLayouts = []string{"2006-01-02T15:04", "2006-01-02T15:04:05"}

// spendTempFile is the temporary file a reading is written to. An *os.File is
// one; a test substitutes a file whose write or close it scripts to fail.
type spendTempFile interface {
	io.Writer
	io.Closer
	Name() string
}

// writeSpendWatchVia writes the encoded reading to a temporary file made by
// create, then renames it over the watch file. create is injected so a test can
// script the refusals a directory the writer cannot write gives, which a root
// run does not produce.
func writeSpendWatchVia(dir string, data []byte, create func(dir string) (spendTempFile, error)) error {
	path := filepath.Join(dir, spendWatchName)
	f, err := create(dir)
	if err != nil {
		return fmt.Errorf("spend watch: writing %s: %w", dir, err)
	}
	tmp := f.Name()
	// A failed write or close leaves the same way as a refused rename: the
	// temporary file goes and the reading is reported. Close runs even when the
	// write failed, so the descriptor is never leaked.
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Close()); err != nil {
		removeSpendTemp(tmp)
		return fmt.Errorf("spend watch: writing %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		removeSpendTemp(tmp)
		return fmt.Errorf("spend watch: replacing %s: %w", path, err)
	}
	return nil
}

// createSpendTemp creates a temporary file beside the watch file under a random
// name no other writer holds, so two writers of the same town each rename
// their own reading and neither renames over a file the other is still writing.
// It is created 0644 as os.WriteFile creates it, so the umask applies as it
// always has. O_EXCL means a name already taken is an error the write reports,
// never a file it overwrites; a 64-bit random name makes that unlikely, and the
// next write draws a new name. A run that died mid-write leaves its own *.tmp
// behind, where the fixed name used to be overwritten by the next run.
func createSpendTemp(dir string) (spendTempFile, error) {
	name := filepath.Join(dir, fmt.Sprintf("%s.%016x.tmp", spendWatchName, rand.Uint64()))
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// removeSpendTemp drops the temporary file after a failed write, so nothing is
// left beside the reading that failed to land. A removal that fails is not
// reported over the failure that caused it.
func removeSpendTemp(path string) {
	_ = os.Remove(path)
}
